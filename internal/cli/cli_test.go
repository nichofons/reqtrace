package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type output struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, env Env, args ...string) output {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env.Stdout, env.Stderr = &stdout, &stderr
	if env.Version == "" {
		env.Version = "test"
	}
	code := Run(context.Background(), args, env)
	return output{code, stdout.String(), stderr.String()}
}

func server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusFound)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestWaterfall(t *testing.T) {
	srv := server(t)
	out := run(t, Env{}, srv.URL)
	if out.code != ExitOK {
		t.Fatalf("exit %d, stderr: %s", out.code, out.stderr)
	}
	for _, want := range []string{"200 OK", "TCP", "TTFB", "Download", "Total", "IP address, no lookup"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("output missing %q:\n%s", want, out.stdout)
		}
	}
	if strings.Contains(out.stdout, "TLS") {
		t.Errorf("plain HTTP output mentions TLS:\n%s", out.stdout)
	}
	if strings.Contains(out.stdout, "\x1b[") {
		t.Error("non-terminal output contains ANSI escapes")
	}
}

func TestColor(t *testing.T) {
	srv := server(t)
	tests := []struct {
		name string
		env  Env
		args []string
		want bool
	}{
		{"terminal", Env{ColorCapable: true}, nil, true},
		{"pipe", Env{ColorCapable: false}, nil, false},
		{"--no-color", Env{ColorCapable: true}, []string{"--no-color"}, false},
		{"NO_COLOR", Env{ColorCapable: true, Getenv: env(map[string]string{"NO_COLOR": "1"})}, nil, false},
		{"TERM=dumb", Env{ColorCapable: true, Getenv: env(map[string]string{"TERM": "dumb"})}, nil, false},
		{"FORCE_COLOR in a pipe", Env{Getenv: env(map[string]string{"FORCE_COLOR": "1"})}, nil, true},
		{"NO_COLOR beats FORCE_COLOR", Env{Getenv: env(map[string]string{"FORCE_COLOR": "1", "NO_COLOR": "1"})}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := run(t, tt.env, append(tt.args, srv.URL)...)
			if got := strings.Contains(out.stdout, "\x1b["); got != tt.want {
				t.Errorf("colored = %v, want %v", got, tt.want)
			}
		})
	}
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestJSON(t *testing.T) {
	srv := server(t)
	out := run(t, Env{ColorCapable: true}, "--json", srv.URL+"/redirect")
	if out.code != ExitOK {
		t.Fatalf("exit %d, stderr: %s", out.code, out.stderr)
	}
	var got struct {
		Hops []struct {
			Status int `json:"status"`
		} `json:"hops"`
		TotalMs float64 `json:"total_ms"`
	}
	if err := json.Unmarshal([]byte(out.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.stdout)
	}
	if len(got.Hops) != 2 || got.Hops[0].Status != 302 || got.Hops[1].Status != 200 {
		t.Errorf("hops = %+v, want 302 then 200", got.Hops)
	}
}

func TestRepeatedRuns(t *testing.T) {
	srv := server(t)
	out := run(t, Env{}, srv.URL, "-n", "4", "--reuse") // flags after the URL
	if out.code != ExitOK {
		t.Fatalf("exit %d, stderr: %s", out.code, out.stderr)
	}
	for _, want := range []string{"4 runs", "p50", "p95", "ran 1/4"} {
		if !strings.Contains(out.stdout, want) {
			t.Errorf("output missing %q:\n%s", want, out.stdout)
		}
	}
}

func TestRepeatedRunsJSON(t *testing.T) {
	srv := server(t)
	out := run(t, Env{}, "-n", "3", "--json", srv.URL)
	var got struct {
		Runs   int `json:"runs"`
		Phases []struct {
			Phase string  `json:"phase"`
			Ran   int     `json:"ran"`
			P95Ms float64 `json:"p95_ms"`
		} `json:"phases"`
	}
	if err := json.Unmarshal([]byte(out.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.stdout)
	}
	if got.Runs != 3 || len(got.Phases) != 4 {
		t.Errorf("got %+v", got)
	}
}

func TestTimeout(t *testing.T) {
	srv := server(t)
	out := run(t, Env{}, "--timeout", "50ms", srv.URL+"/slow")
	if out.code != ExitFailure {
		t.Errorf("exit %d, want %d", out.code, ExitFailure)
	}
	if !strings.Contains(out.stderr, "timed out during TTFB") {
		t.Errorf("stderr = %q", out.stderr)
	}
}

