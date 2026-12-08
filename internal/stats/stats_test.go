package stats

import (
	"testing"
	"time"

	"github.com/nichofons/reqtrace/internal/trace"
)

func ms(n float64) time.Duration { return time.Duration(n * float64(time.Millisecond)) }

func TestPercentile(t *testing.T) {
	samples := []time.Duration{ms(40), ms(10), ms(30), ms(20), ms(50)} // unsorted on purpose

	tests := []struct {
		p    float64
		want time.Duration
	}{
		{0, ms(10)},
		{25, ms(20)},
		{50, ms(30)},
		{90, ms(46)}, // rank 3.6: 40 + 0.6*(50-40)
		{95, ms(48)},
		{100, ms(50)},
		{-5, ms(10)}, // clamped
		{150, ms(50)},
	}
	for _, tt := range tests {
		if got := Percentile(samples, tt.p); got != tt.want {
			t.Errorf("Percentile(p=%v) = %v, want %v", tt.p, got, tt.want)
		}
	}
	if samples[0] != ms(40) {
		t.Error("Percentile sorted the caller's slice")
	}
}

func TestPercentileEdgeCases(t *testing.T) {
	if got := Percentile(nil, 50); got != 0 {
		t.Errorf("empty input = %v, want 0", got)
	}
	if got := Percentile([]time.Duration{ms(7)}, 95); got != ms(7) {
		t.Errorf("single sample = %v, want 7ms", got)
	}
	if got := Percentile([]time.Duration{ms(10), ms(20)}, 50); got != ms(15) {
		t.Errorf("two samples p50 = %v, want 15ms", got)
	}
}

func TestSummarize(t *testing.T) {
	var samples []time.Duration
	for i := 1; i <= 20; i++ {
		samples = append(samples, ms(float64(i)))
	}
	got := Summarize(samples)
	want := Summary{N: 20, Min: ms(1), P50: ms(10.5), P95: ms(19.05), Max: ms(20), Mean: ms(10.5)}
	if got != want {
		t.Errorf("Summarize =\n %+v\nwant\n %+v", got, want)
	}
	if (Summarize(nil) != Summary{}) {
		t.Error("Summarize(nil) is not the zero Summary")
	}
}

func hop(reused bool, dns, ttfb time.Duration) trace.Hop {
	spans := []trace.Span{
		{Phase: trace.DNS, Duration: dns, Skipped: reused},
		{Phase: trace.TCP, Duration: ms(5), Skipped: reused},
		{Phase: trace.TTFB, Duration: ttfb},
		{Phase: trace.Download, Duration: ms(1)},
	}
	if reused {
		spans[0].Duration, spans[1].Duration = 0, 0
	}
	var total time.Duration
	for _, s := range spans {
		total += s.Duration
	}
	return trace.Hop{Status: 200, Reused: reused, Spans: spans, Total: total}
}

func TestAggregate(t *testing.T) {
	results := []trace.Result{
		{Hops: []trace.Hop{hop(false, ms(12), ms(50))}},
		{Hops: []trace.Hop{hop(true, 0, ms(40))}},
		{Hops: []trace.Hop{hop(true, 0, ms(60))}},
	}
	r := Aggregate(results)

	if r.Runs != 3 || r.Total.N != 3 {
		t.Fatalf("Runs=%d Total.N=%d, want 3", r.Runs, r.Total.N)
	}
	// Plain HTTP hops: no TLS row.
	var phases []trace.Phase
	for _, p := range r.Phases {
		phases = append(phases, p.Phase)
	}
	if len(phases) != 4 || phases[2] != trace.TTFB {
		t.Fatalf("phases = %v, want DNS TCP TTFB Download", phases)
	}

	dns := r.Phases[0]
	if dns.Ran != 1 || dns.P50 != 0 || dns.Max != ms(12) {
		t.Errorf("DNS = %+v, want ran once, p50 0 (skipped runs count as zero), max 12ms", dns)
	}
	ttfb := r.Phases[2]
	if ttfb.Ran != 3 || ttfb.P50 != ms(50) || ttfb.Min != ms(40) {
		t.Errorf("TTFB = %+v, want p50 50ms min 40ms", ttfb)
	}
}

func TestAggregateUsesFinalHopForPhasesAndAllHopsForTotal(t *testing.T) {
	redirect := hop(false, ms(10), ms(20))
	redirect.Status = 301
	final := hop(true, 0, ms(30))
	r := Aggregate([]trace.Result{{Hops: []trace.Hop{redirect, final}}})

	if r.Total.P50 != redirect.Total+final.Total {
		t.Errorf("Total = %v, want both hops %v", r.Total.P50, redirect.Total+final.Total)
	}
	if r.Phases[2].P50 != ms(30) {
		t.Errorf("TTFB = %v, want the final hop's 30ms", r.Phases[2].P50)
	}
	if r.Final.Status != 200 {
		t.Errorf("Final.Status = %d, want 200", r.Final.Status)
	}
}

func TestAggregateEmpty(t *testing.T) {
	if r := Aggregate(nil); r.Runs != 0 || r.Phases != nil {
		t.Errorf("Aggregate(nil) = %+v", r)
	}
}
