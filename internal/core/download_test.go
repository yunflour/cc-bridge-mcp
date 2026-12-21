package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakePlatformBinary(size int) []byte {
	if size < 16 {
		size = 16
	}
	b := bytes.Repeat([]byte{0x90}, size)
	switch runtime.GOOS {
	case "windows":
		b[0], b[1] = 'M', 'Z'
	case "linux":
		b[0], b[1], b[2], b[3] = 0x7f, 'E', 'L', 'F'
	case "darwin":
		b[0], b[1], b[2], b[3] = 0xcf, 0xfa, 0xed, 0xfe
	}
	return b
}

func TestBuildGitHubDownloadCandidates(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	raw := "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-amd64.exe"

	// Non-GitHub URL should only produce direct candidate.
	nonGH := buildGitHubDownloadCandidates("https://example.com/tool.bin")
	if len(nonGH) != 1 || !nonGH[0].Direct {
		t.Fatalf("expected 1 direct candidate for non-GitHub URL, got %+v", nonGH)
	}

	// Default GitHub URL includes direct + built-in mirrors.
	t.Setenv("LOCALMCP_GITHUB_MIRROR", "")
	cands := buildGitHubDownloadCandidates(raw)
	if len(cands) < 3 {
		t.Fatalf("expected direct + built-in mirrors, got %d: %+v", len(cands), cands)
	}

	// Disabled mirrors via env.
	t.Setenv("LOCALMCP_GITHUB_MIRROR", "off")
	disabled := buildGitHubDownloadCandidates(raw)
	if len(disabled) != 1 || !disabled[0].Direct {
		t.Fatalf("expected only direct when mirrors disabled, got %+v", disabled)
	}

	// Custom mirror takes top priority.
	t.Setenv("LOCALMCP_GITHUB_MIRROR", "https://mirror.example.org")
	custom := buildGitHubDownloadCandidates(raw)
	if len(custom) < 2 || custom[0].URL != "https://mirror.example.org/"+raw {
		t.Fatalf("expected custom mirror first, got %+v", custom)
	}
}

func TestDownloadFileWithFallbackSkipsHTMLAndStall(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	goodPayload := fakePlatformBinary(4096)

	// Mirror 1: returns HTTP 200 with HTML error page (must be rejected).
	htmlMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>" + strings.Repeat(" ", 4096)))
	}))
	defer htmlMirror.Close()

	// Mirror 2: accepts request, sends partial bytes, then stalls (must trigger stall timeout).
	stallMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(goodPayload[:64])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer stallMirror.Close()

	// Mirror 3: returns valid binary.
	goodMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(goodPayload)
	}))
	defer goodMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", htmlMirror.URL+","+stallMirror.URL+","+goodMirror.URL)

	dest := filepath.Join(t.TempDir(), "bin", "tool"+exeExt())
	var stages []string
	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "test-tool",
		URL:          "https://github.com/example/repo/releases/latest/download/tool",
		DestPath:     dest,
		MinBytes:     1024,
		ExpectBinary: true,
		StallTimeout: 300 * time.Millisecond,
		OnProgress: func(p DownloadProgress) {
			stages = append(stages, p.Stage)
		},
	})
	if err != nil {
		t.Fatalf("DownloadFileWithFallback failed: %v", err)
	}
	if res.Bytes != int64(len(goodPayload)) {
		t.Fatalf("downloaded bytes = %d, want %d", res.Bytes, len(goodPayload))
	}
	if !strings.Contains(res.Source, "127.0.0.1") {
		t.Fatalf("unexpected source: %q", res.Source)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, goodPayload) {
		t.Fatalf("saved file mismatch: err=%v len=%d", err, len(got))
	}
	if len(stages) == 0 {
		t.Fatalf("expected progress callbacks to be invoked")
	}
}

