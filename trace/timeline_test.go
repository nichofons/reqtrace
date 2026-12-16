package trace

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func at(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestSpansFreshHTTPS(t *testing.T) {
	tl := timeline{
		start:        at(0),
		dnsStart:     at(1),
		dnsDone:      at(13),
		connectStart: at(13),
		connectDone:  at(31),
		tlsStart:     at(31),
		tlsDone:      at(72),
		gotConn:      at(72),
		firstByte:    at(127),
		bodyDone:     at(133),
	}

	want := []Span{
		{Phase: DNS, Start: ms(1), Duration: ms(12)},
		{Phase: TCP, Start: ms(13), Duration: ms(18)},
		{Phase: TLS, Start: ms(31), Duration: ms(41)},
		{Phase: TTFB, Start: ms(72), Duration: ms(55)},
		{Phase: Download, Start: ms(127), Duration: ms(6)},
	}
	assertSpans(t, tl.spans(true), want)
	if got := tl.total(); got != ms(133) {
		t.Errorf("total = %v, want 133ms", got)
	}
}

func TestSpansPlainHTTPHasNoTLS(t *testing.T) {
	tl := timeline{
		start: at(0), dnsStart: at(0), dnsDone: at(5),
		connectStart: at(5), connectDone: at(9),
		gotConn: at(9), firstByte: at(20), bodyDone: at(21),
	}
	for _, s := range tl.spans(false) {
		if s.Phase == TLS {
			t.Fatalf("plain HTTP produced a TLS span: %+v", s)
		}
	}
	if n := len(tl.spans(false)); n != 4 {
		t.Errorf("got %d spans, want 4", n)
	}
}

func TestSpansReusedConnectionSkipsSetup(t *testing.T) {
	// A dial that lost the race to a pooled connection can still report DNS
	// and connect events. The reused flag must win.
	tl := timeline{
		start: at(0), dnsStart: at(0), dnsDone: at(3),
		gotConn: at(1), firstByte: at(30), bodyDone: at(32),
		reused: true,
	}
	want := []Span{
		{Phase: DNS, Skipped: true, Reason: ReasonReused},
		{Phase: TCP, Skipped: true, Reason: ReasonReused},
		{Phase: TLS, Skipped: true, Reason: ReasonReused},
		{Phase: TTFB, Start: ms(1), Duration: ms(29)},
		{Phase: Download, Start: ms(30), Duration: ms(2)},
	}
	assertSpans(t, tl.spans(true), want)
}

func TestSpansIPLiteralSkipsDNS(t *testing.T) {
	tl := timeline{
		start: at(0), connectStart: at(0), connectDone: at(2),
		gotConn: at(2), firstByte: at(4), bodyDone: at(5),
	}
	got := tl.spans(false)
	if !got[0].Skipped || got[0].Reason != ReasonIPLiteral {
		t.Errorf("DNS span = %+v, want skipped with reason %q", got[0], ReasonIPLiteral)
	}
	if got[1].Skipped {
		t.Errorf("TCP span unexpectedly skipped: %+v", got[1])
	}
}

func TestInProgress(t *testing.T) {
	tests := []struct {
		name string
		tl   timeline
		want Phase
	}{
		{"nothing yet", timeline{start: at(0)}, DNS},
		{"resolving", timeline{start: at(0), dnsStart: at(0)}, DNS},
		{"connecting", timeline{start: at(0), dnsDone: at(1), connectStart: at(1)}, TCP},
		{"handshaking", timeline{start: at(0), connectDone: at(2), tlsStart: at(2)}, TLS},
		{"waiting", timeline{start: at(0), gotConn: at(3)}, TTFB},
		{"downloading", timeline{start: at(0), gotConn: at(3), firstByte: at(4)}, Download},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.tl.inProgress(); got != tt.want {
				t.Errorf("inProgress() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRecorderKeepsFirstTimestamp(t *testing.T) {
	clock := at(0)
	r := newRecorder(func() time.Time { return clock })
	ct := r.clientTrace()

	ct.ConnectStart("tcp", "[::1]:80")
	clock = at(5)
	ct.ConnectDone("tcp", "[::1]:80", errRefused{}) // IPv6 attempt fails
	ct.ConnectStart("tcp", "127.0.0.1:80")          // fallback must not move the start
	clock = at(8)
	ct.ConnectDone("tcp", "127.0.0.1:80", nil)

	tl := r.snapshot()
	if !tl.connectStart.Equal(at(0)) || !tl.connectDone.Equal(at(8)) {
		t.Errorf("connect = %v..%v, want 0ms..8ms", tl.connectStart.Sub(t0), tl.connectDone.Sub(t0))
	}
}

type errRefused struct{}

func (errRefused) Error() string { return "connection refused" }

func assertSpans(t *testing.T, got, want []Span) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d spans, want %d:\n got  %+v\n want %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("span %d (%v):\n got  %+v\n want %+v", i, want[i].Phase, got[i], want[i])
		}
	}
}
