//go:build !windows

package main

import "time"

// On non-Windows hosts, approvals are resolved through the local loopback Admin Panel (http://127.0.0.1:8765/admin).
func showNativeApprovalDialog(title, message string, timeout time.Duration) (bool, bool) {
	return false, false
}
