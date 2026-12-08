// Package termutil detects terminal capabilities for stdout.
package termutil

import (
	"os"

	"golang.org/x/term"
)

// IsTerminal reports whether f is an interactive terminal.
func IsTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

// Width returns the terminal width of f in columns, or 0 if unknown.
func Width(f *os.File) int {
	w, _, err := term.GetSize(int(f.Fd()))
	if err != nil {
		return 0
	}
	return w
}

// EnableANSI makes f accept ANSI escape sequences and reports whether it
// does. This is a no-op on Unix; on Windows it turns on virtual terminal
// processing for the console.
func EnableANSI(f *os.File) bool {
	return enableANSI(f)
}
