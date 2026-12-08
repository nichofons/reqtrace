//go:build !windows

package termutil

import "os"

func enableANSI(*os.File) bool { return true }
