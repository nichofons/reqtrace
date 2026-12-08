// Package cli implements the reqtrace command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nichofons/reqtrace/internal/render"
	"github.com/nichofons/reqtrace/internal/stats"
	"github.com/nichofons/reqtrace/internal/trace"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1 // a request failed (DNS, connect, TLS, timeout...)
	ExitUsage   = 2
)

// Env is everything Run needs from the outside world, so tests can supply
// their own.
type Env struct {
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// ColorCapable reports that stdout is a terminal that understands ANSI
	// escapes. Run still honors NO_COLOR, FORCE_COLOR, TERM=dumb and
	// --no-color.
	ColorCapable bool
	// ShowProgress allows a run counter on stderr during -n runs.
	ShowProgress bool
	// TermWidth is the terminal width in columns, or 0 if unknown.
	TermWidth int
	Version   string
}

type config struct {
	url          string
	runs         int
	json         bool
	noColor      bool
	timeout      time.Duration
	method       string
	headers      headerFlag
	noFollow     bool
	maxRedirects int
	reuse        bool
	insecure     bool
	width        int
	version      bool
}

const usageText = `Usage: reqtrace [flags] URL

Time an HTTP request phase by phase (DNS, TCP, TLS, time to first byte,
download) and draw a waterfall. URLs without a scheme default to https://.

Flags:
`

func newFlagSet(cfg *config, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("reqtrace", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.IntVar(&cfg.runs, "n", 1, "repeat the request `N` times and report p50/p95 per phase")
	fs.BoolVar(&cfg.json, "json", false, "print JSON instead of a waterfall")
	fs.BoolVar(&cfg.noColor, "no-color", false, "disable colors (also NO_COLOR=1 or a non-terminal stdout)")
	fs.DurationVar(&cfg.timeout, "timeout", 30*time.Second, "give up on a run after this `duration`, redirects included")
	fs.StringVar(&cfg.method, "X", http.MethodGet, "HTTP `method`")
	fs.Var(&cfg.headers, "H", "add a request `header` (\"Name: value\"); repeatable")
	fs.BoolVar(&cfg.noFollow, "no-follow", false, "do not follow redirects")
	fs.IntVar(&cfg.maxRedirects, "max-redirects", 10, "maximum redirects to follow")
	fs.BoolVar(&cfg.reuse, "reuse", false, "keep connections open between -n runs (later runs skip DNS/TCP/TLS)")
	fs.BoolVar(&cfg.insecure, "k", false, "skip TLS certificate verification")
	fs.BoolVar(&cfg.insecure, "insecure", false, "same as -k")
	fs.IntVar(&cfg.width, "width", 0, "waterfall width in `columns` (default: fit the terminal)")
	fs.BoolVar(&cfg.version, "version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprint(stderr, usageText)
		fs.PrintDefaults()
		fmt.Fprint(stderr, "\nExamples:\n  reqtrace example.com\n  reqtrace -n 20 --reuse https://example.com/api\n  reqtrace --json https://example.com | jq .total_ms\n")
	}
	return fs
}

// parseArgs parses flags that may appear before or after the URL.
func parseArgs(args []string, stderr io.Writer) (config, error) {
	var cfg config
	fs := newFlagSet(&cfg, stderr)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return cfg, err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if cfg.version {
		return cfg, nil
	}
	switch len(positional) {
	case 0:
		fs.Usage()
		return cfg, errors.New("missing URL")
	case 1:
		cfg.url = positional[0]
	default:
		return cfg, fmt.Errorf("expected one URL, got %d: %s", len(positional), strings.Join(positional, " "))
	}
	if cfg.runs < 1 {
		return cfg, fmt.Errorf("-n must be at least 1, got %d", cfg.runs)
	}
	if cfg.maxRedirects < 0 {
		return cfg, fmt.Errorf("--max-redirects must not be negative")
	}
	u, err := normalizeURL(cfg.url)
	if err != nil {
		return cfg, err
	}
	cfg.url = u
	return cfg, nil
}

// normalizeURL adds https:// when no scheme is given and rejects anything
// that is not http or https.
func normalizeURL(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q: use http or https", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid URL %q: missing host", raw)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), nil
}

// headerFlag collects repeated -H "Name: value" flags.
type headerFlag struct{ h http.Header }

func (f *headerFlag) String() string { return "" }

