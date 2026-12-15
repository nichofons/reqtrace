package trace

import (
	"crypto/tls"
	"net/http/httptrace"
	"sync"
	"time"
)

// timeline holds the raw timestamps reported by httptrace for one request.
// A zero time.Time means the event never fired.
type timeline struct {
	start        time.Time
	dnsStart     time.Time
	dnsDone      time.Time
	connectStart time.Time
	connectDone  time.Time
	tlsStart     time.Time
	tlsDone      time.Time
	gotConn      time.Time
	firstByte    time.Time
	bodyDone     time.Time

	reused     bool
	remoteAddr string
}

// spans turns raw timestamps into the phases drawn in the waterfall. It is a
// pure function so the timing math can be tested without a network.
func (t timeline) spans(https bool) []Span {
	out := make([]Span, 0, len(Phases))

	// DNS, TCP and TLS only happen on a fresh connection. When the transport
	// hands back a pooled connection their hooks do not fire (or fire for a
	// dial that lost the race), so the reused flag wins.
	out = append(out, t.connSpan(DNS, t.dnsStart, t.dnsDone, ReasonIPLiteral))
	out = append(out, t.connSpan(TCP, t.connectStart, t.connectDone, ""))
	if https {
		out = append(out, t.connSpan(TLS, t.tlsStart, t.tlsDone, ""))
	}
	out = append(out, t.span(TTFB, t.gotConn, t.firstByte))
	out = append(out, t.span(Download, t.firstByte, t.bodyDone))
	return out
}

func (t timeline) connSpan(p Phase, from, to time.Time, missingReason string) Span {
	if t.reused {
		return Span{Phase: p, Skipped: true, Reason: ReasonReused}
	}
	if from.IsZero() || to.IsZero() {
		return Span{Phase: p, Skipped: true, Reason: missingReason}
	}
	return t.span(p, from, to)
}

func (t timeline) span(p Phase, from, to time.Time) Span {
	if from.IsZero() || to.IsZero() {
		return Span{Phase: p, Skipped: true}
	}
	return Span{Phase: p, Start: nonNeg(from.Sub(t.start)), Duration: nonNeg(to.Sub(from))}
}

// total is the wall time from sending the request to the last body byte.
func (t timeline) total() time.Duration {
	if t.bodyDone.IsZero() {
		return 0
	}
	return nonNeg(t.bodyDone.Sub(t.start))
}

// inProgress reports which phase was running at the moment of a failure.
func (t timeline) inProgress() Phase {
	switch {
	case !t.firstByte.IsZero():
		return Download
	case !t.gotConn.IsZero():
		return TTFB
	case !t.tlsStart.IsZero():
		return TLS
	case !t.connectStart.IsZero():
		return TCP
	default:
		return DNS
	}
}

func nonNeg(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}

// recorder collects timestamps from httptrace callbacks. Some callbacks (DNS,
// connect) run on the transport's dial goroutine, so access is locked.
type recorder struct {
	mu  sync.Mutex
	now func() time.Time
	tl  timeline
}

func newRecorder(now func() time.Time) *recorder {
	return &recorder{now: now}
}

func (r *recorder) mark(field *time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if field.IsZero() {
		*field = r.now()
	}
}

func (r *recorder) snapshot() timeline {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tl
}

func (r *recorder) clientTrace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { r.mark(&r.tl.dnsStart) },
		DNSDone:  func(httptrace.DNSDoneInfo) { r.mark(&r.tl.dnsDone) },
		// With Happy Eyeballs the transport may dial several addresses. Keep
		// the first attempt's start and the first successful finish.
		ConnectStart: func(string, string) { r.mark(&r.tl.connectStart) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				r.mark(&r.tl.connectDone)
			}
		},
		TLSHandshakeStart: func() { r.mark(&r.tl.tlsStart) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				r.mark(&r.tl.tlsDone)
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			r.mu.Lock()
			r.tl.reused = info.Reused
			if info.Conn != nil {
				r.tl.remoteAddr = info.Conn.RemoteAddr().String()
			}
			r.mu.Unlock()
			r.mark(&r.tl.gotConn)
		},
		GotFirstResponseByte: func() { r.mark(&r.tl.firstByte) },
	}
}
