package trace

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTLSServer(t *testing.T, h http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

func newServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunHTTPS(t *testing.T) {
	const delay = 40 * time.Millisecond
	srv, pool := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		_, _ = io.WriteString(w, strings.Repeat("x", 1024))
	}))

	res, err := New(Options{RootCAs: pool, Timeout: 5 * time.Second}).Run(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hops) != 1 {
		t.Fatalf("got %d hops, want 1", len(res.Hops))
	}
	hop := res.Final()

	if hop.Status != http.StatusOK || hop.Bytes != 1024 {
		t.Errorf("status=%d bytes=%d, want 200 and 1024", hop.Status, hop.Bytes)
	}
	if hop.Reused {
		t.Error("first request reported a reused connection")
	}
	if hop.TLSVersion == "" {
		t.Error("TLS version not recorded")
	}
	if dns, _ := hop.Span(DNS); !dns.Skipped || dns.Reason != ReasonIPLiteral {
		t.Errorf("DNS = %+v, want skipped for an IP literal", dns)
	}
	for _, p := range []Phase{TCP, TLS} {
		if s, ok := hop.Span(p); !ok || s.Skipped {
			t.Errorf("%v span missing or skipped: %+v", p, s)
		}
	}
	if ttfb, _ := hop.Span(TTFB); ttfb.Duration < delay {
		t.Errorf("TTFB = %v, want at least the handler delay %v", ttfb.Duration, delay)
	}
	assertOrdered(t, hop)
}

func TestRunPlainHTTPHasNoTLSSpan(t *testing.T) {
	srv := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	res, err := New(Options{}).Run(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	hop := res.Final()
	if _, ok := hop.Span(TLS); ok {
		t.Error("plain HTTP hop has a TLS span")
	}
	if hop.TLSVersion != "" {
		t.Errorf("TLSVersion = %q, want empty", hop.TLSVersion)
	}
}

func TestRunResolvesHostnames(t *testing.T) {
	srv := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)

	res, err := New(Options{}).Run(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	if dns, _ := res.Final().Span(DNS); dns.Skipped {
		t.Errorf("DNS skipped for a hostname: %+v", dns)
	}
}

func TestRunReuseConnections(t *testing.T) {
	srv, pool := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	tr := New(Options{RootCAs: pool, ReuseConnections: true})
	defer tr.Close()

	first, err := tr.Run(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	second, err := tr.Run(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if first.Final().Reused {
		t.Error("first run reused a connection")
	}
	if !second.Final().Reused {
		t.Fatal("second run did not reuse the connection")
	}
	for _, p := range []Phase{DNS, TCP, TLS} {
		if s, _ := second.Final().Span(p); !s.Skipped || s.Reason != ReasonReused {
			t.Errorf("%v on reused connection = %+v, want skipped", p, s)
		}
	}
}

func TestRunWithoutReuseStartsCold(t *testing.T) {
	srv := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tr := New(Options{})
	for i := range 2 {
		res, err := tr.Run(context.Background(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if res.Final().Reused {
			t.Errorf("run %d reused a connection without ReuseConnections", i)
		}
	}
}

func TestRunFollowsRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("redirected request used %s, want GET", r.Method)
		}
		_, _ = io.WriteString(w, "hello")
	})
	srv := newServer(t, mux)

	res, err := New(Options{Method: http.MethodPost, FollowRedirects: true, MaxRedirects: 5}).Run(context.Background(), srv.URL+"/old")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hops) != 2 {
		t.Fatalf("got %d hops, want 2", len(res.Hops))
	}
	if res.Hops[0].Status != http.StatusMovedPermanently || res.Hops[0].Location != "/new" {
		t.Errorf("first hop = %d %q", res.Hops[0].Status, res.Hops[0].Location)
	}
	if got := res.Final().URL; got != srv.URL+"/new" {
		t.Errorf("final URL = %q", got)
	}
	// Same host, so the second hop rides the connection the first one opened.
	if !res.Final().Reused {
		t.Error("redirect to the same host did not reuse the connection")
	}
	if res.Total() != res.Hops[0].Total+res.Hops[1].Total {
		t.Error("Result.Total is not the sum of hop totals")
	}
}