func TestDownloadAndExtractZipWithFallback(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	goodPayload := fakePlatformBinary(4096)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, err := zw.Create("frp_0.61.1/frpc" + exeExt())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(goodPayload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()

	// First mirror returns corrupted non-zip bytes; second returns valid zip.
	badMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("not-a-zip"), 600))
	}))
	defer badMirror.Close()

	goodMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer goodMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", badMirror.URL+","+goodMirror.URL)

	dest := filepath.Join(t.TempDir(), "bin", "frpc"+exeExt())
	res, err := DownloadAndExtractZipWithFallback(context.Background(), DownloadOptions{
		Name:         "frpc",
		URL:          "https://github.com/fatedier/frp/releases/download/v0.61.1/frp.zip",
		DestPath:     dest,
		MinBytes:     100,
		ExpectBinary: true,
	}, "frpc"+exeExt())
	if err != nil {
		t.Fatalf("DownloadAndExtractZipWithFallback failed: %v", err)
	}
	if res.Bytes != int64(len(goodPayload)) {
		t.Fatalf("extracted bytes = %d, want %d", res.Bytes, len(goodPayload))
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, goodPayload) {
		t.Fatalf("extracted binary mismatch: err=%v len=%d", err, len(got))
	}
}

func TestExtractReleaseTagFromLocation(t *testing.T) {
	cases := map[string]string{
		"https://github.com/x500x/local-mcp-go/releases/tag/v0.2.22-go":                   "v0.2.22-go",
		"https://gh-proxy.com/https://github.com/x500x/local-mcp-go/releases/tag/v1.0.0": "v1.0.0",
		"https://github.com/x500x/local-mcp-go/releases/tag/v0.3.0?ref=latest":           "v0.3.0",
		"https://github.com/x500x/local-mcp-go/releases":                                  "",
	}
	for in, want := range cases {
		if got := extractReleaseTagFromLocation(in); got != want {
			t.Fatalf("extractReleaseTagFromLocation(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDownloadFailureIncludesManualHint(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	deadMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer deadMirror.Close()

	// Disable built-in mirrors and point directly to dead server (non-GitHub URL).
	dest := filepath.Join(t.TempDir(), "cloudflared"+exeExt())
	_, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "cloudflared",
		URL:          deadMirror.URL + "/cloudflared",
		DestPath:     dest,
		ExpectBinary: true,
	})
	if err == nil {
		t.Fatalf("expected error when all sources fail")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HTTP 502") || !strings.Contains(msg, dest) || !strings.Contains(msg, "LOCALMCP_GITHUB_MIRROR") {
		t.Fatalf("error message missing diagnostic or manual hint: %s", msg)
	}
}

func TestDownloadAndExtractZipCompanionDLLs(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{
		"OpenSSH-Win64/ssh.exe":       fakePlatformBinary(4096),
		"OpenSSH-Win64/libcrypto.dll": bytes.Repeat([]byte("MZ"), 1024),
		"OpenSSH-Win64/README.txt":    []byte("ignore me"),
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := buf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "ssh.exe")
	if _, err := DownloadAndExtractZipWithFallback(context.Background(), DownloadOptions{
		Name:                 "ssh",
		URL:                  srv.URL + "/OpenSSH-Win64.zip",
		DestPath:             dest,
		MinBytes:             100,
		ExpectBinary:         true,
		ExtractCompanionDLLs: true,
	}, "ssh.exe"); err != nil {
		t.Fatalf("DownloadAndExtractZipWithFallback failed: %v", err)
	}

	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("expected ssh.exe to be extracted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "libcrypto.dll")); err != nil {
		t.Fatalf("expected companion libcrypto.dll to be extracted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.txt")); !os.IsNotExist(err) {
		t.Fatalf("did not expect README.txt to be extracted")
	}
}

func TestResolveTunnelBinaryPrefersNativeLibDirForFrpc(t *testing.T) {
	nativeDir := t.TempDir()
	artDir := t.TempDir()
	t.Setenv("LOCALMCP_NATIVE_LIB_DIR", nativeDir)

	nativeBin := filepath.Join(nativeDir, "libfrpc.so")
	if err := os.WriteFile(nativeBin, fakePlatformBinary(2048), 0o755); err != nil {
		t.Fatal(err)
	}
	artBin := filepath.Join(artDir, "bin", "frpc"+exeExt())
	if err := os.MkdirAll(filepath.Dir(artBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artBin, fakePlatformBinary(2048), 0o755); err != nil {
		t.Fatal(err)
	}

	got := ResolveTunnelBinary(artDir, "frpc")
	if got != nativeBin {
		t.Fatalf("expected native libfrpc.so %q, got %q", nativeBin, got)
	}
}

func TestDetectTunnelProvidersSSHAlwaysAvailable(t *testing.T) {
	providers := DetectTunnelProviders(t.TempDir())
	found := map[string]TunnelProviderInfo{}
	for _, p := range providers {
		found[p.ID] = p
	}
	for _, id := range []string{"tunnl_gg", "localhost_run"} {
		p, ok := found[id]
		if !ok {
			t.Fatalf("missing provider %s", id)
		}
		if !p.Available {
			t.Fatalf("expected %s to be available (auto-download or built-in SSH)", id)
		}
	}
}

func TestDownloadFileWithFallbackResumesAcrossMirrors(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	payload := fakePlatformBinary(128 * 1024)
	for i := 16; i < len(payload); i++ {
		payload[i] = byte(i % 251)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])
	cut := 80 * 1024

	// Mirror 1: sends first 80KB then drops connection mid-stream.
	flakyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:cut])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer flakyMirror.Close()

	// Mirror 2: verifies Range header and serves remaining bytes with 206 Partial Content.
	gotRange := ""
	resumeMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		if gotRange == fmt.Sprintf("bytes=%d-", cut) {
			rem := payload[cut:]
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", cut, len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rem)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(rem)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer resumeMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", flakyMirror.URL+","+resumeMirror.URL)
	dest := filepath.Join(t.TempDir(), "resumed"+exeExt())
	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "resumed",
		URL:          "https://github.com/example/repo/releases/latest/download/bin",
		DestPath:     dest,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
		DisableProbe: true,
	})
	if err != nil {
		t.Fatalf("DownloadFileWithFallback failed: %v", err)
	}
	if gotRange != fmt.Sprintf("bytes=%d-", cut) {
		t.Fatalf("expected Range bytes=%d-, got %q", cut, gotRange)
	}
	if res.Bytes != int64(len(payload)) || res.SHA256 != wantHex {
		t.Fatalf("unexpected resumed result: bytes=%d sha=%s (want %d / %s)", res.Bytes, res.SHA256, len(payload), wantHex)
	}
	gotBytes, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("resumed file content mismatch (err=%v)", err)
	}
}

