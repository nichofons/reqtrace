// Command reqtrace times an HTTP request phase by phase (DNS, TCP connect,
// TLS handshake, time to first byte, download) and draws a waterfall.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"

	"github.com/nichofons/reqtrace/internal/cli"
	"github.com/nichofons/reqtrace/internal/termutil"
)

// version is set by the release build (-ldflags "-X main.version=...").
var version = ""

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	stdoutTTY := termutil.IsTerminal(os.Stdout)
	return cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
		Getenv:       os.Getenv,
		ColorCapable: stdoutTTY && termutil.EnableANSI(os.Stdout),
		ShowProgress: termutil.IsTerminal(os.Stderr) && termutil.EnableANSI(os.Stderr),
		TermWidth:    termutil.Width(os.Stdout),
		Version:      resolveVersion(),
	})
}

// resolveVersion prefers the release ldflags value, then the module version
// recorded by `go install ...@vX.Y.Z`.
func resolveVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
