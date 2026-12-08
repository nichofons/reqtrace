// Package render draws trace results as a terminal waterfall or as JSON.
package render

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/nichofons/reqtrace/internal/stats"
	"github.com/nichofons/reqtrace/internal/trace"
)

// Options controls text output.
type Options struct {
	// Color enables ANSI colors. Callers turn it off for pipes, NO_COLOR
	// and --no-color.
	Color bool
	// BarWidth is the number of cells the waterfall spans. Zero means
	// DefaultBarWidth.
	BarWidth int
}

// DefaultBarWidth suits an 80-column terminal.
const DefaultBarWidth = 40

const (
	labelWidth = 10
	valueWidth = 8
	block      = "█"
)

// ANSI SGR codes.
const (
	reset = "\x1b[0m"
	bold  = "\x1b[1m"
	dim   = "\x1b[2m"
	red   = "\x1b[31m"
	green = "\x1b[32m"
	yell  = "\x1b[33m"
)

var phaseColor = map[trace.Phase]string{
	trace.DNS:      "\x1b[36m", // cyan
	trace.TCP:      "\x1b[32m", // green
	trace.TLS:      "\x1b[35m", // magenta
	trace.TTFB:     "\x1b[33m", // yellow
	trace.Download: "\x1b[34m", // blue
}

type painter struct{ on bool }

func (p painter) paint(code, s string) string {
	if !p.on || s == "" {
		return s
	}
	return code + s + reset
}

func (o Options) width() int {
	if o.BarWidth <= 0 {
		return DefaultBarWidth
	}
	return o.BarWidth
}

