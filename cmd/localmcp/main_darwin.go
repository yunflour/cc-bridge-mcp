//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func init() {
	// macOS AppKit (NSApplication / NSStatusBar) requires the main goroutine
	// to remain pinned to OS thread 0.
	runtime.LockOSThread()
}

func isMacAppBundlePath(p string) bool {
	return strings.Contains(filepath.ToSlash(p), ".app/Contents/MacOS/")
}

func shouldShowDockIcon(args0, exePath string, hideWindow, stdinIsTTY bool) bool {
	if hideWindow {
		return false
	}
	if isMacAppBundlePath(args0) {
		return true
	}
	if isMacAppBundlePath(exePath) && !stdinIsTTY {
		return true
	}
	return false
}

func detectShowDockIcon(hideWindow bool) bool {
	args0 := ""
	if len(os.Args) > 0 {
		args0 = os.Args[0]
	}
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	stdinIsTTY := false
	if fi, err := os.Stdin.Stat(); err == nil {
		stdinIsTTY = (fi.Mode() & os.ModeCharDevice) != 0
	}
	return shouldShowDockIcon(args0, exe, hideWindow, stdinIsTTY)
}
