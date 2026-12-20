//go:build windows

package main

import (
	"syscall"
	"time"
	"unsafe"
)

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procMessageBoxW         = user32.NewProc("MessageBoxW")
	procMessageBoxTimeoutW  = user32.NewProc("MessageBoxTimeoutW")
)

const (
	mbYesNo         = 0x00000004
	mbIconWarning   = 0x00000030
	mbDefButton2    = 0x00000100 // Default focus on "No" to prevent accidental Enter key confirmation
	mbSetForeground = 0x00010000
	mbTopMost       = 0x00040000
	mbSystemModal   = 0x00001000

	idYes     = 6
	idNo      = 7
	idTimeout = 32000
)

// showNativeApprovalDialog pops up a topmost Win32 dialog without third-party dependencies.
// Returns (approved, userClicked).
func showNativeApprovalDialog(title, message string, timeout time.Duration) (bool, bool) {
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return false, false
	}
	msgPtr, err := syscall.UTF16PtrFromString(message)
	if err != nil {
		return false, false
	}

	flags := uintptr(mbYesNo | mbIconWarning | mbDefButton2 | mbSetForeground | mbTopMost | mbSystemModal)
	ms := uintptr(timeout.Milliseconds())
	if ms == 0 {
		ms = 300000
	}

	if err := procMessageBoxTimeoutW.Find(); err == nil {
		ret, _, _ := procMessageBoxTimeoutW.Call(
			0,
			uintptr(unsafe.Pointer(msgPtr)),
			uintptr(unsafe.Pointer(titlePtr)),
			flags,
			0,
			ms,
		)
		if ret == idTimeout {
			return false, false
		}
		if ret == idYes {
			return true, true
		}
		if ret == idNo {
			return false, true
		}
		return false, false
	}

	ret, _, _ := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		flags,
	)
	return ret == idYes, true
}
