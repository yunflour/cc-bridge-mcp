package core

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const deviceIDAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

var (
	deviceIDPattern    = regexp.MustCompile(`^(?:win|mac|lin|and|dev)_[a-z0-9]{8,24}$`)
	profileSlugInvalid = regexp.MustCompile(`[^a-z0-9_-]+`)
)

// DeviceIdentity holds the persistent machine/instance identifier.
type DeviceIdentity struct {
	DeviceID   string `json:"deviceId"`
	CreatedAt  string `json:"createdAt"`
	Platform   string `json:"platform"`
	DeviceName string `json:"deviceName,omitempty"`
	Arch       string `json:"arch,omitempty"`
}

// DetectRuntimeOS returns the effective runtime OS, distinguishing Android
// (where the Go binary is compiled as linux/arm64) from desktop Linux.
func DetectRuntimeOS(env map[string]string) string {
	if runtime.GOOS == "android" {
		return "android"
	}
	lookup := func(key string) string {
		if env != nil {
			if v := strings.TrimSpace(env[key]); v != "" {
				return v
			}
		}
		return strings.TrimSpace(os.Getenv(key))
	}
	if lookup("LOCALMCP_ANDROID_BRIDGE") != "" || lookup("ANDROID_ROOT") != "" || lookup("ANDROID_DATA") != "" {
		return "android"
	}
	return runtime.GOOS
}

// ResolveDeviceName returns a human-readable device name (Android model/device name,
// desktop hostname, or OS label as fallback).
func ResolveDeviceName(env map[string]string, goos string) string {
	lookup := func(key string) string {
		if env != nil {
			if v := strings.TrimSpace(env[key]); v != "" {
				return v
			}
		}
		return strings.TrimSpace(os.Getenv(key))
	}
	if custom := lookup("LOCALMCP_DEVICE_NAME"); custom != "" {
		custom, _ = TruncateUTF8Bytes(custom, 64)
		return custom
	}
	if host, err := os.Hostname(); err == nil {
		h := strings.TrimSpace(host)
		lower := strings.ToLower(h)
		if h != "" && lower != "localhost" && lower != "localhost.localdomain" && lower != "unknown" {
			h, _ = TruncateUTF8Bytes(h, 64)
			return h
		}
	}
	return PlatformLabel(goos)
}

// DevicePrefix returns the canonical platform prefix used by LocalMCP device IDs.
func DevicePrefix(goos string) string {
	switch goos {
	case "windows", "win32":
		return "win"
	case "darwin":
		return "mac"
	case "android":
		return "and"
	case "linux":
		return "lin"
	default:
		return "dev"
	}
}

// SanitizeProfileSlug normalizes an instance profile name into a safe filesystem slug.
func SanitizeProfileSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = profileSlugInvalid.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 32 {
		s = s[:32]
	}
	if s == "" || s == "default" {
		return ""
	}
	return s
}

func randomAlphaNum(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	out := make([]byte, n)
	for i, b := range buf {
		out[i] = deviceIDAlphabet[int(b)%len(deviceIDAlphabet)]
	}
	return string(out)
}

// ResolveOrCreateDeviceID loads or creates a stable device ID under artifactDir.
func ResolveOrCreateDeviceID(artifactDir, goos, instanceID string) DeviceIdentity {
	if goos == "" {
		goos = DetectRuntimeOS(nil)
	}
	deviceName := ResolveDeviceName(nil, goos)
	fileName := "device-id.json"
	if slug := SanitizeProfileSlug(instanceID); slug != "" {
		fileName = "device-id-" + slug + ".json"
	}
	idPath := filepath.Join(artifactDir, fileName)
	if raw, err := os.ReadFile(idPath); err == nil {
		var ident DeviceIdentity
		if json.Unmarshal(raw, &ident) == nil && deviceIDPattern.MatchString(ident.DeviceID) {
			dirty := false
			// Auto-migrate legacy Android IDs that were previously tagged as lin_ because GOOS=linux.
			if goos == "android" && strings.HasPrefix(ident.DeviceID, "lin_") {
				ident.DeviceID = "and_" + strings.TrimPrefix(ident.DeviceID, "lin_")
				ident.Platform = "android"
				dirty = true
			}
			if ident.Platform == "" || (goos == "android" && ident.Platform != "android") {
				ident.Platform = goos
				dirty = true
			}
			if deviceName != "" && ident.DeviceName != deviceName {
				ident.DeviceName = deviceName
				dirty = true
			}
			if ident.Arch == "" {
				ident.Arch = runtime.GOARCH
				dirty = true
			}
			if dirty {
				if data, merr := json.MarshalIndent(ident, "", "  "); merr == nil {
					_ = os.WriteFile(idPath, data, 0o600)
				}
			}
			return ident
		}
	}
	ident := DeviceIdentity{
		DeviceID:   DevicePrefix(goos) + "_" + randomAlphaNum(12),
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Platform:   goos,
		DeviceName: deviceName,
		Arch:       runtime.GOARCH,
	}
	_ = os.MkdirAll(artifactDir, 0o700)
	if data, err := json.MarshalIndent(ident, "", "  "); err == nil {
		_ = os.WriteFile(idPath, data, 0o600)
	}
	return ident
}