func TestDownloadFileWithFallbackLowSpeedSwitchesMirror(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	payload := fakePlatformBinary(128 * 1024)

	// Slow mirror: trickles 1KB every 120ms (~8 KB/s) -> should trigger low-speed cutoff.
	slowMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		fl, _ := w.(http.Flusher)
		for off := 0; off < len(payload); off += 1024 {
			if r.Context().Err() != nil {
				return
			}
			end := off + 1024
			if end > len(payload) {
				end = len(payload)
			}
			_, _ = w.Write(payload[off:end])
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(120 * time.Millisecond)
		}
	}))
	defer slowMirror.Close()

	fastMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer fastMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", slowMirror.URL+","+fastMirror.URL)
	dest := filepath.Join(t.TempDir(), "fast"+exeExt())
	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:                "fast",
		URL:                 "https://github.com/example/repo/releases/latest/download/bin",
		DestPath:            dest,
		MinBytes:            64 * 1024,
		ExpectBinary:        true,
		DisableProbe:        true,
		MinSpeedBytesPerSec: 64 * 1024,
		MinSpeedWarmup:      250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected fast mirror fallback after low-speed cutoff, got error: %v", err)
	}
	if !strings.Contains(fastMirror.URL, res.Source) {
		t.Fatalf("expected fast mirror %s, got %s", fastMirror.URL, res.Source)
	}
}

