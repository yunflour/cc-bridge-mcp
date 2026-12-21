//go:build windows

package tray

import (
	"testing"
	"unsafe"
)

func TestNotifyIconDataWSize(t *testing.T) {
	got := unsafe.Sizeof(notifyIconDataW{})
	want := uintptr(952) // NOTIFYICONDATAW_V2_SIZE on 64-bit Windows
	if unsafe.Sizeof(uintptr(0)) == 4 {
		want = 936 // NOTIFYICONDATAW_V2_SIZE on 32-bit Windows
	}
	if got != want {
		t.Fatalf("notifyIconDataW size = %d, want %d (Shell_NotifyIconW rejects invalid cbSize)", got, want)
	}
}

func TestLoadTrayIcon(t *testing.T) {
	hIcon, owned := loadTrayIcon(0)
	if hIcon == 0 {
		t.Fatal("expected non-zero HICON from embedded tray_icon_windows.png")
	}
	if !owned {
		t.Fatal("expected tray icon to be created from embedded PNG resource")
	}
	procDestroyIcon.Call(hIcon)
}
