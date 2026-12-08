package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nichofons/reqtrace/internal/stats"
	"github.com/nichofons/reqtrace/internal/trace"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata/")

func ms(n float64) time.Duration { return time.Duration(n * float64(time.Millisecond)) }

// exampleHop is the request shown in the README.
func exampleHop() trace.Hop {
	return trace.Hop{
		Method: "GET", URL: "https://example.com/", Status: 200, StatusText: "200 OK",
		Proto: "HTTP/2.0", TLSVersion: "TLS 1.3", RemoteAddr: "93.184.215.14:443", Bytes: 1256,
		Spans: []trace.Span{
			{Phase: trace.DNS, Start: 0, Duration: ms(12)},
			{Phase: trace.TCP, Start: ms(12), Duration: ms(18)},
			{Phase: trace.TLS, Start: ms(30), Duration: ms(41)},
			{Phase: trace.TTFB, Start: ms(71), Duration: ms(55)},
			{Phase: trace.Download, Start: ms(126), Duration: ms(6)},
		},
		Total: ms(132),
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/render -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("output differs from %s:\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

func TestResultGolden(t *testing.T) {
	var buf bytes.Buffer
	if err := Result(&buf, trace.Result{Hops: []trace.Hop{exampleHop()}}, Options{BarWidth: 24}); err != nil {
		t.Fatal(err)
	}
	golden(t, "single.txt", buf.Bytes())
}

func TestResultRedirectAndReusedGolden(t *testing.T) {
	first := trace.Hop{
		Method: "GET", URL: "http://example.com/", Status: 301, StatusText: "301 Moved Permanently",
		Proto: "HTTP/1.1", RemoteAddr: "93.184.215.14:80", Location: "https://example.com/",
		Spans: []trace.Span{
			{Phase: trace.DNS, Start: 0, Duration: ms(11)},
			{Phase: trace.TCP, Start: ms(11), Duration: ms(17)},
			{Phase: trace.TTFB, Start: ms(28), Duration: ms(20)},
			{Phase: trace.Download, Start: ms(48), Duration: ms(0.2)},
		},
		Total: ms(48.2),
	}
	second := exampleHop()
	second.Reused = true
	second.Spans = []trace.Span{
		{Phase: trace.DNS, Skipped: true, Reason: trace.ReasonReused},
		{Phase: trace.TCP, Skipped: true, Reason: trace.ReasonReused},
		{Phase: trace.TLS, Skipped: true, Reason: trace.ReasonReused},
		{Phase: trace.TTFB, Start: ms(0.1), Duration: ms(50)},
		{Phase: trace.Download, Start: ms(50.1), Duration: ms(4)},
	}
	second.Total = ms(54.1)

	var buf bytes.Buffer
	if err := Result(&buf, trace.Result{Hops: []trace.Hop{first, second}}, Options{BarWidth: 24}); err != nil {
		t.Fatal(err)
	}
	golden(t, "redirect.txt", buf.Bytes())
}

func TestSummaryGolden(t *testing.T) {
	report := stats.Report{
		Runs:  20,
		Final: exampleHop(),
		Phases: []stats.PhaseSummary{
			{Phase: trace.DNS, Ran: 1, Summary: stats.Summary{N: 20, P50: 0, P95: ms(0.6)}},
			{Phase: trace.TCP, Ran: 1, Summary: stats.Summary{N: 20, P50: 0, P95: ms(0.9)}},
			{Phase: trace.TLS, Ran: 1, Summary: stats.Summary{N: 20, P50: 0, P95: ms(2.1)}},
			{Phase: trace.TTFB, Ran: 20, Summary: stats.Summary{N: 20, P50: ms(52), P95: ms(71)}},
			{Phase: trace.Download, Ran: 20, Summary: stats.Summary{N: 20, P50: ms(6), P95: ms(9)}},
		},
		Total: stats.Summary{N: 20, P50: ms(58), P95: ms(80)},
	}
	var buf bytes.Buffer
	if err := Summary(&buf, report, 2, Options{BarWidth: 24}); err != nil {
		t.Fatal(err)
	}
	golden(t, "summary.txt", buf.Bytes())
}

func TestColorOnlyWhenEnabled(t *testing.T) {
	res := trace.Result{Hops: []trace.Hop{exampleHop()}}

	var plain, colored bytes.Buffer
	_ = Result(&plain, res, Options{})
	_ = Result(&colored, res, Options{Color: true})

	if strings.Contains(plain.String(), "\x1b[") {
		t.Error("plain output contains ANSI escapes")
	}
	for _, code := range []string{phaseColor[trace.DNS], phaseColor[trace.TLS], green, reset} {
		if !strings.Contains(colored.String(), code) {
			t.Errorf("colored output is missing %q", code)
		}
	}
}

func TestCells(t *testing.T) {
	tests := []struct {
		name             string
		from, to, total  time.Duration
		width            int
		wantStart, wantE int
	}{
		{"first half", 0, ms(50), ms(100), 40, 0, 20},
		{"second half", ms(50), ms(100), ms(100), 40, 20, 40},
		{"tiny phase still shows", ms(10), ms(10.1), ms(100), 40, 4, 5},
		{"zero-length phase stays empty", ms(10), ms(10), ms(100), 40, 4, 4},
		{"tiny phase at the end", ms(99.9), ms(100), ms(100), 40, 39, 40},
		{"zero total", 0, 0, 0, 40, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, e := Cells(tt.from, tt.to, tt.total, tt.width)
			if s != tt.wantStart || e != tt.wantE {
				t.Errorf("Cells = [%d, %d), want [%d, %d)", s, e, tt.wantStart, tt.wantE)
			}
		})
	}
}

func TestMillis(t *testing.T) {
	tests := map[time.Duration]string{
		0:                       "0 ms",
		ms(0.42):                "0.4 ms",
		ms(0.96):                "1 ms",
		ms(9.4):                 "9 ms",
		ms(12.5):                "12 ms",
		ms(132):                 "132 ms",
		1500 * time.Millisecond: "1500 ms",
	}
	for d, want := range tests {
		if got := Millis(d); got != want {
			t.Errorf("Millis(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestBytes(t *testing.T) {
	tests := map[int64]string{0: "0 B", 999: "999 B", 1256: "1.3 kB", 2_500_000: "2.5 MB", 3_000_000_000: "3.0 GB"}
	for n, want := range tests {
		if got := Bytes(n); got != want {
			t.Errorf("Bytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestResultJSON(t *testing.T) {
	var buf bytes.Buffer
	if err := ResultJSON(&buf, trace.Result{Hops: []trace.Hop{exampleHop()}}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hops []struct {
			Status int `json:"status"`
			Phases []struct {
				Phase      string  `json:"phase"`
				StartMs    float64 `json:"start_ms"`
				DurationMs float64 `json:"duration_ms"`
			} `json:"phases"`
		} `json:"hops"`
		TotalMs float64 `json:"total_ms"`
	}
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	if got.TotalMs != 132 || len(got.Hops) != 1 || got.Hops[0].Status != 200 {
		t.Fatalf("unexpected JSON: %s", buf.String())
	}
	tls := got.Hops[0].Phases[2]
	if tls.Phase != "tls" || tls.StartMs != 30 || tls.DurationMs != 41 {
		t.Errorf("tls phase = %+v", tls)
	}
}

func TestSummaryJSON(t *testing.T) {
	report := stats.Report{
		Runs: 3, Final: exampleHop(),
		Phases: []stats.PhaseSummary{{Phase: trace.TTFB, Ran: 3, Summary: stats.Summary{N: 3, P50: ms(1.2345)}}},
		Total:  stats.Summary{N: 3, P95: ms(80)},
	}
	var buf bytes.Buffer
	if err := SummaryJSON(&buf, report, 1); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"runs": 3`, `"failed": 1`, `"phase": "ttfb"`, `"p50_ms": 1.235`, `"p95_ms": 80`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("summary JSON missing %s:\n%s", want, buf.String())
		}
	}
	if n := strings.Count(buf.String(), `"runs"`); n != 1 {
		t.Errorf(`"runs" appears %d times, want once at the top level:%s%s`, n, "\n", buf.String())
	}
}

func TestErrorJSON(t *testing.T) {
	var buf bytes.Buffer
	err := &trace.PhaseError{Phase: trace.TLS, Elapsed: time.Second, Err: errors.New("bad certificate")}
	if e := ErrorJSON(&buf, err); e != nil {
		t.Fatal(e)
	}
	var got jsonError
	if e := json.Unmarshal(buf.Bytes(), &got); e != nil {
		t.Fatal(e)
	}
	if got.Phase != "tls" || got.Timeout || !strings.Contains(got.Error, "bad certificate") {
		t.Errorf("ErrorJSON = %+v", got)
	}
}
