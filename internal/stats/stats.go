// Package stats summarizes repeated runs into per-phase percentiles.
package stats

import (
	"math"
	"slices"
	"time"

	"github.com/nichofons/reqtrace/internal/trace"
)

// Percentile returns the p-th percentile (0–100) of samples using linear
// interpolation between the closest ranks, the same method as NumPy's
// default and Excel's PERCENTILE.INC. samples need not be sorted.
func Percentile(samples []time.Duration, p float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	s := slices.Clone(samples)
	slices.Sort(s)
	return percentileSorted(s, p)
}

func percentileSorted(s []time.Duration, p float64) time.Duration {
	p = math.Max(0, math.Min(100, p))
	rank := p / 100 * float64(len(s)-1)
	lo := int(math.Floor(rank))
	hi := int(math.Ceil(rank))
	if lo == hi {
		return s[lo]
	}
	frac := rank - float64(lo)
	return s[lo] + time.Duration(math.Round(frac*float64(s[hi]-s[lo])))
}

// Summary describes a set of duration samples.
type Summary struct {
	N    int
	Min  time.Duration
	P50  time.Duration
	P95  time.Duration
	Max  time.Duration
	Mean time.Duration
}

// Summarize computes a Summary of samples.
func Summarize(samples []time.Duration) Summary {
	if len(samples) == 0 {
		return Summary{}
	}
	s := slices.Clone(samples)
	slices.Sort(s)
	var sum time.Duration
	for _, d := range s {
		sum += d
	}
	return Summary{
		N:    len(s),
		Min:  s[0],
		P50:  percentileSorted(s, 50),
		P95:  percentileSorted(s, 95),
		Max:  s[len(s)-1],
		Mean: sum / time.Duration(len(s)),
	}
}

// PhaseSummary is the summary of one phase across runs.
type PhaseSummary struct {
	Phase trace.Phase
	Summary
	// Ran counts the runs in which the phase actually happened. Runs where it
	// was skipped (a reused connection, say) count as zero in Summary,
	// because a skipped phase genuinely cost nothing.
	Ran int
}

// Report is the aggregate of many runs of the same request.
type Report struct {
	Runs   int // successful runs aggregated
	Phases []PhaseSummary
	// Total covers each run's whole wall time, redirect hops included.
	Total Summary
	// Final is the last successful run's final hop, for status and protocol.
	Final trace.Hop
}

// Aggregate builds a Report from successful runs. Phase figures come from
// each run's final hop, since that is the response the URL resolves to;
// Total includes time spent on redirects.
func Aggregate(results []trace.Result) Report {
	r := Report{Runs: len(results)}
	if len(results) == 0 {
		return r
	}
	r.Final = results[len(results)-1].Final()

	totals := make([]time.Duration, 0, len(results))
	for _, res := range results {
		totals = append(totals, res.Total())
	}
	r.Total = Summarize(totals)

	for _, p := range trace.Phases {
		var (
			samples []time.Duration
			ran     int
			present bool
		)
		for _, res := range results {
			span, ok := res.Final().Span(p)
			if !ok {
				continue
			}
			present = true
			if !span.Skipped {
				ran++
			}
			samples = append(samples, span.Duration)
		}
		if present {
			r.Phases = append(r.Phases, PhaseSummary{Phase: p, Summary: Summarize(samples), Ran: ran})
		}
	}
	return r
}