func TestRunNoFollowStopsAtRedirect(t *testing.T) {
	srv := newServer(t, http.RedirectHandler("/elsewhere", http.StatusFound))
	res, err := New(Options{}).Run(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hops) != 1 || res.Final().Status != http.StatusFound {
		t.Errorf("got %d hops ending in %d, want one 302", len(res.Hops), res.Final().Status)
	}
}

func TestRunRedirectLoop(t *testing.T) {
	srv := newServer(t, http.RedirectHandler("/", http.StatusFound))
	res, err := New(Options{FollowRedirects: true, MaxRedirects: 3}).Run(context.Background(), srv.URL)
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("err = %v, want ErrTooManyRedirects", err)
	}
	if len(res.Hops) != 4 {
		t.Errorf("got %d hops, want 4 (1 request + 3 redirects)", len(res.Hops))
	}
}

func TestRunTimeoutReportsPhase(t *testing.T) {
	release := make(chan struct{})
	srv := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer close(release)

	_, err := New(Options{Timeout: 100 * time.Millisecond}).Run(context.Background(), srv.URL)
	var pe *PhaseError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v (%T), want *PhaseError", err, err)
	}
	if !pe.Timeout() || pe.Phase != TTFB {
		t.Errorf("got phase=%v timeout=%v, want a timeout during TTFB", pe.Phase, pe.Timeout())
	}
	if !strings.Contains(pe.Error(), "timed out during TTFB") {
		t.Errorf("message = %q", pe.Error())
	}
}

func TestRunConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens on this port now

	_, err := New(Options{Timeout: 5 * time.Second}).Run(context.Background(), url)
	var pe *PhaseError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *PhaseError", err)
	}
	if pe.Phase != TCP || pe.Timeout() {
		t.Errorf("got phase=%v timeout=%v, want a TCP failure", pe.Phase, pe.Timeout())
	}
}

func TestRunSendsHeadersAndUserAgent(t *testing.T) {
	srv := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Test"); got != "yes" {
			t.Errorf("X-Test = %q", got)
		}
		if got := r.UserAgent(); got != "reqtrace/test" {
			t.Errorf("User-Agent = %q", got)
		}
	}))
	h := http.Header{}
	h.Set("X-Test", "yes")
	if _, err := New(Options{Header: h, UserAgent: "reqtrace/test"}).Run(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
}

func TestRedirectMethod(t *testing.T) {
	tests := []struct {
		method string
		status int
		want   string
	}{
		{"POST", 301, "GET"},
		{"POST", 302, "GET"},
		{"PUT", 303, "GET"},
		{"HEAD", 302, "HEAD"},
		{"POST", 307, "POST"},
		{"DELETE", 308, "DELETE"},
	}
	for _, tt := range tests {
		if got := redirectMethod(tt.method, tt.status); got != tt.want {
			t.Errorf("redirectMethod(%s, %d) = %s, want %s", tt.method, tt.status, got, tt.want)
		}
	}
}

// assertOrdered checks that the spans that ran do not overlap and finish
// within the hop's total.
func assertOrdered(t *testing.T, hop Hop) {
	t.Helper()
	var prevEnd time.Duration
	for _, s := range hop.Spans {
		if s.Skipped {
			continue
		}
		if s.Start < prevEnd {
			t.Errorf("%v starts at %v, before the previous phase ended at %v", s.Phase, s.Start, prevEnd)
		}
		prevEnd = s.End()
	}
	if prevEnd > hop.Total {
		t.Errorf("last phase ends at %v, after total %v", prevEnd, hop.Total)
	}
}
