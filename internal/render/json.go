package render

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	"github.com/nichofons/reqtrace/internal/stats"
	"github.com/nichofons/reqtrace/internal/trace"
)

// The JSON shapes below are part of reqtrace's interface for scripts and CI,
// so field names are explicit and durations are float milliseconds.

type jsonSpan struct {
	Phase      string  `json:"phase"`
	StartMs    float64 `json:"start_ms"`
	DurationMs float64 `json:"duration_ms"`
	Skipped    bool    `json:"skipped"`
	Reason     string  `json:"reason,omitempty"`
}

type jsonHop struct {
	Method     string     `json:"method"`
	URL        string     `json:"url"`
	Status     int        `json:"status"`
	Proto      string     `json:"proto"`
	RemoteAddr string     `json:"remote_addr,omitempty"`
	TLSVersion string     `json:"tls_version,omitempty"`
	Reused     bool       `json:"reused"`
	Bytes      int64      `json:"bytes"`
	Location   string     `json:"location,omitempty"`
	Phases     []jsonSpan `json:"phases"`
	TotalMs    float64    `json:"total_ms"`
}

type jsonResult struct {
	Hops    []jsonHop `json:"hops"`
	TotalMs float64   `json:"total_ms"`
}

type jsonSummary struct {
	Runs   int     `json:"runs"`
	MinMs  float64 `json:"min_ms"`
	P50Ms  float64 `json:"p50_ms"`
	P95Ms  float64 `json:"p95_ms"`
	MaxMs  float64 `json:"max_ms"`
	MeanMs float64 `json:"mean_ms"`
}

type jsonPhaseSummary struct {
	Phase string `json:"phase"`
	Ran   int    `json:"ran"`
	jsonSummary
}

type jsonReport struct {
	Method string             `json:"method"`
	URL    string             `json:"url"`
	Status int                `json:"status"`
	Proto  string             `json:"proto"`
	Runs   int                `json:"runs"`
	Failed int                `json:"failed"`
	Phases []jsonPhaseSummary `json:"phases"`
	Total  jsonSummary        `json:"total"`
}

type jsonError struct {
	Error   string `json:"error"`
	Phase   string `json:"phase,omitempty"`
	Timeout bool   `json:"timeout"`
}

// ResultJSON writes one run as JSON.
func ResultJSON(w io.Writer, res trace.Result) error {
	out := jsonResult{Hops: make([]jsonHop, 0, len(res.Hops)), TotalMs: msFloat(res.Total())}
	for _, h := range res.Hops {
		jh := jsonHop{
			Method: h.Method, URL: h.URL, Status: h.Status, Proto: h.Proto,
			RemoteAddr: h.RemoteAddr, TLSVersion: h.TLSVersion, Reused: h.Reused,
			Bytes: h.Bytes, Location: h.Location, TotalMs: msFloat(h.Total),
			Phases: make([]jsonSpan, 0, len(h.Spans)),
		}
		for _, s := range h.Spans {
			jh.Phases = append(jh.Phases, jsonSpan{
				Phase: s.Phase.Key(), StartMs: msFloat(s.Start), DurationMs: msFloat(s.Duration),
				Skipped: s.Skipped, Reason: s.Reason,
			})
		}
		out.Hops = append(out.Hops, jh)
	}
	return encode(w, out)
}

// SummaryJSON writes the aggregate of repeated runs as JSON.
func SummaryJSON(w io.Writer, r stats.Report, failed int) error {
	out := jsonReport{
		Method: r.Final.Method, URL: r.Final.URL, Status: r.Final.Status, Proto: r.Final.Proto,
		Runs: r.Runs, Failed: failed, Total: summaryJSON(r.Total),
		Phases: make([]jsonPhaseSummary, 0, len(r.Phases)),
	}
	for _, p := range r.Phases {
		out.Phases = append(out.Phases, jsonPhaseSummary{Phase: p.Phase.Key(), Ran: p.Ran, jsonSummary: summaryJSON(p.Summary)})
	}
	return encode(w, out)
}

// ErrorJSON writes a failure as JSON so scripts always get parseable output.
func ErrorJSON(w io.Writer, err error) error {
	out := jsonError{Error: err.Error()}
	var pe *trace.PhaseError
	if errors.As(err, &pe) {
		out.Phase = pe.Phase.Key()
		out.Timeout = pe.Timeout()
	}
	return encode(w, out)
}

func summaryJSON(s stats.Summary) jsonSummary {
	return jsonSummary{
		Runs: s.N, MinMs: msFloat(s.Min), P50Ms: msFloat(s.P50), P95Ms: msFloat(s.P95),
		MaxMs: msFloat(s.Max), MeanMs: msFloat(s.Mean),
	}
}

func encode(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// msFloat converts to milliseconds rounded to the microsecond.
func msFloat(d time.Duration) float64 {
	return math.Round(float64(d)/float64(time.Microsecond)) / 1000
}
