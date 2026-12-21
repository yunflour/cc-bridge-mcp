package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceIdentityAndroidDetectionAndMigration(t *testing.T) {
	if got := DevicePrefix("android"); got != "and" {
		t.Fatalf("DevicePrefix(android) = %q, want and", got)
	}
	if got := PlatformLabel("android"); got != "Android" {
		t.Fatalf("PlatformLabel(android) = %q, want Android", got)
	}
	if got := NodePlatform("android"); got != "android" {
		t.Fatalf("NodePlatform(android) = %q, want android", got)
	}
	if got := DetectRuntimeOS(map[string]string{"LOCALMCP_ANDROID_BRIDGE": "http://127.0.0.1:9999"}); got != "android" {
		t.Fatalf("DetectRuntimeOS with bridge = %q, want android", got)
	}

	tmp := t.TempDir()
	// Pre-seed a legacy Android device-id.json that had lin_ prefix when GOOS=linux.
	legacy := DeviceIdentity{
		DeviceID:  "lin_abc123def456",
		CreatedAt: "2026-01-01T00:00:00Z",
		Platform:  "linux",
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(filepath.Join(tmp, "device-id.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("LOCALMCP_DEVICE_NAME", "Xiaomi 14")
	migrated := ResolveOrCreateDeviceID(tmp, "android", "")
	if migrated.DeviceID != "and_abc123def456" {
		t.Fatalf("migrated DeviceID = %q, want and_abc123def456", migrated.DeviceID)
	}
	if migrated.Platform != "android" || migrated.DeviceName != "Xiaomi 14" {
		t.Fatalf("unexpected migrated identity: %+v", migrated)
	}

	// Verify persisted file also updated.
	persistedRaw, err := os.ReadFile(filepath.Join(tmp, "device-id.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(persistedRaw), `"and_abc123def456"`) {
		t.Fatalf("persisted device-id.json not migrated: %s", string(persistedRaw))
	}

	// Verify NewRuntimeConfig uses Android platform & device name for ServerName.
	t.Setenv("LOCALMCP_ANDROID_BRIDGE", "http://127.0.0.1:12345")
	t.Setenv("MCP_SERVER_NAME", "")
	cfg := NewRuntimeConfig(tmp)
	st := cfg.State()
	if st.Platform != "android" {
		t.Fatalf("ConfigState.Platform = %q, want android", st.Platform)
	}
	if !strings.HasPrefix(st.DeviceID, "and_") {
		t.Fatalf("ConfigState.DeviceID = %q, want prefix and_", st.DeviceID)
	}
	if st.ServerName != "LocalMCP (Xiaomi 14)" {
		t.Fatalf("ConfigState.ServerName = %q, want LocalMCP (Xiaomi 14)", st.ServerName)
	}
}
