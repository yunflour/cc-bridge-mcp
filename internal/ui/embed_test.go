package ui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServeDeviceIconPlatformAndPreset(t *testing.T) {
	androidPNG, err := publicFS.ReadFile("public/presets/android.png")
	if err != nil || len(androidPNG) == 0 {
		t.Fatalf("missing embedded presets/android.png: %v", err)
	}
	winPNG, err := publicFS.ReadFile("public/presets/windows.png")
	if err != nil || len(winPNG) == 0 {
		t.Fatalf("missing embedded presets/windows.png: %v", err)
	}
	cloudPNG, err := publicFS.ReadFile("public/presets/cloud.png")
	if err != nil || len(cloudPNG) == 0 {
		t.Fatalf("missing embedded presets/cloud.png: %v", err)
	}

	// Default on Android serves presets/android.png.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/favicon.png", nil)
	if !ServeDeviceIcon(rec, req, "", "android") || rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), androidPNG) {
		t.Fatalf("android default icon mismatch: status=%d len=%d", rec.Code, rec.Body.Len())
	}

	// Default on Windows serves presets/windows.png.
	recWin := httptest.NewRecorder()
	if !ServeDeviceIcon(recWin, req, "", "win32") || recWin.Code != http.StatusOK || !bytes.Equal(recWin.Body.Bytes(), winPNG) {
		t.Fatalf("win32 default icon mismatch: status=%d len=%d", recWin.Code, recWin.Body.Len())
	}

	// Explicit user preset overrides platform default.
	recOverride := httptest.NewRecorder()
	if !ServeDeviceIcon(recOverride, req, "cloud", "android") || recOverride.Code != http.StatusOK || !bytes.Equal(recOverride.Body.Bytes(), cloudPNG) {
		t.Fatalf("preset override mismatch: status=%d len=%d", recOverride.Code, recOverride.Body.Len())
	}
}