func TestProbeFastestCandidatesPromotesFastMirror(t *testing.T) {
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer deadSrv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1200 * time.Millisecond)
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer slowSrv.Close()

	fastSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{'M'})
	}))
	defer fastSrv.Close()

	cands := []downloadCandidate{
		{Label: "dead", URL: deadSrv.URL + "/bin"},
		{Label: "slow", URL: slowSrv.URL + "/bin"},
		{Label: "fast", URL: fastSrv.URL + "/bin"},
	}
	reordered := probeFastestCandidates(context.Background(), cands, true)
	if reordered[0].Label != "fast" {
		t.Fatalf("expected fast mirror promoted to index 0, got %+v", reordered)
	}
}

func TestDownloadSourceCooldownDemotesFailedMirror(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", "https://bad.example.com,https://good.example.com")
	markDownloadSourceFailed(downloadCandidate{MirrorPrefix: "https://bad.example.com/"})

	cands := buildGitHubDownloadCandidates("https://github.com/example/repo/releases/latest/download/bin")
	if len(cands) < 2 {
		t.Fatalf("expected multiple candidates, got %d", len(cands))
	}
	if cands[0].Label != "good.example.com" {
		t.Fatalf("expected healthy mirror first, got %s", cands[0].Label)
	}
	if cands[len(cands)-1].Label != "bad.example.com" {
		t.Fatalf("expected failed mirror demoted to end, got %s", cands[len(cands)-1].Label)
	}
}

func TestDownloadFileWithFallbackPreservesPartialAcrossNonRangeMirror(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	payload := fakePlatformBinary(160 * 1024)
	for i := 16; i < len(payload); i++ {
		payload[i] = byte((i * 7) % 251)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])
	cut := 80 * 1024

	// Mirror 1: sends 80KB then drops connection; ignores Range on retry.
	flakyMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		w.WriteHeader(http.StatusOK)
		if r.Header.Get("Range") != "" {
			return
		}
		_, _ = w.Write(payload[:cut])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer flakyMirror.Close()

	// Mirror 2: does NOT support Range (returns 200 OK). Must be deferred without wiping partial progress!
	noRangeMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer noRangeMirror.Close()

	// Mirror 3: supports Range and serves remaining bytes.
	gotRange := ""
	rangeMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		if gotRange == fmt.Sprintf("bytes=%d-", cut) {
			rem := payload[cut:]
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", cut, len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rem)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(rem)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer rangeMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", flakyMirror.URL+","+noRangeMirror.URL+","+rangeMirror.URL)
	dest := filepath.Join(t.TempDir(), "preserved"+exeExt())
	var maxSeen int64
	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "preserved",
		URL:          "https://github.com/example/repo/releases/latest/download/bin",
		DestPath:     dest,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
		DisableProbe: true,
		OnProgress: func(p DownloadProgress) {
			if p.DownloadedBytes > maxSeen {
				maxSeen = p.DownloadedBytes
			}
			if maxSeen >= int64(cut) && p.DownloadedBytes == 0 {
				t.Errorf("progress regressed to 0 after reaching %d bytes: %+v", maxSeen, p)
			}
		},
	})
	if err != nil {
		t.Fatalf("DownloadFileWithFallback failed: %v", err)
	}
	if gotRange != fmt.Sprintf("bytes=%d-", cut) {
		t.Fatalf("expected Range bytes=%d- on mirror 3, got %q", cut, gotRange)
	}
	if res.Bytes != int64(len(payload)) || res.SHA256 != wantHex {
		t.Fatalf("unexpected result: bytes=%d sha=%s", res.Bytes, res.SHA256)
	}
}

func TestDownloadFileWithFallbackSameSourceRangeRetry(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	payload := fakePlatformBinary(160 * 1024)
	cut := 80 * 1024
	reqs := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs++
		if reqs == 1 {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:cut])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", cut) {
			http.Error(w, "missing range", http.StatusBadRequest)
			return
		}
		rem := payload[cut:]
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", cut, len(payload)-1, len(payload)))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rem)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(rem)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "samesrc"+exeExt())
	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "samesrc",
		URL:          srv.URL + "/bin",
		DestPath:     dest,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
	})
	if err != nil {
		t.Fatalf("same-source Range retry failed: %v", err)
	}
	if reqs != 2 || res.Bytes != int64(len(payload)) {
		t.Fatalf("expected 2 requests and %d bytes, got reqs=%d bytes=%d", len(payload), reqs, res.Bytes)
	}
}

