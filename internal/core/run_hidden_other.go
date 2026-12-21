//go:build !windows

package core

import (
	"context"
	"io"
)

// HiddenProcess represents a process started on a dedicated hidden desktop (Windows only).
type HiddenProcess struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser
}

func (p *HiddenProcess) Wait() (int, error) { return 0, nil }
func (p *HiddenProcess) Kill() error        { return nil }

// ShouldRunOnDefaultDesktop reports whether the target executable is already running visibly
// on the interactive Default desktop (Windows only).
func ShouldRunOnDefaultDesktop(_ string, _ []string) bool {
	return false
}

// StartHiddenProcess is only used on Windows; non-Windows falls back to standard exec.
func StartHiddenProcess(_ string, _ []string, _ string, _ []string, _ bool) (*HiddenProcess, bool, error) {
	return nil, false, nil
}

// RunHiddenCommand is only used on Windows; non-Windows falls back to standard exec.
func RunHiddenCommand(_ context.Context, _ string, _ []string, _ string, _ []string) (stdout, stderr string, exitCode int, timedOut bool, used bool) {
	return "", "", 0, false, false
}