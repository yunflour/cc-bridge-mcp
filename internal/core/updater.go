package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/i18n"
)

const (
	DefaultUpdateRepo = "yunflour/cc-bridge-mcp"
)

// SelfUpdateStatus describes both release check info and live self-update download/apply progress.
type SelfUpdateStatus struct {
	OK              bool   `json:"ok"`
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	LatestUpstream  string `json:"latestUpstream,omitempty"`
	HasUpdate       bool   `json:"hasUpdate"`
	UpdateAvailable bool   `json:"updateAvailable"`
	CanSelfUpdate   bool   `json:"canSelfUpdate"`
	Repo            string `json:"repo"`
	AssetName       string `json:"assetName,omitempty"`
	AssetSize       int64  `json:"assetSize,omitempty"`
	DownloadURL     string `json:"downloadUrl,omitempty"`
	ChecksumURL     string `json:"checksumUrl,omitempty"`
	ReleaseURL      string `json:"releaseUrl,omitempty"`
	ReleaseNotes    string `json:"releaseNotes,omitempty"`
	PublishedAt     string `json:"publishedAt,omitempty"`
	CheckedAt       string `json:"checkedAt"`
	State            string `json:"state"` // idle, checking, downloading, verifying, applying, restarting, updated, error
	DownloadSource   string `json:"downloadSource,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	TotalAttempts    int    `json:"totalAttempts,omitempty"`
	DownloadedBytes  int64  `json:"downloadedBytes,omitempty"`
	TotalBytes       int64  `json:"totalBytes,omitempty"`
	SpeedBytesPerSec int64  `json:"speedBytesPerSec,omitempty"`
	ETASeconds       int    `json:"etaSeconds,omitempty"`
	Stage            string `json:"stage,omitempty"`
	Percent          int    `json:"percent,omitempty"`
	Error            string `json:"error,omitempty"`
}

type githubReleasePayload struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Assets      []struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

var (
	updaterMu      sync.RWMutex
	updaterState   = SelfUpdateStatus{OK: true, CurrentVersion: Version, LatestVersion: Version, State: "idle", Repo: DefaultUpdateRepo}
	updaterBusy    bool
	restartHookMu  sync.RWMutex
	restartHookFn  func()
	shutdownHookMu sync.RWMutex
	shutdownHookFn func()
)

// SetRestartHook registers the process-level graceful restart callback (wired by cmd/localmcp/main.go).
func SetRestartHook(fn func()) {
	restartHookMu.Lock()
	restartHookFn = fn
	restartHookMu.Unlock()
}

// TriggerRestart invokes the registered restart hook asynchronously if configured.
func TriggerRestart() bool {
	restartHookMu.RLock()
	fn := restartHookFn
	restartHookMu.RUnlock()
	if fn == nil {
		return false
	}
	go fn()
	return true
}

// SetShutdownHook registers the process-level graceful shutdown callback (wired by cmd/localmcp/main.go).
func SetShutdownHook(fn func()) {
	shutdownHookMu.Lock()
	shutdownHookFn = fn
	shutdownHookMu.Unlock()
}

// TriggerShutdown invokes the registered shutdown hook asynchronously if configured.
func TriggerShutdown() bool {
	shutdownHookMu.RLock()
	fn := shutdownHookFn
	shutdownHookMu.RUnlock()
	if fn == nil {
		return false
	}
	go fn()
	return true
}

// GetSelfUpdateStatus returns a snapshot of the current update/download status.
func GetSelfUpdateStatus() SelfUpdateStatus {
	updaterMu.RLock()
	defer updaterMu.RUnlock()
	st := updaterState
	if st.CurrentVersion == "" {
		st.CurrentVersion = Version
	}
	if st.State == "" {
		st.State = "idle"
	}
	return st
}

func setUpdaterState(fn func(*SelfUpdateStatus)) SelfUpdateStatus {
	updaterMu.Lock()
	fn(&updaterState)
	snap := updaterState
	updaterMu.Unlock()
	return snap
}

// UpdateRepo returns the target GitHub repository ("owner/repo") used for update checks and metadata.
func UpdateRepo() string {
	if v := strings.TrimSpace(os.Getenv("LOCALMCP_UPDATE_REPO")); v != "" {
		return v
	}
	return DefaultUpdateRepo
}

func updateRepo() string {
	return UpdateRepo()
}

func updateAPIBase() string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("LOCALMCP_UPDATE_API_BASE")), "/"); v != "" {
		return v
	}
	return "https://api.github.com"
}

// CompareVersions compares two semver strings (stripping leading "v" and prerelease/build suffix like "-go").
// Returns 1 if a > b, -1 if a < b, 0 if equal.
func CompareVersions(a, b string) int {
	parse := func(v string) [3]int {
		v = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V"))
		if idx := strings.IndexAny(v, "-+"); idx >= 0 {
			v = v[:idx]
		}
		parts := strings.Split(v, ".")
		var out [3]int
		for i := 0; i < 3 && i < len(parts); i++ {
			n, _ := strconv.Atoi(strings.TrimSpace(parts[i]))
			out[i] = n
		}
		return out
	}
	pa, pb := parse(a), parse(b)
	for i := 0; i < 3; i++ {
		if pa[i] > pb[i] {
			return 1
		}
		if pa[i] < pb[i] {
			return -1
		}
	}
	return 0
}

func isAndroidAppRuntime() bool {
	if strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE")) != "" ||
		strings.TrimSpace(os.Getenv("LOCALMCP_NATIVE_LIB_DIR")) != "" {
		return true
	}
	if runtime.GOOS == "android" {
		if exe, err := os.Executable(); err == nil && strings.HasPrefix(exe, "/data/app/") {
			return true
		}
	}
	return false
}

func expectedAssetNames() []string {
	if isAndroidAppRuntime() {
		candidates := []string{
			fmt.Sprintf("localmcp-android-%s.apk", runtime.GOARCH),
		}
		if runtime.GOARCH != "arm64" {
			candidates = append(candidates, "localmcp-android-arm64.apk")
		}
		return candidates
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	candidates := make([]string, 0, 7)
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		candidates = append(candidates, "claude-bridge-mcp.exe")
	}
	candidates = append(candidates,
		fmt.Sprintf("claude-bridge-mcp-%s-%s%s", runtime.GOOS, runtime.GOARCH, ext),
		fmt.Sprintf("claude-bridge-mcp_%s_%s%s", runtime.GOOS, runtime.GOARCH, ext),
		fmt.Sprintf("localmcp-%s-%s%s", runtime.GOOS, runtime.GOARCH, ext),
		fmt.Sprintf("localmcp_%s_%s%s", runtime.GOOS, runtime.GOARCH, ext),
		fmt.Sprintf("local-mcp-go-%s-%s%s", runtime.GOOS, runtime.GOARCH, ext),
	)
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		candidates = append(candidates, "localmcp.exe")
	}
	return candidates
}

func fetchGithubLatestRelease(ctx context.Context, apiBase, repo string) (*githubReleasePayload, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	url := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "cc-bridge-mcp/"+Version)
	resp, err := newDownloadHTTPClient(6*time.Second, 8*time.Second).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var rel githubReleasePayload
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, resp.StatusCode, err
	}
	return &rel, resp.StatusCode, nil
}

func extractReleaseTagFromLocation(loc string) string {
	const marker = "/releases/tag/"
	idx := strings.Index(loc, marker)
	if idx < 0 {
		return ""
	}
	tag := loc[idx+len(marker):]
	if cut := strings.IndexAny(tag, "?#/"); cut >= 0 {
		tag = tag[:cut]
	}
	return strings.TrimSpace(tag)
}

// fetchGithubLatestReleaseViaRedirect discovers the latest release tag via HTTP 302 redirect
// on github.com/<repo>/releases/latest (with mirror fallback), bypassing api.github.com blocks
// and unauthenticated rate limits.
func fetchGithubLatestReleaseViaRedirect(ctx context.Context, repo string) (*githubReleasePayload, error) {
	latestURL := fmt.Sprintf("https://github.com/%s/releases/latest", repo)
	candidates := buildGitHubDownloadCandidates(latestURL)
	var lastErr error
	for idx, cand := range candidates {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		dialTimeout, headerTimeout := candidateTimeouts(cand, idx, len(candidates))
		client := newDownloadHTTPClient(dialTimeout, headerTimeout)
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		}
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cand.URL, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "cc-bridge-mcp/"+Version)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		loc := resp.Header.Get("Location")
		_ = resp.Body.Close()
		cancel()

		tag := extractReleaseTagFromLocation(loc)
		if tag == "" {
			lastErr = fmt.Errorf("%s: HTTP %d (no release tag redirect)", cand.Label, resp.StatusCode)
			continue
		}
		rememberDownloadSource(cand)
		assetName := expectedAssetNames()[0]
		dlBase := fmt.Sprintf("https://github.com/%s/releases/download/%s", repo, tag)
		rel := &githubReleasePayload{
			TagName: tag,
			HTMLURL: fmt.Sprintf("https://github.com/%s/releases/tag/%s", repo, tag),
		}
		rel.Assets = append(rel.Assets,
			struct {
				Name               string `json:"name"`
				Size               int64  `json:"size"`
				BrowserDownloadURL string `json:"browser_download_url"`
			}{
				Name:               assetName,
				BrowserDownloadURL: dlBase + "/" + assetName,
			},
			struct {
				Name               string `json:"name"`
				Size               int64  `json:"size"`
				BrowserDownloadURL string `json:"browser_download_url"`
			}{
				Name:               "checksums.txt",
				BrowserDownloadURL: dlBase + "/checksums.txt",
			},
		)
		return rel, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("redirect lookup failed")
	}
	return nil, lastErr
}

// CheckSelfUpdate queries GitHub Releases strictly for the user's configured repository
// (default yunflour/cc-bridge-mcp), never falling back to upstream repositories.
// If the target repository has no published GitHub Releases yet (HTTP 404), it reports
// up-to-date (OK: true, HasUpdate: false) cleanly instead of failing.
func CheckSelfUpdate(ctx context.Context) SelfUpdateStatus {
	repo := updateRepo()
	apiBase := updateAPIBase()
	now := time.Now().UTC().Format(time.RFC3339)

	st := SelfUpdateStatus{
		OK:             true,
		CurrentVersion: Version,
		LatestVersion:  Version,
		Repo:           repo,
		ReleaseURL:     "https://github.com/" + repo + "/releases",
		CheckedAt:      now,
		State:          "idle",
	}

	rel, statusCode, err := fetchGithubLatestRelease(ctx, apiBase, repo)
	if err != nil && statusCode != http.StatusNotFound && apiBase == "https://api.github.com" {
		if redirRel, redirErr := fetchGithubLatestReleaseViaRedirect(ctx, repo); redirErr == nil {
			rel = redirRel
			err = nil
		}
	}
	if err != nil && statusCode == http.StatusNotFound {
		// Repository exists or has no published Releases yet; treat current build as latest without upstream fallback.
		setUpdaterState(func(cur *SelfUpdateStatus) {
			if !updaterBusy {
				*cur = st
			}
		})
		return st
	}
	if err != nil {
		st.OK = false
		st.State = "error"
		st.Error = i18n.T("updater.err.check_failed", RedactProxyURL(err.Error()))
		setUpdaterState(func(cur *SelfUpdateStatus) {
			if !updaterBusy {
				*cur = st
			}
		})
		return st
	}

	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	if latest != "" {
		st.LatestVersion = latest
		st.LatestUpstream = latest
		st.HasUpdate = CompareVersions(latest, Version) > 0
		st.UpdateAvailable = st.HasUpdate
	}
	if rel.HTMLURL != "" {
		st.ReleaseURL = rel.HTMLURL
	}
	st.PublishedAt = rel.PublishedAt
	if cut, truncated := TruncateUTF8Bytes(rel.Body, 1200); truncated {
		st.ReleaseNotes = strings.TrimSpace(cut) + "..."
	} else {
		st.ReleaseNotes = strings.TrimSpace(rel.Body)
	}

	wantAssets := expectedAssetNames()
	for _, a := range rel.Assets {
		lower := strings.ToLower(a.Name)
		if lower == "checksums.txt" || lower == "sha256sums.txt" {
			st.ChecksumURL = a.BrowserDownloadURL
		}
		if st.DownloadURL == "" {
			for _, want := range wantAssets {
				if strings.EqualFold(a.Name, want) {
					st.AssetName = a.Name
					st.AssetSize = a.Size
					st.DownloadURL = a.BrowserDownloadURL
					st.CanSelfUpdate = true
					break
				}
			}
		}
	}

	setUpdaterState(func(cur *SelfUpdateStatus) {
		if !updaterBusy {
			*cur = st
		}
	})
	return st
}

// CleanupOldBinary removes any leftover <exe>.old file from a previous Windows hot-update.
func CleanupOldBinary() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	oldPath := exe + ".old"
	if _, err := os.Stat(oldPath); err == nil {
		_ = os.Remove(oldPath)
	}
}

func validateBinaryMagic(data []byte) error {
	if len(data) < 4 {
		return fmt.Errorf("downloaded binary too small (%d bytes)", len(data))
	}
	switch runtime.GOOS {
	case "windows":
		if data[0] != 'M' || data[1] != 'Z' {
			return fmt.Errorf("invalid Windows PE executable header")
		}
	case "linux":
		if data[0] != 0x7f || data[1] != 'E' || data[2] != 'L' || data[3] != 'F' {
			return fmt.Errorf("invalid Linux ELF executable header")
		}
	case "darwin":
		isMachO := (data[0] == 0xcf && data[1] == 0xfa && data[2] == 0xed && data[3] == 0xfe) ||
			(data[0] == 0xfe && data[1] == 0xed && data[2] == 0xfa && data[3] == 0xcf) ||
			(data[0] == 0xca && data[1] == 0xfe && data[2] == 0xba && data[3] == 0xbe)
		if !isMachO {
			return fmt.Errorf("invalid macOS Mach-O executable header")
		}
	}
	return nil
}

func fetchExpectedSHA256(ctx context.Context, checksumURL, assetName string) (string, error) {
	if checksumURL == "" || assetName == "" {
		return "", nil
	}
	data, _, err := FetchBytesWithFallback(ctx, checksumURL, 512*1024)
	if err != nil {
		return "", err
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 {
			hash := strings.ToLower(strings.TrimSpace(fields[0]))
			name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
			if strings.EqualFold(filepath.Base(name), assetName) && len(hash) == 64 {
				return hash, nil
			}
		}
	}
	return "", nil
}

func validateAPKMagic(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var head [4]byte
	if _, err := f.Read(head[:]); err != nil {
		return fmt.Errorf("downloaded APK too small: %w", err)
	}
	if head[0] != 'P' || head[1] != 'K' || head[2] != 0x03 || head[3] != 0x04 {
		return fmt.Errorf("invalid Android APK archive header")
	}
	return nil
}

func requestAndroidBridgeInstallAPK(ctx context.Context, apkPath string) error {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE")), "/")
	if base == "" {
		return fmt.Errorf("Android bridge unavailable; APK downloaded to %s", apkPath)
	}
	payload, _ := json.Marshal(map[string]string{"path": apkPath})
	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/install-apk", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("android bridge install request failed: %w", err)
	}
	defer resp.Body.Close()
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	if resp.StatusCode != http.StatusOK || !res.OK {
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("当前 Android App 版本尚不支持应用内 APK 安装（%s），请前往 GitHub Releases 手动下载安装新版 APK", msg)
		}
		return fmt.Errorf("android APK install failed: %s", msg)
	}
	return nil
}

func updatePartPath(dir, downloadURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(downloadURL)))
	name := ".localmcp-update-" + hex.EncodeToString(sum[:6]) + ".part"
	partPath := filepath.Join(dir, name)
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			n := e.Name()
			if !e.IsDir() && strings.HasPrefix(n, ".localmcp-update-") && strings.HasSuffix(n, ".part") && n != name {
				_ = os.Remove(filepath.Join(dir, n))
			}
		}
	}
	return partPath
}

func downloadAndInstallAndroidAPK(ctx context.Context, downloadURL, checksumURL, assetName string) error {
	updateDir := filepath.Join(os.TempDir(), "updates")
	if err := os.MkdirAll(updateDir, 0o755); err != nil {
		return fmt.Errorf(i18n.T("updater.err.download_failed"), err)
	}
	apkPath := filepath.Join(updateDir, "localmcp-update.apk")
	tmpPath := randomTempPath(filepath.Join(updateDir, ".localmcp-update"))
	partPath := updatePartPath(updateDir, downloadURL)

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "downloading"
		st.DownloadSource = ""
		st.Attempt = 0
		st.TotalAttempts = 0
		st.DownloadedBytes = 0
		st.TotalBytes = 0
		st.SpeedBytesPerSec = 0
		st.ETASeconds = 0
		st.Stage = "probing"
		st.Percent = 0
		st.Error = ""
	})

	res, err := DownloadFileWithFallback(ctx, DownloadOptions{
		Name:         assetName,
		URL:          downloadURL,
		DestPath:     tmpPath,
		PartPath:     partPath,
		ManualDest:   apkPath,
		MinBytes:     1024,
		ExpectBinary: false,
		OnProgress: func(p DownloadProgress) {
			setUpdaterState(func(st *SelfUpdateStatus) {
				st.DownloadSource = p.Source
				st.Attempt = p.Attempt
				st.TotalAttempts = p.TotalAttempts
				st.DownloadedBytes = p.DownloadedBytes
				if p.TotalBytes > 0 {
					st.TotalBytes = p.TotalBytes
				}
				st.SpeedBytesPerSec = p.SpeedBytesPerSec
				st.ETASeconds = p.ETASeconds
				st.Stage = p.Stage
				if p.Percent > 0 || p.DownloadedBytes == 0 {
					st.Percent = p.Percent
				}
			})
		},
	})
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf(i18n.T("updater.err.download_failed"), err)
	}

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "verifying"
		st.DownloadSource = res.Source
		st.Percent = 100
	})
	if err := validateAPKMagic(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		_ = os.Remove(partPath)
		return fmt.Errorf(i18n.T("updater.err.download_failed"), err)
	}
	if checksumURL != "" && assetName != "" {
		expectedHash, err := fetchExpectedSHA256(ctx, checksumURL, assetName)
		if err == nil && expectedHash != "" {
			if !strings.EqualFold(res.SHA256, expectedHash) {
				_ = os.Remove(tmpPath)
				_ = os.Remove(partPath)
				return fmt.Errorf(i18n.T("updater.err.sha256_mismatch"), expectedHash[:12], res.SHA256[:12])
			}
		}
	}

	_ = os.Remove(apkPath)
	if err := os.Rename(tmpPath, apkPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf(i18n.T("updater.err.replace_failed"), err)
	}

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "applying"
	})
	return requestAndroidBridgeInstallAPK(ctx, apkPath)
}

// DownloadAndSwapBinary downloads a new binary from downloadURL (with system proxy & GitHub mirror fallback),
// verifies its executable header and optional SHA-256 checksum, and atomically replaces targetExe (with rollback on failure).
// On Android APK runtimes, it downloads the release APK into the writable app cache directory and triggers installation via AndroidBridgeServer.
func DownloadAndSwapBinary(ctx context.Context, downloadURL, checksumURL, assetName, targetExe string) error {
	if strings.TrimSpace(downloadURL) == "" {
		return fmt.Errorf("missing downloadUrl")
	}
	if targetExe == "" && (isAndroidAppRuntime() || strings.HasSuffix(strings.ToLower(assetName), ".apk") || strings.HasSuffix(strings.ToLower(downloadURL), ".apk")) {
		return downloadAndInstallAndroidAPK(ctx, downloadURL, checksumURL, assetName)
	}
	if targetExe == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		targetExe = exe
	}

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "downloading"
		st.DownloadSource = ""
		st.Attempt = 0
		st.TotalAttempts = 0
		st.DownloadedBytes = 0
		st.TotalBytes = 0
		st.SpeedBytesPerSec = 0
		st.ETASeconds = 0
		st.Stage = "probing"
		st.Percent = 0
		st.Error = ""
	})

	tmpPath := randomTempPath(filepath.Join(filepath.Dir(targetExe), ".localmcp-update"))
	partPath := updatePartPath(filepath.Dir(targetExe), downloadURL)
	res, err := DownloadFileWithFallback(ctx, DownloadOptions{
		Name:         assetName,
		URL:          downloadURL,
		DestPath:     tmpPath,
		PartPath:     partPath,
		ManualDest:   targetExe,
		MinBytes:     4,
		ExpectBinary: true,
		OnProgress: func(p DownloadProgress) {
			setUpdaterState(func(st *SelfUpdateStatus) {
				st.DownloadSource = p.Source
				st.Attempt = p.Attempt
				st.TotalAttempts = p.TotalAttempts
				st.DownloadedBytes = p.DownloadedBytes
				if p.TotalBytes > 0 {
					st.TotalBytes = p.TotalBytes
				}
				st.SpeedBytesPerSec = p.SpeedBytesPerSec
				st.ETASeconds = p.ETASeconds
				st.Stage = p.Stage
				if p.Percent > 0 || p.DownloadedBytes == 0 {
					st.Percent = p.Percent
				}
			})
		},
	})
	if err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf(i18n.T("updater.err.download_failed"), err)
	}

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "verifying"
		st.DownloadSource = res.Source
		st.Percent = 100
	})
	if checksumURL != "" && assetName != "" {
		expectedHash, err := fetchExpectedSHA256(ctx, checksumURL, assetName)
		if err == nil && expectedHash != "" {
			if !strings.EqualFold(res.SHA256, expectedHash) {
				_ = os.Remove(tmpPath)
				_ = os.Remove(partPath)
				return fmt.Errorf(i18n.T("updater.err.sha256_mismatch"), expectedHash[:12], res.SHA256[:12])
			}
		}
	}

	setUpdaterState(func(st *SelfUpdateStatus) {
		st.State = "applying"
	})

	if runtime.GOOS == "windows" {
		oldPath := targetExe + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(targetExe, oldPath); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf(i18n.T("updater.err.backup_failed"), err)
		}
		if err := os.Rename(tmpPath, targetExe); err != nil {
			_ = os.Rename(oldPath, targetExe)
			_ = os.Remove(tmpPath)
			return fmt.Errorf(i18n.T("updater.err.replace_failed"), err)
		}
	} else {
		_ = os.Chmod(tmpPath, 0o755)
		if err := os.Rename(tmpPath, targetExe); err != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf(i18n.T("updater.err.replace_failed"), err)
		}
	}
	return nil
}

// StartSelfUpdateAsync checks for an available binary asset (or uses explicit downloadURL),
// downloads and swaps the executable, and triggers a graceful process restart.
func StartSelfUpdateAsync(downloadURL, checksumURL, assetName string, restartAfter bool) (SelfUpdateStatus, error) {
	updaterMu.Lock()
	if updaterBusy {
		snap := updaterState
		updaterMu.Unlock()
		return snap, fmt.Errorf("%s", i18n.T("updater.err.in_progress"))
	}
	updaterBusy = true
	updaterState.State = "checking"
	updaterState.Error = ""
	updaterMu.Unlock()

	ctx := context.Background()
	if strings.TrimSpace(downloadURL) == "" {
		st := CheckSelfUpdate(ctx)
		if !st.OK {
			updaterMu.Lock()
			updaterBusy = false
			updaterState = st
			updaterMu.Unlock()
			return st, fmt.Errorf("%s", st.Error)
		}
		if !st.CanSelfUpdate || st.DownloadURL == "" {
			msg := i18n.T("updater.err.no_asset", Version, st.LatestVersion, runtime.GOOS, runtime.GOARCH)
			snap := setUpdaterState(func(cur *SelfUpdateStatus) {
				updaterBusy = false
				cur.State = "error"
				cur.Error = msg
			})
			return snap, fmt.Errorf("%s", msg)
		}
		downloadURL = st.DownloadURL
		checksumURL = st.ChecksumURL
		assetName = st.AssetName
	}

	go func() {
		err := DownloadAndSwapBinary(ctx, downloadURL, checksumURL, assetName, "")
		if err != nil {
			updaterMu.Lock()
			updaterBusy = false
			updaterState.State = "error"
			updaterState.Error = err.Error()
			updaterMu.Unlock()
			return
		}
		shouldRestart := restartAfter && !isAndroidAppRuntime()
		updaterMu.Lock()
		updaterBusy = false
		if shouldRestart {
			updaterState.State = "restarting"
		} else {
			updaterState.State = "updated"
		}
		updaterState.Error = ""
		updaterMu.Unlock()
		if shouldRestart {
			time.Sleep(500 * time.Millisecond)
			TriggerRestart()
		}
	}()

	return GetSelfUpdateStatus(), nil
}
