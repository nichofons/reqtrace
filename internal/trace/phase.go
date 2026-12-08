// Package trace times an HTTP request phase by phase using net/http/httptrace.
package trace

import (
	"fmt"
	"time"
)

// Phase is one step of an HTTP request, in the order they happen on the wire.
type Phase int

const (
	// DNS is the name lookup.
	DNS Phase = iota
	// TCP is the TCP connect (three-way handshake).
	TCP
	// TLS is the TLS handshake. It only exists for https URLs.
	TLS
	// TTFB is the wait between having a connection and receiving the first
	// response byte: writing the request plus server processing time.
	TTFB
	// Download is reading the response body after the first byte.
	Download
)

// Phases lists every phase in wire order.
var Phases = []Phase{DNS, TCP, TLS, TTFB, Download}

// String returns the display name used in the waterfall.
func (p Phase) String() string {
	switch p {
	case DNS:
		return "DNS"
	case TCP:
		return "TCP"
	case TLS:
		return "TLS"
	case TTFB:
		return "TTFB"
	case Download:
		return "Download"
	}
	return fmt.Sprintf("Phase(%d)", int(p))
}

// Key returns the stable lowercase identifier used in JSON output.
func (p Phase) Key() string {
	switch p {
	case DNS:
		return "dns"
	case TCP:
		return "tcp"
	case TLS:
		return "tls"
	case TTFB:
		return "ttfb"
	case Download:
		return "download"
	}
	return fmt.Sprintf("phase_%d", int(p))
}

// Span is one phase placed on the request's timeline.
type Span struct {
	Phase Phase
	// Start is the offset from the beginning of the request.
	Start    time.Duration
	Duration time.Duration
	// Skipped is true when the phase did not happen, for example DNS on a
	// reused connection. Reason says why.
	Skipped bool
	Reason  string
}

// End returns the offset at which the span finished.
func (s Span) End() time.Duration { return s.Start + s.Duration }

// Reasons a phase can be skipped.
const (
	ReasonReused    = "reused connection"
	ReasonIPLiteral = "IP address, no lookup"
)
