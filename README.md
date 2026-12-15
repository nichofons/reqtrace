# reqtrace

[![CI](https://github.com/nichofons/reqtrace/actions/workflows/ci.yml/badge.svg)](https://github.com/nichofons/reqtrace/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/nichofons/reqtrace.svg)](https://pkg.go.dev/github.com/nichofons/reqtrace)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

`reqtrace` times an HTTP request phase by phase (DNS lookup, TCP connect, TLS
handshake, time to first byte, download) and draws the result as a waterfall
in your terminal. It answers "why is this request slow?" without opening
browser dev tools or decoding `curl -w` format strings.

![reqtrace output: a colored waterfall for go.dev, then p50/p95 over 10 runs](docs/demo.svg)

## Install

With Go 1.26 or newer:

```sh
go install github.com/nichofons/reqtrace@latest
```

Or download a prebuilt binary for Linux, macOS or Windows from the
[releases page](https://github.com/nichofons/reqtrace/releases).

## Usage

```sh
reqtrace example.com                      # https:// is assumed
reqtrace http://example.com               # plain HTTP: no TLS phase
reqtrace -n 20 example.com                # 20 cold runs, p50 and p95 per phase
reqtrace -n 20 --reuse example.com        # keep the connection: later runs skip DNS/TCP/TLS
reqtrace --json example.com | jq .total_ms
reqtrace -X POST -H "Authorization: Bearer $TOKEN" https://api.example.com/v1/items
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `-n N` | `1` | Repeat the request N times and report p50 / p95 per phase |
| `--json` | off | Print JSON instead of a waterfall |
| `--reuse` | off | Keep connections open between `-n` runs |
| `--timeout D` | `30s` | Give up on a run after duration D, redirects included |
| `--no-follow` | off | Report the redirect instead of following it |
| `--max-redirects N` | `10` | Redirect limit |
| `-X METHOD` | `GET` | HTTP method |
| `-H "Name: value"` | | Extra request header, repeatable |
| `-k`, `--insecure` | off | Skip TLS certificate verification |
| `--no-color` | off | Disable colors |
| `--width N` | fit terminal | Waterfall width in columns |

Flags can go before or after the URL.

### What the phases mean

| Phase | From → to | What a large value usually means |
| --- | --- | --- |
| DNS | lookup start → addresses returned | Slow or distant resolver, no local cache |
| TCP | connect start → handshake done | Network distance (about one round trip) |
| TLS | ClientHello → handshake done | Round trips, certificate chain size, OCSP |
| TTFB | connection ready → first response byte | Server processing time |
| Download | first byte → last body byte | Body size, bandwidth |

`Total` is the wall time from sending the request to reading the last byte.

## Behavior worth knowing

- **Reused connections.** When a request rides an existing keep-alive
  connection, DNS, TCP and TLS did not happen, so they are shown as
  `reused connection` instead of as zero-width bars. With `-n` they count as
  0 ms in the percentiles (they cost nothing) and the table notes how many
  runs actually paid for them, for example `ran 1/20`.
- **Cold by default.** Each `-n` run uses a fresh connection pool so you
  measure what a new visitor sees. Add `--reuse` to measure a warm client.
  Your operating system may still cache DNS answers between runs, which is
  why later runs often show sub-millisecond lookups.
- **HTTP vs HTTPS.** Plain `http://` URLs have no TLS row at all. IP
  addresses skip DNS (`IP address, no lookup`).
- **Redirects** are followed by default, and every hop gets its own
  waterfall plus a combined total. A redirect to the same host reuses the
  connection, which the second waterfall shows. As in Go's `net/http`,
  `Authorization` and `Cookie` headers are dropped when a redirect leaves the
  original host, and 301/302/303 turn a POST into a GET.
- **Timeouts and failures** name the phase that was running:
  `timed out during TLS after 2s`, `TCP failed after 3ms: connection refused`.
- **Color** is only used when stdout is a terminal. `NO_COLOR=1`,
  `TERM=dumb` and `--no-color` turn it off; `FORCE_COLOR=1` turns it on for
  CI logs. JSON output never contains color.
- **HTTP status codes are not failures.** A 404 or 500 is still a timed
  response, so it exits 0.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Every run got a response |
| 1 | At least one run failed (DNS, connect, TLS, timeout, ...) |
| 2 | Bad arguments |

## JSON output

A single run lists each hop with its phases. Durations are milliseconds,
rounded to the microsecond.

```json
{
  "hops": [
    {
      "method": "GET",
      "url": "http://example.com/",
      "status": 200,
      "proto": "HTTP/1.1",
      "remote_addr": "104.20.23.154:80",
      "reused": false,
      "bytes": 577,
      "phases": [
        { "phase": "dns", "start_ms": 0.522, "duration_ms": 8.013, "skipped": false },
        { "phase": "tcp", "start_ms": 9.056, "duration_ms": 15.756, "skipped": false },
        { "phase": "ttfb", "start_ms": 24.811, "duration_ms": 18.181, "skipped": false },
        { "phase": "download", "start_ms": 42.993, "duration_ms": 0, "skipped": false }
      ],
      "total_ms": 42.993
    }
  ],
  "total_ms": 42.993
}
```

With `-n`, you get one summary per phase instead:

```json
{
  "method": "GET",
  "url": "https://example.com/",
  "status": 200,
  "proto": "HTTP/2.0",
  "runs": 20,
  "failed": 0,
  "phases": [
    { "phase": "tls", "ran": 20, "min_ms": 27.6, "p50_ms": 31.2, "p95_ms": 44.0, "max_ms": 51.3, "mean_ms": 33.1 }
  ],
  "total": { "min_ms": 101.4, "p50_ms": 127.0, "p95_ms": 156.2, "max_ms": 170.8, "mean_ms": 130.5 }
}
```

(The `phases` array above is shortened.) Failures print
`{"error": "...", "phase": "tls", "timeout": true}` and exit 1, so a CI step
can gate on latency:

```sh
p95=$(reqtrace -n 20 --json https://staging.example.com/health | jq '.total.p95_ms')
awk -v v="$p95" 'BEGIN { exit !(v < 300) }' || { echo "p95 ${p95}ms is over budget"; exit 1; }
```

## How it works

Go's [`net/http/httptrace`](https://pkg.go.dev/net/http/httptrace) lets a
request carry callbacks that the transport calls as it goes: `DNSStart`,
`ConnectDone`, `TLSHandshakeStart`, `GotConn`, `GotFirstResponseByte` and so
on. reqtrace records a timestamp for each and turns the timestamps into spans
on a timeline. A few details took more care than the happy path:

- **Pure timing math.** The callbacks only record timestamps. Turning them
  into spans is a pure function, so the phase logic is unit-tested with
  synthetic timelines and no network.
- **Happy Eyeballs.** On dual-stack hosts the dialer may try IPv6 and IPv4 in
  parallel, so `ConnectStart` fires more than once and some `ConnectDone`
  calls carry errors. reqtrace keeps the first start and the first
  successful finish.
- **Callbacks on other goroutines.** DNS and connect callbacks run on the
  transport's dial goroutine, and a dial can lose the race to a pooled
  connection and report events late. Recording is mutex-guarded, and the
  `GotConn` "reused" flag overrides any stray setup events.
- **Redirects by hand.** A trace attached to a request is shared by every
  redirect `http.Client` follows, which would merge all hops into one muddle.
  reqtrace disables automatic redirects and follows them itself so each hop
  gets its own trace, while keeping the client's header and method rules.
- **Percentiles** use linear interpolation between closest ranks (NumPy's
  default), and the p50 waterfall lays median phases end to end.
- **Timer resolution on Windows.** `time.Now` there advances in steps of
  roughly 0.5 ms, so a phase that finishes faster, typically downloading a
  small body that arrived with the headers, can read as 0 ms. Linux and
  macOS report microseconds.

## Use it as a library

The timing code is a public package, so other Go programs can time requests
the same way the CLI does:

```go
import "github.com/nichofons/reqtrace/trace"

tr := trace.New(trace.Options{Timeout: 10 * time.Second})
defer tr.Close()

res, err := tr.Run(ctx, "https://go.dev")
if err != nil {
	var pe *trace.PhaseError
	if errors.As(err, &pe) {
		log.Printf("failed during %s after %s", pe.Phase, pe.Elapsed)
	}
	return err
}
for _, s := range res.Final().Spans {
	fmt.Println(s.Phase.Key(), s.Duration, s.Skipped)
}
```

Each run starts cold (new DNS lookup, TCP connection and TLS handshake)
unless `Options.ReuseConnections` is set. The other packages stay internal:
only `trace` is part of the supported API.

Code layout:

```text
main.go               wires the CLI to the real terminal
trace                 public package: httptrace hooks, timeline → spans, redirects, errors
internal/stats        percentiles and per-phase aggregation across runs
internal/render       waterfall, p50/p95 table, JSON
internal/cli          flags, color decisions, the -n loop, exit codes
internal/termutil     TTY detection, width, Windows ANSI support
```

## Development

```sh
go test ./...                              # unit and httptest integration tests
go test -race ./...                        # needs cgo
golangci-lint run                          # config in .golangci.yml
go test ./internal/render -update          # regenerate golden files after a layout change
```

Integration tests run against local `httptest` servers (plain, TLS, slow,
redirecting), so the suite needs no network access. CI runs the tests on
Linux, macOS and Windows, plus golangci-lint. Pushing a `v*` tag builds
release binaries with GoReleaser.

## License

[MIT](LICENSE)
