//go:build windows

package termutil

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableANSI turns on ENABLE_VIRTUAL_TERMINAL_PROCESSING, which Windows 10+
// consoles need before they interpret color escapes.
func enableANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return false
	}
	if mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0 {
		return true
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