func TestDownloadFileWithFallbackPersistentPartResumesAcrossCalls(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	payload := fakePlatformBinary(160 * 1024)
	cut := 80 * 1024
	dir := t.TempDir()
	dest := filepath.Join(dir, "persist"+exeExt())
	partPath := filepath.Join(dir, ".persist.part")

	// Run 1: server drops after 80KB on both initial attempt and same-source retry.
	dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:cut])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	}))
	defer dropSrv.Close()

	if _, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "persist",
		URL:          dropSrv.URL + "/bin",
		DestPath:     dest,
		PartPath:     partPath,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
	}); err == nil {
		t.Fatalf("expected run 1 to fail")
	}
	info, err := os.Stat(partPath)
	if err != nil || info.Size() != int64(cut) {
		t.Fatalf("expected persistent .part of %d bytes, got err=%v info=%v", cut, err, info)
	}

	// Run 2: new call with same PartPath must resume from 80KB.
	gotRange := ""
	resumeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		rem := payload[cut:]
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", cut, len(payload)-1, len(payload)))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rem)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(rem)
	}))
	defer resumeSrv.Close()

	res, err := DownloadFileWithFallback(context.Background(), DownloadOptions{
		Name:         "persist",
		URL:          resumeSrv.URL + "/bin",
		DestPath:     dest,
		PartPath:     partPath,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
	})
	if err != nil {
		t.Fatalf("run 2 resume failed: %v", err)
	}
	if gotRange != fmt.Sprintf("bytes=%d-", cut) {
		t.Fatalf("expected run 2 Range bytes=%d-, got %q", cut, gotRange)
	}
	if res.Bytes != int64(len(payload)) {
		t.Fatalf("expected %d bytes, got %d", len(payload), res.Bytes)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("resumed file mismatch: err=%v", err)
	}
}

func TestProbeFastestCandidatesPrefersRange206(t *testing.T) {
	noRangeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
	}))
	defer noRangeSrv.Close()

	rangeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{'M'})
	}))
	defer rangeSrv.Close()

	cands := []downloadCandidate{
		{Label: "no-range", URL: noRangeSrv.URL + "/bin"},
		{Label: "range-206", URL: rangeSrv.URL + "/bin"},
	}
	reordered := probeFastestCandidates(context.Background(), cands, true)
	if reordered[0].Label != "range-206" {
		t.Fatalf("expected Range-capable 206 mirror promoted to index 0, got %+v", reordered)
	}
}

func TestTunnelManagerStopCancelsInFlightDownload(t *testing.T) {
	resetRememberedDownloadSource()
	defer resetRememberedDownloadSource()

	started := make(chan struct{}, 1)
	hangingMirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer hangingMirror.Close()

	t.Setenv("LOCALMCP_GITHUB_MIRROR", hangingMirror.URL)
	workDir := t.TempDir()
	t.Setenv("APPDATA", workDir)
	t.Setenv("LOCALAPPDATA", workDir)
	t.Setenv("USERPROFILE", workDir)
	t.Setenv("HOME", workDir)
	t.Setenv("PATH", workDir)
	cfg := NewRuntimeConfigWithOverrides(workDir, map[string]string{
		"PORT":            "18787",
		"CONNECTION_MODE": "tunnel",
		"TUNNEL_MODE":     "frp_custom",
	})
	tm := NewTunnelManager(cfg)

	done := make(chan error, 1)
	go func() {
		_, err := tm.Start(context.Background(), TunnelOptions{
			Mode:      "frp_custom",
			FRPServer: "127.0.0.1",
			FRPPort:   7000,
			FRPDomain: "demo.example.com",
		})
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected frpc download request to start")
	}

	// Stopping while frpc is still downloading must cancel the download immediately
	// and keep status in "local" (not overwritten by a stale error).
	tm.Stop()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected Start() to abort promptly when Stop() is called during download")
	}

	snap := tm.Snapshot()
	if snap.Status != "local" {
		t.Fatalf("expected status local after Stop(), got %q (lastError=%q)", snap.Status, snap.LastError)
	}
}

