//go:build !windows

package core

import "os/exec"

// bindChildLifetime is a no-op on non-Windows platforms.
func bindChildLifetime(cmd *exec.Cmd) (release func(), err error) {
	return func() {}, nil
}

// BindChildLifetime is a cross-platform wrapper around bindChildLifetime.
func BindChildLifetime(cmd *exec.Cmd) (release func(), err error) {
	return bindChildLifetime(cmd)
}