func TestTimeoutJSON(t *testing.T) {
	srv := server(t)
	out := run(t, Env{}, "--json", "--timeout", "50ms", srv.URL+"/slow")
	var got struct {
		Phase   string `json:"phase"`
		Timeout bool   `json:"timeout"`
	}
	if err := json.Unmarshal([]byte(out.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.stdout)
	}
	if got.Phase != "ttfb" || !got.Timeout {
		t.Errorf("got %+v", got)
	}
}

func TestPartialFailuresExitNonZero(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			time.Sleep(200 * time.Millisecond) // trips the timeout once
		}
	}))
	defer srv.Close()

	out := run(t, Env{}, "-n", "3", "--timeout", "100ms", srv.URL)
	if out.code != ExitFailure {
		t.Errorf("exit %d, want %d", out.code, ExitFailure)
	}
	if !strings.Contains(out.stdout, "2 runs, 1 failed") || !strings.Contains(out.stderr, "1 of 3 runs failed") {
		t.Errorf("stdout:\n%s\nstderr:\n%s", out.stdout, out.stderr)
	}
}

func TestUserAgentAndHeaders(t *testing.T) {
	got := make(chan [2]string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- [2]string{r.UserAgent(), r.Header.Get("X-Api-Key")}
	}))
	defer srv.Close()

	out := run(t, Env{Version: "v1.2.3"}, "-H", "X-Api-Key: secret", srv.URL)
	if out.code != ExitOK {
		t.Fatalf("exit %d: %s", out.code, out.stderr)
	}
	seen := <-got
	gotUA, gotHeader := seen[0], seen[1]
	if gotUA != "reqtrace/v1.2.3" || gotHeader != "secret" {
		t.Errorf("UA=%q header=%q", gotUA, gotHeader)
	}
}

func TestUsageErrors(t *testing.T) {
	tests := map[string][]string{
		"no URL":        {},
		"two URLs":      {"a.com", "b.com"},
		"bad -n":        {"-n", "0", "a.com"},
		"bad scheme":    {"ftp://a.com"},
		"bad header":    {"-H", "nocolon", "a.com"},
		"unknown flag":  {"--nope", "a.com"},
		"bad redirects": {"--max-redirects", "-1", "a.com"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			if out := run(t, Env{}, args...); out.code != ExitUsage {
				t.Errorf("exit %d, want %d; stderr: %s", out.code, ExitUsage, out.stderr)
			}
		})
	}
}

func TestHelpAndVersion(t *testing.T) {
	if out := run(t, Env{}, "-h"); out.code != ExitOK || !strings.Contains(out.stderr, "Usage: reqtrace") {
		t.Errorf("-h: exit %d, stderr %q", out.code, out.stderr)
	}
	if out := run(t, Env{Version: "v9.9.9"}, "--version"); out.code != ExitOK || out.stdout != "reqtrace v9.9.9\n" {
		t.Errorf("--version: exit %d, stdout %q", out.code, out.stdout)
	}
}

func TestNormalizeURL(t *testing.T) {
	tests := map[string]string{
		"example.com":              "https://example.com/",
		"example.com/path?q=1":     "https://example.com/path?q=1",
		"http://example.com":       "http://example.com/",
		"https://example.com:8443": "https://example.com:8443/",
	}
	for in, want := range tests {
		got, err := normalizeURL(in)
		if err != nil || got != want {
			t.Errorf("normalizeURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"ftp://example.com", "https://", "http://%zz"} {
		if _, err := normalizeURL(bad); err == nil {
			t.Errorf("normalizeURL(%q) succeeded, want an error", bad)
		}
	}
}

func TestBarWidth(t *testing.T) {
	tests := []struct {
		flag, term, want int
	}{
		{0, 0, 40},   // unknown terminal
		{0, 80, 40},  // 80 columns
		{0, 50, 16},  // narrow: floor
		{0, 200, 60}, // wide: ceiling
		{30, 200, 30},
	}
	for _, tt := range tests {
		if got := barWidth(config{width: tt.flag}, Env{TermWidth: tt.term}); got != tt.want {
			t.Errorf("barWidth(flag=%d, term=%d) = %d, want %d", tt.flag, tt.term, got, tt.want)
		}
	}
}
