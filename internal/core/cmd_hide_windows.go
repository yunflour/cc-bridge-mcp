//go:build windows

package core

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

// HideWindow configures cmd on Windows to run silently without creating or showing a console window.
func HideWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return nil
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
	return cmd
}
