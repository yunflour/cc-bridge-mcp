//go:build windows

package core

import (
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// bindChildLifetime places cmd's process into a Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE. When this process exits for any reason
// (normal shutdown, Ctrl+C, crash, or being force-killed), the OS closes the
// job handle and terminates every process still in the job. This prevents the
// tunnel client (frpc/cloudflared/ssh) from being orphaned when the parent is
// killed hard, which otherwise leaves stale clients holding the proxy name.
//
// The returned release closes the job handle and is idempotent; call it once
// the child has exited or has been killed.
func bindChildLifetime(cmd *exec.Cmd) (release func(), err error) {
	if cmd == nil || cmd.Process == nil {
		return func() {}, nil
	}
	job, e := windows.CreateJobObject(nil, nil)
	if e != nil {
		return func() {}, e
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, e = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); e != nil {
		_ = windows.CloseHandle(job)
		return func() {}, e
	}
	// AssignProcessToJobObject needs PROCESS_SET_QUOTA and PROCESS_TERMINATE.
	proc, e := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if e != nil {
		_ = windows.CloseHandle(job)
		return func() {}, e
	}
	defer func() { _ = windows.CloseHandle(proc) }()
	if e = windows.AssignProcessToJobObject(job, proc); e != nil {
		_ = windows.CloseHandle(job)
		return func() {}, e
	}
	var once sync.Once
	return func() { once.Do(func() { _ = windows.CloseHandle(job) }) }, nil
}

// BindChildLifetime attaches cmd's process to a kill-on-close Windows Job Object so killing or closing releases its entire process tree.
func BindChildLifetime(cmd *exec.Cmd) (release func(), err error) {
	return bindChildLifetime(cmd)
}