// Result writes one run: a header and waterfall per hop, then a grand total
// when redirects were followed.
func Result(w io.Writer, res trace.Result, o Options) error {
	pt := painter{o.Color}
	var b strings.Builder
	for i, hop := range res.Hops {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(hopHeader(hop, pt))
		b.WriteString("\n\n")
		waterfall(&b, hop, o, pt)
	}
	if len(res.Hops) > 1 {
		label := fmt.Sprintf("Total (%d hops)", len(res.Hops))
		fmt.Fprintf(&b, "\n%s %s\n", pt.paint(bold, label), pt.paint(bold, pad(Millis(res.Total()), labelWidth+1+o.width()+1+valueWidth-len(label)-1)))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func hopHeader(h trace.Hop, pt painter) string {
	parts := []string{h.Method + " " + h.URL, pt.paint(statusColor(h.Status), h.StatusText), h.Proto}
	if h.TLSVersion != "" {
		parts = append(parts, h.TLSVersion)
	}
	if h.RemoteAddr != "" {
		parts = append(parts, h.RemoteAddr)
	}
	if h.Reused {
		parts = append(parts, "reused connection")
	}
	parts = append(parts, Bytes(h.Bytes))
	if h.Location != "" {
		parts = append(parts, "→ "+h.Location)
	}
	return strings.Join(parts, pt.paint(dim, " · "))
}

func statusColor(code int) string {
	switch {
	case code >= 400:
		return red
	case code >= 300:
		return yell
	default:
		return green
	}
}

func waterfall(b *strings.Builder, h trace.Hop, o Options, pt painter) {
	width := o.width()
	for _, s := range h.Spans {
		if s.Skipped {
			note := "skipped"
			if s.Reason != "" {
				note = s.Reason
			}
			fmt.Fprintf(b, "%s %s\n", pt.paint(dim, pad(s.Phase.String(), -labelWidth)), pt.paint(dim, note))
			continue
		}
		start, end := Cells(s.Start, s.End(), h.Total, width)
		row(b, s.Phase, start, end, width, Millis(s.Duration), pt)
		b.WriteByte('\n')
	}
	fmt.Fprintf(b, "%s %s\n", pt.paint(bold, pad("Total", -labelWidth)), pt.paint(bold, pad(Millis(h.Total), width+1+valueWidth)))
}

func row(b *strings.Builder, p trace.Phase, start, end, width int, value string, pt painter) {
	bar := strings.Repeat(" ", start) +
		pt.paint(phaseColor[p], strings.Repeat(block, end-start)) +
		strings.Repeat(" ", width-end)
	fmt.Fprintf(b, "%s %s %s", pad(p.String(), -labelWidth), bar, pad(value, valueWidth))
}

// Cells maps a span [from, to) on a timeline of length total onto bar
// cells [start, end) out of width. Any phase that took time gets at least one
// cell, so short phases stay visible next to long ones.
func Cells(from, to, total time.Duration, width int) (start, end int) {
	if total <= 0 || width <= 0 {
		return 0, 0
	}
	scale := float64(width) / float64(total)
	start = int(math.Round(float64(from) * scale))
	end = int(math.Round(float64(to) * scale))
	start = clamp(start, 0, width-1)
	end = clamp(end, start, width)
	if end == start && to > from {
		end = start + 1
	}
	return start, end
}

// Summary writes the p50 waterfall and p50/p95 columns for repeated runs.
func Summary(w io.Writer, r stats.Report, failed int, o Options) error {
	pt := painter{o.Color}
	width := o.width()
	var b strings.Builder

	f := r.Final
	head := []string{f.Method + " " + f.URL, pt.paint(statusColor(f.Status), f.StatusText), f.Proto}
	runs := fmt.Sprintf("%d runs", r.Runs)
	if failed > 0 {
		runs += pt.paint(red, fmt.Sprintf(", %d failed", failed))
	}
	head = append(head, runs)
	b.WriteString(strings.Join(head, pt.paint(dim, " · ")))
	b.WriteString("\n\n")

	fmt.Fprintf(&b, "%s %s %s %s\n", pad("", -labelWidth), pt.paint(dim, pad("p50 waterfall", -width)),
		pt.paint(dim, pad("p50", valueWidth)), pt.paint(dim, pad("p95", valueWidth)))

	// Phases are laid end to end using their medians.
	var sum time.Duration
	for _, p := range r.Phases {
		sum += p.P50
	}
	var at time.Duration
	for _, p := range r.Phases {
		start, end := Cells(at, at+p.P50, sum, width)
		at += p.P50
		row(&b, p.Phase, start, end, width, Millis(p.P50), pt)
		fmt.Fprintf(&b, " %s", pad(Millis(p.P95), valueWidth))
		if p.Ran < r.Runs {
			fmt.Fprintf(&b, "  %s", pt.paint(dim, fmt.Sprintf("ran %d/%d", p.Ran, r.Runs)))
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "%s %s %s\n", pt.paint(bold, pad("Total", -labelWidth)),
		pt.paint(bold, pad(Millis(r.Total.P50), width+1+valueWidth)), pt.paint(bold, pad(Millis(r.Total.P95), valueWidth)))
	_, err := io.WriteString(w, b.String())
	return err
}

// Millis formats a duration in milliseconds: whole numbers, with one decimal
// only below 1 ms where rounding would hide the value.
func Millis(d time.Duration) string {
	ms := float64(d) / float64(time.Millisecond)
	switch {
	case d == 0:
		return "0 ms"
	case ms < 0.95:
		return fmt.Sprintf("%.1f ms", ms)
	default:
		return fmt.Sprintf("%.0f ms", ms)
	}
}

// Bytes formats a byte count with SI units.
func Bytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, exp := float64(n), 0
	for v >= unit && exp < 3 {
		v /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", v, "kMG"[exp-1])
}

// pad pads s with spaces to n columns: right-aligned for n > 0, left-aligned
// for n < 0. It counts runes, which is enough for the ASCII and box glyphs used.
func pad(s string, n int) string {
	left := n < 0
	if left {
		n = -n
	}
	gap := n - len([]rune(s))
	if gap <= 0 {
		return s
	}
	if left {
		return s + strings.Repeat(" ", gap)
	}
	return strings.Repeat(" ", gap) + s
}

func clamp(v, lo, hi int) int {
	return max(lo, min(v, hi))
}
