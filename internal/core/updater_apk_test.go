package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpectedAssetNamesAndroidApp(t *testing.T) {
	t.Setenv("LOCALMCP_ANDROID_BRIDGE", "http://127.0.0.1:19999")
	t.Setenv("LOCALMCP_NATIVE_LIB_DIR", "/data/app/test/lib/arm64")
	got := expectedAssetNames()
	if len(got) == 0 || !strings.HasSuffix(got[0], ".apk") {
		t.Fatalf("expected .apk asset on Android app runtime, got %v", got)
	}
}

func TestDownloadAndInstallAndroidAPK(t *testing.T) {
	apkBytes := append([]byte{'P', 'K', 0x03, 0x04}, make([]byte, 2048)...)
	sum := sha256.Sum256(apkBytes)
	wantHash := hex.EncodeToString(sum[:])

	var gotToken, gotPath string
	bridgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/install-apk" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotToken = r.Header.Get("X-Bridge-Token")
		var body struct {
			Path string `json:"path"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPath = body.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"method":"shizuku","installed":true}`))
	}))
	defer bridgeSrv.Close()

	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localmcp-android-arm64.apk":
			_, _ = w.Write(apkBytes)
		case "/checksums.txt":
			_, _ = w.Write([]byte(wantHash + "  localmcp-android-arm64.apk\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dlSrv.Close()

	tmpDir := t.TempDir()
	t.Setenv("TMPDIR", tmpDir)
	t.Setenv("TEMP", tmpDir)
	t.Setenv("TMP", tmpDir)
	t.Setenv("LOCALMCP_ANDROID_BRIDGE", bridgeSrv.URL)
	t.Setenv("LOCALMCP_ANDROID_BRIDGE_TOKEN", "secret-bridge-tok")

	err := DownloadAndSwapBinary(
		context.Background(),
		dlSrv.URL+"/localmcp-android-arm64.apk",
		dlSrv.URL+"/checksums.txt",
		"localmcp-android-arm64.apk",
		"",
	)
	if err != nil {
		t.Fatalf("DownloadAndSwapBinary Android APK failed: %v", err)
	}
	if gotToken != "secret-bridge-tok" {
		t.Fatalf("expected bridge token secret-bridge-tok, got %q", gotToken)
	}
	wantPath := filepath.Join(tmpDir, "updates", "localmcp-update.apk")
	if gotPath != wantPath {
		t.Fatalf("expected APK path %q, got %q", wantPath, gotPath)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected downloaded APK to exist at %q: %v", wantPath, err)
	}
}
