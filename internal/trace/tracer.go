package trace

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"time"
)

// Options configures a Tracer.
type Options struct {
	// Method is the HTTP method of the first request. Defaults to GET.
	Method string
	// Header is sent with every request. Authorization and Cookie are
	// dropped when a redirect leaves the original host.
	Header http.Header
	// Timeout bounds one whole run, redirects included. Zero means none.
	Timeout time.Duration
	// FollowRedirects makes Run follow 3xx responses, timing every hop.
	FollowRedirects bool
	// MaxRedirects caps the number of redirects followed.
	MaxRedirects int
	// ReuseConnections keeps idle connections between runs, so later runs
	// show DNS, TCP and TLS as skipped. When false every run starts cold.
	ReuseConnections bool
	// Insecure skips TLS certificate verification.
	Insecure bool
	// RootCAs overrides the system roots. Used by tests.
	RootCAs *x509.CertPool
	// UserAgent is sent unless Header sets one.
	UserAgent string
}

// Hop is one request/response exchange. A run has more than one hop when it
// follows redirects.
type Hop struct {
	Method     string
	URL        string
	Status     int
	StatusText string // e.g. "200 OK"
	Proto      string // e.g. "HTTP/2.0"
	RemoteAddr string
	TLSVersion string // empty for plain HTTP
	Reused     bool
	Bytes      int64
	Location   string // redirect target, if any
	Spans      []Span
	Total      time.Duration
}

// Span returns the span for phase p and whether the hop has one at all
// (plain HTTP hops have no TLS span).
func (h Hop) Span(p Phase) (Span, bool) {
	for _, s := range h.Spans {
		if s.Phase == p {
			return s, true
		}
	}
	return Span{}, false
}

// Result is the outcome of one run.
type Result struct {
	Hops []Hop
}

// Final returns the last hop, the one whose response the run ended on.
func (r Result) Final() Hop {
	if len(r.Hops) == 0 {
		return Hop{}
	}
	return r.Hops[len(r.Hops)-1]
}

// Total is the wall time of every hop added together.
func (r Result) Total() time.Duration {
	var d time.Duration
	for _, h := range r.Hops {
		d += h.Total
	}
	return d
}

// PhaseError reports a request that failed, and the phase it failed in.
type PhaseError struct {
	Phase   Phase
	URL     string
	Elapsed time.Duration
	Err     error
}

func (e *PhaseError) Error() string {
	elapsed := e.Elapsed.Round(time.Millisecond)
	if e.Timeout() {
		return fmt.Sprintf("timed out during %s after %s", e.Phase, elapsed)
	}
	return fmt.Sprintf("%s failed after %s: %v", e.Phase, elapsed, e.Err)
}

func (e *PhaseError) Unwrap() error { return e.Err }

// Timeout reports whether the failure was a deadline being hit.
func (e *PhaseError) Timeout() bool {
	if errors.Is(e.Err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(e.Err, &ne) && ne.Timeout()
}

// ErrTooManyRedirects is returned when a run exceeds Options.MaxRedirects.
var ErrTooManyRedirects = errors.New("too many redirects")

// Tracer runs timed requests.
type Tracer struct {
	opts Options
	now  func() time.Time
	// shared is the transport kept across runs when ReuseConnections is set.
	shared *http.Transport
}

// New returns a Tracer for opts.
func New(opts Options) *Tracer {
	if opts.Method == "" {
		opts.Method = http.MethodGet
	}
	t := &Tracer{opts: opts, now: time.Now}
	if opts.ReuseConnections {
		t.shared = t.newTransport()
	}
	return t
}

// Close releases idle connections held between runs.
func (t *Tracer) Close() {
	if t.shared != nil {
		t.shared.CloseIdleConnections()
	}
}

func (t *Tracer) newTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      10,
		IdleConnTimeout:   90 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: t.opts.Insecure, //nolint:gosec // opt-in via --insecure
			RootCAs:            t.opts.RootCAs,
		},
	}
}

// Run performs one timed run against rawURL, following redirects if enabled.
// On failure it returns the hops completed so far along with the error.
func (t *Tracer) Run(ctx context.Context, rawURL string) (Result, error) {
	if t.opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t.opts.Timeout)
		defer cancel()
	}

	tr := t.shared
	if tr == nil {
		tr = t.newTransport()
		defer tr.CloseIdleConnections()
	}
	client := &http.Client{
		Transport: tr,
		// Redirects are followed by hand so each hop gets its own trace.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	var res Result
	method, target := t.opts.Method, rawURL
	header := t.opts.Header.Clone()
	origin, err := url.Parse(rawURL)
	if err != nil {
		return res, err
	}

	for {
		hop, err := t.do(ctx, client, method, target, header)
		if err != nil {
			return res, err
		}
		res.Hops = append(res.Hops, hop)

		if !t.opts.FollowRedirects || hop.Location == "" {
			return res, nil
		}
		if len(res.Hops) > t.opts.MaxRedirects {
			return res, fmt.Errorf("%w: stopped after %d", ErrTooManyRedirects, t.opts.MaxRedirects)
		}
		next, err := url.Parse(target)
		if err == nil {
			next, err = next.Parse(hop.Location)
		}
		if err != nil {
			return res, fmt.Errorf("bad redirect location %q: %w", hop.Location, err)
		}
		method = redirectMethod(method, hop.Status)
		if next.Host != origin.Host {
			header.Del("Authorization")
			header.Del("Cookie")
		}
		target = next.String()
	}
}

// redirectMethod mirrors net/http: 301, 302 and 303 turn a non-GET/HEAD
// request into GET; 307 and 308 keep the method.
func redirectMethod(method string, status int) string {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		if method != http.MethodGet && method != http.MethodHead {
			return http.MethodGet
		}
	}
	return method
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func (t *Tracer) do(ctx context.Context, client *http.Client, method, target string, header http.Header) (Hop, error) {
	rec := newRecorder(t.now)
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, rec.clientTrace()), method, target, nil)
	if err != nil {
		return Hop{}, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if req.Header.Get("User-Agent") == "" && t.opts.UserAgent != "" {
		req.Header.Set("User-Agent", t.opts.UserAgent)
	}

	rec.mark(&rec.tl.start)
	fail := func(err error) (Hop, error) {
		tl := rec.snapshot()
		return Hop{}, &PhaseError{Phase: tl.inProgress(), URL: target, Elapsed: t.now().Sub(tl.start), Err: err}
	}

	resp, err := client.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		return fail(err)
	}
	rec.mark(&rec.tl.bodyDone)

	tl := rec.snapshot()
	hop := Hop{
		Method:     method,
		URL:        target,
		Status:     resp.StatusCode,
		StatusText: resp.Status,
		Proto:      resp.Proto,
		RemoteAddr: tl.remoteAddr,
		Reused:     tl.reused,
		Bytes:      n,
		Spans:      tl.spans(req.URL.Scheme == "https"),
		Total:      tl.total(),
	}
	if resp.TLS != nil {
		hop.TLSVersion = tls.VersionName(resp.TLS.Version)
	}
	if isRedirect(resp.StatusCode) {
		hop.Location = resp.Header.Get("Location")
	}
	return hop, nil
}
