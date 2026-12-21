//go:build !windows

package mcpclient

import (
	"os/exec"
	"syscall"
)

type procTree struct {
	pgid int
}

func prepareProcTree(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func attachProcTree(cmd *exec.Cmd) *procTree {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return &procTree{pgid: cmd.Process.Pid}
}

func (pt *procTree) Kill() {
	if pt == nil || pt.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pt.pgid, syscall.SIGKILL)
	pt.pgid = 0
}