func (f *headerFlag) Set(v string) error {
	name, value, ok := strings.Cut(v, ":")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return fmt.Errorf("header %q must look like \"Name: value\"", v)
	}
	if f.h == nil {
		f.h = http.Header{}
	}
	f.h.Add(name, strings.TrimSpace(value))
	return nil
}

// Run executes reqtrace with args (excluding the program name) and returns
// the process exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	cfg, err := parseArgs(args, env.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return ExitOK
	case err != nil:
		fmt.Fprintf(env.Stderr, "reqtrace: %v\n", err)
		return ExitUsage
	case cfg.version:
		fmt.Fprintf(env.Stdout, "reqtrace %s\n", env.Version)
		return ExitOK
	}

	tracer := trace.New(trace.Options{
		Method:           strings.ToUpper(cfg.method),
		Header:           cfg.headers.h,
		Timeout:          cfg.timeout,
		FollowRedirects:  !cfg.noFollow,
		MaxRedirects:     cfg.maxRedirects,
		ReuseConnections: cfg.reuse,
		Insecure:         cfg.insecure,
		UserAgent:        "reqtrace/" + env.Version,
	})
	defer tracer.Close()

	opts := render.Options{Color: useColor(cfg, env), BarWidth: barWidth(cfg, env)}
	if cfg.runs == 1 {
		return runOnce(ctx, tracer, cfg, env, opts)
	}
	return runMany(ctx, tracer, cfg, env, opts)
}

func runOnce(ctx context.Context, tracer *trace.Tracer, cfg config, env Env, opts render.Options) int {
	res, err := tracer.Run(ctx, cfg.url)
	if err != nil {
		// Show the hops that did complete (e.g. a redirect before a failure).
		if len(res.Hops) > 0 && !cfg.json {
			_ = render.Result(env.Stdout, res, opts)
			fmt.Fprintln(env.Stdout)
		}
		return fail(env, cfg, err)
	}
	if cfg.json {
		err = render.ResultJSON(env.Stdout, res)
	} else {
		err = render.Result(env.Stdout, res, opts)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "reqtrace: %v\n", err)
		return ExitFailure
	}
	return ExitOK
}

func runMany(ctx context.Context, tracer *trace.Tracer, cfg config, env Env, opts render.Options) int {
	var (
		ok       []trace.Result
		failed   int
		firstErr error
	)
	progress := env.ShowProgress && !cfg.json
	for i := range cfg.runs {
		if ctx.Err() != nil {
			break
		}
		if progress {
			fmt.Fprintf(env.Stderr, "\r\x1b[2Krun %d/%d", i+1, cfg.runs)
		}
		res, err := tracer.Run(ctx, cfg.url)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		ok = append(ok, res)
	}
	if progress {
		fmt.Fprint(env.Stderr, "\r\x1b[2K")
	}
	if len(ok) == 0 {
		if firstErr == nil {
			firstErr = ctx.Err()
		}
		return fail(env, cfg, firstErr)
	}

	report := stats.Aggregate(ok)
	var err error
	if cfg.json {
		err = render.SummaryJSON(env.Stdout, report, failed)
	} else {
		err = render.Summary(env.Stdout, report, failed, opts)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "reqtrace: %v\n", err)
		return ExitFailure
	}
	if failed > 0 {
		fmt.Fprintf(env.Stderr, "reqtrace: %d of %d runs failed; first error: %v\n", failed, failed+len(ok), firstErr)
		return ExitFailure
	}
	return ExitOK
}

func fail(env Env, cfg config, err error) int {
	if cfg.json {
		_ = render.ErrorJSON(env.Stdout, err)
	}
	fmt.Fprintf(env.Stderr, "reqtrace: %s: %v\n", cfg.url, err)
	return ExitFailure
}

func useColor(cfg config, env Env) bool {
	// https://no-color.org: any non-empty value disables color.
	if cfg.noColor || cfg.json || env.Getenv("NO_COLOR") != "" {
		return false
	}
	// FORCE_COLOR keeps color in pipes and CI logs that render ANSI.
	if env.Getenv("FORCE_COLOR") != "" {
		return true
	}
	return env.ColorCapable && env.Getenv("TERM") != "dumb"
}

// barWidth leaves room for the label, value columns and the "ran 1/20" note.
func barWidth(cfg config, env Env) int {
	if cfg.width > 0 {
		return cfg.width
	}
	if env.TermWidth <= 0 {
		return render.DefaultBarWidth
	}
	return max(16, min(env.TermWidth-40, 60))
}
