//go:build !windows

package core

import (
	"os"
	"os/exec"
	"sync"
)

var (
	windowHookMu sync.RWMutex
	windowHookFn func(hidden bool)
)

// SetWindowVisibilityHook registers the process-level callback invoked when HideWindow changes from /admin.
func SetWindowVisibilityHook(fn func(hidden bool)) {
	windowHookMu.Lock()
	windowHookFn = fn
	windowHookMu.Unlock()
}

// ApplyConsoleWindowHidden invokes the registered console window visibility hook if configured.
func ApplyConsoleWindowHidden(hidden bool) {
	windowHookMu.RLock()
	fn := windowHookFn
	windowHookMu.RUnlock()
	if fn != nil {
		fn(hidden)
	}
}

// IsConsoleWindowVisible is a no-op on non-Windows platforms.
func IsConsoleWindowVisible() bool {
	return false
}

// SetConsoleWindowVisible is a no-op on non-Windows platforms.
func SetConsoleWindowVisible(_ bool) (bool, bool) {
	return false, false
}

// StartRestartProcess launches the replacement LocalMCP process on restart / self-update.
func StartRestartProcess(exe string, args []string, workDir string, env []string, _ bool) (int, error) {
	c := exec.Command(exe, args...)
	c.Dir = workDir
	c.Env = env
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		return 0, err
	}
	return c.Process.Pid, nil
}
