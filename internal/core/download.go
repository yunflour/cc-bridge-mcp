package core

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DownloadProgress describes real-time download progress for UI/CLI reporting.
type DownloadProgress struct {
	Name             string `json:"name,omitempty"`
	Source           string `json:"source,omitempty"`
	Attempt          int    `json:"attempt,omitempty"`
	TotalAttempts    int    `json:"totalAttempts,omitempty"`
	DownloadedBytes  int64  `json:"downloadedBytes,omitempty"`
	ResumedBytes     int64  `json:"resumedBytes,omitempty"`
	TotalBytes       int64  `json:"totalBytes,omitempty"`
	Percent          int    `json:"percent,omitempty"`
	SpeedBytesPerSec int64  `json:"speedBytesPerSec,omitempty"`
	ETASeconds       int    `json:"etaSeconds,omitempty"`
	Stage            string `json:"stage,omitempty"` // probing, connecting, downloading, extracting, retrying
	Message          string `json:"message,omitempty"`
}

// DownloadOptions configures resilient multi-source downloading.
type DownloadOptions struct {
	Name                 string
	URL                  string
	DestPath             string
	PartPath             string // optional persistent partial file path for cross-run Range resume
	ManualDest           string // optional final path shown in manual workaround hint when downloading to a temp archive
	MaxBytes             int64
	MinBytes             int64
	ExpectBinary         bool
	ExtractCompanionDLLs bool   // when extracting a zip, also extract sibling *.dll files into DestPath's directory
	ArchiveFormat        string // "", "zip", or "gzip"
	StallTimeout         time.Duration
	MinSpeedBytesPerSec  int64         // low-speed cutoff when fallback mirrors remain (0 = default 64 KB/s, <0 = disable)
	MinSpeedWarmup       time.Duration // grace period before enforcing MinSpeedBytesPerSec (0 = default 6s)
	DisableProbe         bool          // skip parallel fastest-mirror probe
	OnProgress           func(DownloadProgress)
}

// DownloadResult summarizes a completed download.
type DownloadResult struct {
	Source string
	Bytes  int64
	SHA256 string
}

type downloadCandidate struct {
	Label        string
	URL          string
	MirrorPrefix string
	Direct       bool
}

var (
	defaultGitHubMirrors = []string{
		"https://gh-proxy.org/",
		"https://gh-proxy.com/",
		"https://hk.gh-proxy.com/",
		"https://cdn.gh-proxy.com/",
		"https://ghproxy.net/",
		"https://ghfast.top/",
	}

	preferredMirrorMu sync.RWMutex
	preferredMirror   string // "" = none remembered, "direct" = direct worked, or mirror prefix URL
	failedMirrorUntil = map[string]time.Time{}
)

func candidateSourceKey(c downloadCandidate) string {
	if c.Direct {
		return "direct"
	}
	if c.MirrorPrefix != "" {
		return c.MirrorPrefix
	}
	return c.URL
}

func rememberDownloadSource(c downloadCandidate) {
	key := candidateSourceKey(c)
	preferredMirrorMu.Lock()
	if c.Direct {
		preferredMirror = "direct"
	} else if c.MirrorPrefix != "" {
		preferredMirror = c.MirrorPrefix
	}
	delete(failedMirrorUntil, key)
	preferredMirrorMu.Unlock()
}

func markDownloadSourceFailed(c downloadCandidate) {
	key := candidateSourceKey(c)
	preferredMirrorMu.Lock()
	failedMirrorUntil[key] = time.Now().Add(5 * time.Minute)
	if preferredMirror == key {
		preferredMirror = ""
	}
	preferredMirrorMu.Unlock()
}

func isDownloadSourceCoolingDown(c downloadCandidate) bool {
	key := candidateSourceKey(c)
	preferredMirrorMu.RLock()
	until, ok := failedMirrorUntil[key]
	preferredMirrorMu.RUnlock()
	return ok && time.Now().Before(until)
}

func getRememberedDownloadSource() string {
	preferredMirrorMu.RLock()
	v := preferredMirror
	preferredMirrorMu.RUnlock()
	return v
}

func resetRememberedDownloadSource() {
	preferredMirrorMu.Lock()
	preferredMirror = ""
	failedMirrorUntil = map[string]time.Time{}
	preferredMirrorMu.Unlock()
}

func isGitHubDownloadURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "github.com" || host == "raw.githubusercontent.com" || host == "objects.githubusercontent.com" || host == "release-assets.githubusercontent.com"
}

func normalizeMirrorPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	return s
}

func mirrorLabel(prefix string) string {
	u, err := url.Parse(prefix)
	if err == nil && u.Host != "" {
		return u.Host
	}
	return strings.TrimRight(prefix, "/")
}

func parseCustomGitHubMirrors() (mirrors []string, disabled bool) {
	raw := strings.TrimSpace(os.Getenv("LOCALMCP_GITHUB_MIRROR"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("LOCAL_MCP_GITHUB_MIRROR"))
	}
	if raw == "" {
		return nil, false
	}
	switch strings.ToLower(raw) {
	case "0", "false", "off", "no", "none", "direct":
		return nil, true
	}
	for _, part := range strings.Split(raw, ",") {
		if p := normalizeMirrorPrefix(part); p != "" {
			mirrors = append(mirrors, p)
		}
	}
	return mirrors, false
}

// buildGitHubDownloadCandidates builds an ordered list of download candidates for rawURL.
// Priority:
//  1. Explicit user-configured LOCALMCP_GITHUB_MIRROR(s)
//  2. Recently successful source (if remembered and valid)
//  3. Direct GitHub URL (via system proxy if configured)
//  4. Built-in public GitHub acceleration mirrors (unless disabled)
func buildGitHubDownloadCandidates(rawURL string) []downloadCandidate {
	rawURL = strings.TrimSpace(rawURL)
	direct := downloadCandidate{
		Label:  "direct",
		URL:    rawURL,
		Direct: true,
	}
	if !isGitHubDownloadURL(rawURL) {
		return []downloadCandidate{direct}
	}

	customMirrors, disabled := parseCustomGitHubMirrors()
	if disabled {
		return []downloadCandidate{direct}
	}

	seen := make(map[string]bool, 8)
	out := make([]downloadCandidate, 0, 8)
	add := func(c downloadCandidate) {
		if c.URL == "" || seen[c.URL] {
			return
		}
		seen[c.URL] = true
		out = append(out, c)
	}
	makeMirror := func(prefix string) downloadCandidate {
		return downloadCandidate{
			Label:        mirrorLabel(prefix),
			URL:          prefix + rawURL,
			MirrorPrefix: prefix,
		}
	}

	// 1. Explicit custom mirrors first.
	for _, m := range customMirrors {
		add(makeMirror(m))
	}

	// 2. Remembered working source (skip if system proxy is active and direct should lead).
	hasProxy := DetectSystemProxy().HasProxy()
	remembered := getRememberedDownloadSource()
	if remembered == "direct" || hasProxy {
		add(direct)
	} else if remembered != "" {
		add(makeMirror(remembered))
	}

	// 3. Direct URL.
	add(direct)

	// 4. Built-in mirrors.
	for _, m := range defaultGitHubMirrors {
		add(makeMirror(m))
	}

	// Demote recently failed sources to the end so healthy mirrors are tried first,
	// while still keeping them as last-resort fallbacks.
	if len(out) > 1 {
		healthy := make([]downloadCandidate, 0, len(out))
		cooling := make([]downloadCandidate, 0, len(out))
		for _, c := range out {
			if isDownloadSourceCoolingDown(c) {
				cooling = append(cooling, c)
			} else {
				healthy = append(healthy, c)
			}
		}
		if len(healthy) > 0 && len(cooling) > 0 {
			out = append(healthy, cooling...)
		}
	}
	return out
}

// newDownloadHTTPClient constructs an HTTP client that respects env + OS system proxy
// and uses bounded dial/TLS/header timeouts without prematurely killing long transfers.
func newDownloadHTTPClient(dialTimeout, headerTimeout time.Duration) *http.Client {
	if dialTimeout <= 0 {
		dialTimeout = 8 * time.Second
	}
	if headerTimeout <= 0 {
		headerTimeout = 12 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = dialer.DialContext
	tr.TLSHandshakeTimeout = dialTimeout
	tr.ResponseHeaderTimeout = headerTimeout
	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
			return u, nil
		}
		p := DetectSystemProxy()
		if !p.HasProxy() {
			return nil, nil
		}
		raw := p.HTTPSProxy
		if req.URL != nil && req.URL.Scheme == "http" && p.HTTPProxy != "" {
			raw = p.HTTPProxy
		}
		if raw == "" {
			raw = p.EffectiveURL()
		}
		return url.Parse(raw)
	}
	return &http.Client{Transport: tr}
}

func isHTMLResponse(contentType string, head []byte) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.HasPrefix(ct, "text/html") {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(string(head)))
	return strings.HasPrefix(trimmed, "<!doctype html") || strings.HasPrefix(trimmed, "<html")
}

func shortDownloadErr(err error) string {
	if err == nil {
		return ""
	}
	s := RedactProxyURL(strings.TrimSpace(err.Error()))
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return s
}

func formatDownloadFailure(name, rawURL, destPath string, attempts []string) error {
	var b strings.Builder
	if len(attempts) > 0 {
		b.WriteString(strings.Join(attempts, "; "))
	} else {
		b.WriteString("all download sources failed")
	}
	b.WriteString("\n")
	if destPath != "" {
		fmt.Fprintf(&b, "Manual workaround: download %s and place it at %s (or enable system proxy / set LOCALMCP_GITHUB_MIRROR).", rawURL, destPath)
	} else {
		fmt.Fprintf(&b, "Manual workaround: enable system proxy or set LOCALMCP_GITHUB_MIRROR (source: %s).", rawURL)
	}
	if name != "" {
		return fmt.Errorf("%s: %s", name, b.String())
	}
	return errors.New(b.String())
}

func candidateTimeouts(c downloadCandidate, idx, total int) (dialTimeout, headerTimeout time.Duration) {
	hasMore := idx+1 < total
	if c.Direct && hasMore && !DetectSystemProxy().HasProxy() {
		// Fail fast on unreachable direct GitHub so mirror fallback starts quickly.
		return 6 * time.Second, 10 * time.Second
	}
	return 10 * time.Second, 15 * time.Second
}

// streamCopyOpts controls optional low-speed cutoff and resume progress offsets.
type streamCopyOpts struct {
	baseBytes      int64
	minSpeed       int64         // bytes/sec threshold; 0 disables low-speed cutoff
	minSpeedWarmup time.Duration // grace window before enforcing minSpeed
	skipLateCutoff bool          // when true, don't abort for low speed once >= 50% downloaded
}

// copyStreamWithProgress reads from body into w, enforcing stallTimeout between reads
// and optional low-speed cutoff, while computing SHA-256 + first 512 bytes for validation.
func copyStreamWithProgress(
	attemptCancel context.CancelFunc,
	body io.Reader,
	w io.Writer,
	maxBytes int64,
	totalBytes int64,
	stallTimeout time.Duration,
	onChunk func(downloaded int64, speed int64, percent int, etaSec int),
	extra ...streamCopyOpts,
) (written int64, head []byte, sumHex string, err error) {
	if stallTimeout <= 0 {
		stallTimeout = 25 * time.Second
	}
	if maxBytes <= 0 {
		maxBytes = 128 * 1024 * 1024
	}
	var cfg streamCopyOpts
	if len(extra) > 0 {
		cfg = extra[0]
	}
	if cfg.minSpeed > 0 && cfg.minSpeedWarmup <= 0 {
		cfg.minSpeedWarmup = 12 * time.Second
	}

	limited := io.LimitReader(body, maxBytes)
	hasher := sha256.New()
	buf := make([]byte, 32*1024)
	head = make([]byte, 0, 512)

	startTime := time.Now()
	lastReport := time.Time{}
	windowStart := startTime
	var windowBytes int64

	stallTimer := time.AfterFunc(stallTimeout, attemptCancel)
	defer stallTimer.Stop()

	calcMetrics := func() (downloaded, speed int64, pct, eta int) {
		downloaded = cfg.baseBytes + written
		elapsed := time.Since(startTime).Seconds()
		if elapsed > 0.05 {
			speed = int64(float64(written) / elapsed)
		}
		if totalBytes > 0 {
			pct = int((downloaded * 100) / totalBytes)
			if pct > 100 {
				pct = 100
			}
			if speed > 0 && downloaded < totalBytes {
				eta = int((totalBytes - downloaded) / speed)
				if eta < 1 {
					eta = 1
				}
			}
		}
		return downloaded, speed, pct, eta
	}

	for {
		stallTimer.Reset(stallTimeout)
		n, rerr := limited.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if len(head) < 512 {
				need := 512 - len(head)
				if need > len(chunk) {
					need = len(chunk)
				}
				head = append(head, chunk[:need]...)
			}
			if _, werr := w.Write(chunk); werr != nil {
				return written, head, "", werr
			}
			_, _ = hasher.Write(chunk)
			written += int64(n)
			windowBytes += int64(n)

			if cfg.minSpeed > 0 && time.Since(windowStart) >= cfg.minSpeedWarmup {
				winSec := time.Since(windowStart).Seconds()
				winSpeed := int64(float64(windowBytes) / winSec)
				pastHalf := cfg.skipLateCutoff && totalBytes > 0 && (cfg.baseBytes+written)*2 >= totalBytes
				if winSpeed < cfg.minSpeed && !pastHalf {
					attemptCancel()
					return written, head, "", fmt.Errorf("transfer too slow (%d KB/s < %d KB/s)", winSpeed/1024, cfg.minSpeed/1024)
				}
				windowStart = time.Now()
				windowBytes = 0
			}

			if onChunk != nil && (lastReport.IsZero() || time.Since(lastReport) >= 150*time.Millisecond) {
				dl, spd, pct, eta := calcMetrics()
				onChunk(dl, spd, pct, eta)
				lastReport = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return written, head, "", rerr
		}
	}

	if onChunk != nil {
		dl, spd, pct, eta := calcMetrics()
		if totalBytes <= 0 {
			pct = 100
		}
		onChunk(dl, spd, pct, eta)
	}
	return written, head, hex.EncodeToString(hasher.Sum(nil)), nil
}

// probeFastestCandidates races up to 5 candidates in parallel using a 1-byte Range GET
// to quickly promote the fastest reachable mirror and demote dead/blocked sources.
func probeFastestCandidates(ctx context.Context, candidates []downloadCandidate, expectNonHTML bool) []downloadCandidate {
	if len(candidates) <= 1 {
		return candidates
	}
	probeCount := len(candidates)
	if probeCount > 5 {
		probeCount = 5
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()

	type probeResult struct {
		idx     int
		ok      bool
		rangeOK bool
	}
	resCh := make(chan probeResult, probeCount)
	client := newDownloadHTTPClient(3*time.Second, 3*time.Second)

	for i := 0; i < probeCount; i++ {
		go func(idx int, c downloadCandidate) {
			req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, c.URL, nil)
			if err != nil {
				resCh <- probeResult{idx: idx, ok: false}
				return
			}
			req.Header.Set("User-Agent", "local-mcp-go/"+Version)
			req.Header.Set("Range", "bytes=0-0")
			resp, err := client.Do(req)
			if err != nil {
				resCh <- probeResult{idx: idx, ok: false}
				return
			}
			ok := (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusOK) &&
				!(expectNonHTML && isHTMLResponse(resp.Header.Get("Content-Type"), nil))
			rangeOK := ok && resp.StatusCode == http.StatusPartialContent
			_ = resp.Body.Close()
			resCh <- probeResult{idx: idx, ok: ok, rangeOK: rangeOK}
		}(i, candidates[i])
	}

	winner := -1
	fallbackWinner := -1
	var fallbackTimer <-chan time.Time
	failed := make(map[int]bool, probeCount)
	for received := 0; received < probeCount; received++ {
		select {
		case r := <-resCh:
			if r.rangeOK {
				winner = r.idx
				cancel()
			} else if r.ok {
				if fallbackWinner < 0 {
					fallbackWinner = r.idx
					// Wait briefly to see if a Range-capable (206) mirror responds right behind it.
					fallbackTimer = time.After(400 * time.Millisecond)
				}
			} else {
				failed[r.idx] = true
			}
		case <-fallbackTimer:
			winner = fallbackWinner
			cancel()
		case <-probeCtx.Done():
			received = probeCount
		}
		if winner >= 0 {
			break
		}
	}
	if winner < 0 && fallbackWinner >= 0 {
		winner = fallbackWinner
	}

	if winner <= 0 && len(failed) == 0 {
		return candidates
	}
	reordered := make([]downloadCandidate, 0, len(candidates))
	if winner >= 0 {
		reordered = append(reordered, candidates[winner])
	}
	for i, c := range candidates {
		if i == winner || failed[i] {
			continue
		}
		reordered = append(reordered, c)
	}
	for i, c := range candidates {
		if i != winner && failed[i] {
			reordered = append(reordered, c)
		}
	}
	return reordered
}

func parseContentRangeTotal(header string, expectedStart int64) (int64, bool) {
	// Format: "bytes <start>-<end>/<total>"
	h := strings.TrimSpace(header)
	if !strings.HasPrefix(strings.ToLower(h), "bytes ") {
		return 0, false
	}
	rest := strings.TrimSpace(h[len("bytes "):])
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return 0, false
	}
	rangePart := rest[:slash]
	totalPart := rest[slash+1:]
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 {
		return 0, false
	}
	start, err := strconv.ParseInt(rangePart[:dash], 10, 64)
	if err != nil || start != expectedStart {
		return 0, false
	}
	if totalPart == "*" {
		return 0, true
	}
	total, err := strconv.ParseInt(totalPart, 10, 64)
	if err != nil || total <= expectedStart {
		return 0, false
	}
	return total, true
}

func hashAndHeadFile(path string) (head []byte, sumHex string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()

	hasher := sha256.New()
	buf := make([]byte, 32*1024)
	head = make([]byte, 0, 512)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if len(head) < 512 {
				need := 512 - len(head)
				if need > len(chunk) {
					need = len(chunk)
				}
				head = append(head, chunk[:need]...)
			}
			_, _ = hasher.Write(chunk)
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, "", 0, rerr
		}
	}
	return head, hex.EncodeToString(hasher.Sum(nil)), size, nil
}

func randomTempPath(destPath string) string {
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	return destPath + "." + hex.EncodeToString(rb[:]) + ".tmp"
}

func validateArchiveMagic(format string, head []byte) error {
	switch format {
	case "zip":
		if len(head) < 4 || head[0] != 'P' || head[1] != 'K' || (head[2] != 3 && head[2] != 5 && head[2] != 7) {
			return fmt.Errorf("invalid zip archive header")
		}
	case "gzip":
		if len(head) < 2 || head[0] != 0x1f || head[1] != 0x8b {
			return fmt.Errorf("invalid gzip archive header")
		}
	}
	return nil
}

// DownloadFileWithFallback downloads a file using system proxy and GitHub mirror fallback,
// racing candidate sources, enforcing low-speed cutoffs, resuming partial downloads across
// mirrors via HTTP Range, validating downloaded content, and atomically moving to opts.DestPath.
func DownloadFileWithFallback(ctx context.Context, opts DownloadOptions) (DownloadResult, error) {
	candidates := buildGitHubDownloadCandidates(opts.URL)
	minBytes := opts.MinBytes
	if minBytes <= 0 {
		if opts.ExpectBinary {
			minBytes = 4
		} else {
			minBytes = 1024
		}
	}
	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return DownloadResult{}, err
	}

	expectNonHTML := opts.ExpectBinary || opts.ArchiveFormat != ""
	if len(candidates) > 1 && !opts.DisableProbe && getRememberedDownloadSource() == "" && isGitHubDownloadURL(opts.URL) {
		if opts.OnProgress != nil {
			opts.OnProgress(DownloadProgress{
				Name:          opts.Name,
				TotalAttempts: len(candidates),
				Stage:         "probing",
			})
		}
		candidates = probeFastestCandidates(ctx, candidates, expectNonHTML)
	}

	defaultMinSpeed := opts.MinSpeedBytesPerSec == 0
	minSpeed := opts.MinSpeedBytesPerSec
	if minSpeed == 0 {
		minSpeed = 32 * 1024 // 32 KB/s low-speed fallback when other mirrors remain
	} else if minSpeed < 0 {
		minSpeed = 0
	}

	persistentPart := strings.TrimSpace(opts.PartPath) != ""
	partPath := strings.TrimSpace(opts.PartPath)
	if !persistentPart {
		partPath = randomTempPath(opts.DestPath) + ".part"
		defer os.Remove(partPath)
	} else if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		return DownloadResult{}, err
	}

	var partSize int64
	if persistentPart {
		if info, err := os.Stat(partPath); err == nil && info.Mode().IsRegular() && info.Size() >= 64*1024 {
			if f, oerr := os.Open(partPath); oerr == nil {
				headBuf := make([]byte, 512)
				hn, _ := f.Read(headBuf)
				_ = f.Close()
				head := headBuf[:hn]
				valid := !(expectNonHTML && isHTMLResponse("", head)) &&
					(opts.ArchiveFormat == "" || validateArchiveMagic(opts.ArchiveFormat, head) == nil) &&
					(!opts.ExpectBinary || validateBinaryMagic(head) == nil)
				if valid {
					partSize = info.Size()
				} else {
					_ = os.Remove(partPath)
				}
			}
		} else if err == nil {
			_ = os.Remove(partPath)
		}
	}

	var knownTotal int64
	var attemptErrs []string
	var nonRangeFallbacks []downloadCandidate
	nonRangeSeen := make(map[string]bool)

	finalizePart := func(cand downloadCandidate, resumed bool, contentType string, head []byte, sumHex string, finalBytes int64) (DownloadResult, bool, error) {
		if resumed {
			var hashErr error
			head, sumHex, finalBytes, hashErr = hashAndHeadFile(partPath)
			if hashErr != nil {
				_ = os.Remove(partPath)
				partSize = 0
				return DownloadResult{}, false, hashErr
			}
		}
		if finalBytes < minBytes {
			_ = os.Remove(partPath)
			partSize = 0
			markDownloadSourceFailed(cand)
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: file too small (%d bytes)", cand.Label, finalBytes))
			return DownloadResult{}, false, nil
		}
		if expectNonHTML && isHTMLResponse(contentType, head) {
			_ = os.Remove(partPath)
			partSize = 0
			markDownloadSourceFailed(cand)
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: received HTML error page", cand.Label))
			return DownloadResult{}, false, nil
		}
		if opts.ArchiveFormat != "" {
			if err := validateArchiveMagic(opts.ArchiveFormat, head); err != nil {
				_ = os.Remove(partPath)
				partSize = 0
				markDownloadSourceFailed(cand)
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, err.Error()))
				return DownloadResult{}, false, nil
			}
		}
		if opts.ExpectBinary {
			if err := validateBinaryMagic(head); err != nil {
				_ = os.Remove(partPath)
				partSize = 0
				markDownloadSourceFailed(cand)
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, err.Error()))
				return DownloadResult{}, false, nil
			}
		}
		if err := os.Rename(partPath, opts.DestPath); err != nil {
			_ = os.Remove(partPath)
			return DownloadResult{}, false, err
		}
		rememberDownloadSource(cand)
		return DownloadResult{Source: cand.Label, Bytes: finalBytes, SHA256: sumHex}, true, nil
	}

	runAttempt := func(cand downloadCandidate, idx, totalCands int, allowRestartFromZero bool) (DownloadResult, bool, error) {
		sameSourceRetried := false
		for {
			if ctx.Err() != nil {
				return DownloadResult{}, false, ctx.Err()
			}
			stage := "connecting"
			if idx > 0 || sameSourceRetried || allowRestartFromZero {
				stage = "retrying"
			}
			if opts.OnProgress != nil {
				pct := 0
				if knownTotal > 0 && partSize > 0 {
					pct = int((partSize * 100) / knownTotal)
					if pct > 99 {
						pct = 99
					}
				}
				opts.OnProgress(DownloadProgress{
					Name:            opts.Name,
					Source:          cand.Label,
					Attempt:         idx + 1,
					TotalAttempts:   totalCands,
					DownloadedBytes: partSize,
					ResumedBytes:    partSize,
					TotalBytes:      knownTotal,
					Percent:         pct,
					Stage:           stage,
				})
			}

			dialTimeout, headerTimeout := candidateTimeouts(cand, idx, totalCands)
			client := newDownloadHTTPClient(dialTimeout, headerTimeout)

			attemptCtx, attemptCancel := context.WithCancel(ctx)
			req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, cand.URL, nil)
			if err != nil {
				attemptCancel()
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(err)))
				return DownloadResult{}, false, nil
			}
			req.Header.Set("User-Agent", "local-mcp-go/"+Version)
			wantResume := partSize >= 64*1024 && !allowRestartFromZero
			if wantResume {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", partSize))
			}

			resp, err := client.Do(req)
			if err != nil {
				attemptCancel()
				if ctx.Err() == nil {
					markDownloadSourceFailed(cand)
				}
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(err)))
				return DownloadResult{}, false, nil
			}

			if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && wantResume {
				cr := strings.TrimSpace(resp.Header.Get("Content-Range"))
				ct := resp.Header.Get("Content-Type")
				_ = resp.Body.Close()
				attemptCancel()
				// If server reports "bytes */<total>" matching our local partSize, the file is already complete.
				if strings.HasPrefix(strings.ToLower(cr), "bytes */") {
					if totalStr := strings.TrimSpace(cr[len("bytes */"):]); totalStr != "" {
						if serverTotal, perr := strconv.ParseInt(totalStr, 10, 64); perr == nil && serverTotal == partSize && partSize >= minBytes {
							res, ok, ferr := finalizePart(cand, true, ct, nil, "", partSize)
							if ok || ferr != nil {
								return res, ok, ferr
							}
						}
					}
				}
				_ = os.Remove(partPath)
				partSize = 0
				if !sameSourceRetried {
					sameSourceRetried = true
					continue
				}
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: HTTP 416 (reset partial)", cand.Label))
				return DownloadResult{}, false, nil
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				_ = resp.Body.Close()
				attemptCancel()
				markDownloadSourceFailed(cand)
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: HTTP %d", cand.Label, resp.StatusCode))
				return DownloadResult{}, false, nil
			}
			if expectNonHTML && isHTMLResponse(resp.Header.Get("Content-Type"), nil) {
				_ = resp.Body.Close()
				attemptCancel()
				markDownloadSourceFailed(cand)
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: unexpected HTML response", cand.Label))
				return DownloadResult{}, false, nil
			}

			resumed := false
			total := resp.ContentLength
			if wantResume && resp.StatusCode == http.StatusPartialContent {
				if rangeTotal, ok := parseContentRangeTotal(resp.Header.Get("Content-Range"), partSize); ok {
					resumed = true
					if rangeTotal > 0 {
						total = rangeTotal
					} else if resp.ContentLength > 0 {
						total = partSize + resp.ContentLength
					}
				}
			}
			if wantResume && !resumed {
				// Mirror ignored Range and returned 200 OK. Do NOT truncate our partial progress;
				// defer this mirror as a restart-from-zero fallback and try remaining Range-capable mirrors first.
				_ = resp.Body.Close()
				attemptCancel()
				if !nonRangeSeen[cand.URL] {
					nonRangeSeen[cand.URL] = true
					nonRangeFallbacks = append(nonRangeFallbacks, cand)
				}
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: no Range support (preserved %d KB partial)", cand.Label, partSize/1024))
				return DownloadResult{}, false, nil
			}
			if total > 0 {
				knownTotal = total
			} else if knownTotal > 0 {
				total = knownTotal
			}

			var f *os.File
			var baseBytes int64
			if resumed {
				baseBytes = partSize
				f, err = os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0o755)
			} else {
				partSize = 0
				f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			}
			if err != nil {
				_ = resp.Body.Close()
				attemptCancel()
				return DownloadResult{}, false, err
			}

			attemptMinSpeed := int64(0)
			if idx+1 < totalCands && minSpeed > 0 {
				attemptMinSpeed = minSpeed
			}

			n, head, sumHex, copyErr := copyStreamWithProgress(
				attemptCancel,
				resp.Body,
				f,
				opts.MaxBytes,
				total,
				opts.StallTimeout,
				func(downloaded, speed int64, pct, eta int) {
					if opts.OnProgress != nil {
						opts.OnProgress(DownloadProgress{
							Name:             opts.Name,
							Source:           cand.Label,
							Attempt:          idx + 1,
							TotalAttempts:    totalCands,
							DownloadedBytes:  downloaded,
							ResumedBytes:     baseBytes,
							TotalBytes:       total,
							Percent:          pct,
							SpeedBytesPerSec: speed,
							ETASeconds:       eta,
							Stage:            "downloading",
						})
					}
				},
				streamCopyOpts{
					baseBytes:      baseBytes,
					minSpeed:       attemptMinSpeed,
					minSpeedWarmup: opts.MinSpeedWarmup,
					skipLateCutoff: defaultMinSpeed,
				},
			)
			closeErr := f.Close()
			ct := resp.Header.Get("Content-Type")
			_ = resp.Body.Close()
			attemptCancel()

			if copyErr != nil {
				// Retain valid partial progress so same-source retry or the next mirror can resume via Range.
				newPartSize := baseBytes + n
				keepPartial := newPartSize >= 64*1024 && closeErr == nil
				if keepPartial && !resumed {
					if expectNonHTML && isHTMLResponse(ct, head) {
						keepPartial = false
					}
					if keepPartial && opts.ArchiveFormat != "" && validateArchiveMagic(opts.ArchiveFormat, head) != nil {
						keepPartial = false
					}
					if keepPartial && opts.ExpectBinary && validateBinaryMagic(head) != nil {
						keepPartial = false
					}
				}
				if keepPartial {
					partSize = newPartSize
				} else {
					_ = os.Remove(partPath)
					partSize = 0
				}
				isSlowErr := strings.Contains(copyErr.Error(), "transfer too slow")
				if ctx.Err() == nil && keepPartial && !isSlowErr && !sameSourceRetried && n >= 64*1024 {
					// Transient mid-stream drop on an active source: retry once via Range before switching mirrors.
					sameSourceRetried = true
					continue
				}
				if ctx.Err() == nil {
					markDownloadSourceFailed(cand)
				}
				attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(copyErr)))
				return DownloadResult{}, false, nil
			}
			if closeErr != nil {
				_ = os.Remove(partPath)
				partSize = 0
				return DownloadResult{}, false, closeErr
			}

			return finalizePart(cand, resumed, ct, head, sumHex, baseBytes+n)
		}
	}

	// Pass 1: try all candidates, preserving partial progress across Range-capable mirrors.
	for idx, cand := range candidates {
		res, ok, err := runAttempt(cand, idx, len(candidates), false)
		if err != nil {
			return DownloadResult{}, err
		}
		if ok {
			return res, nil
		}
	}

	// Pass 2: if no Range-capable mirror completed, fall back to any 200-only mirrors from byte 0.
	for idx, cand := range nonRangeFallbacks {
		res, ok, err := runAttempt(cand, idx, len(nonRangeFallbacks), true)
		if err != nil {
			return DownloadResult{}, err
		}
		if ok {
			return res, nil
		}
	}

	hintDest := opts.DestPath
	if opts.ManualDest != "" {
		hintDest = opts.ManualDest
	}
	return DownloadResult{}, formatDownloadFailure(opts.Name, opts.URL, hintDest, attemptErrs)
}

// DownloadAndExtractZipWithFallback downloads a zip archive with fallback mirrors,
// extracts targetBase, verifies its executable header, and atomically moves it to opts.DestPath.
func DownloadAndExtractZipWithFallback(ctx context.Context, opts DownloadOptions, targetBase string) (DownloadResult, error) {
	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return DownloadResult{}, err
	}
	archivePath := randomTempPath(opts.DestPath) + ".zip"
	defer os.Remove(archivePath)

	archiveOpts := opts
	archiveOpts.DestPath = archivePath
	archiveOpts.ManualDest = opts.DestPath
	archiveOpts.ExpectBinary = false
	archiveOpts.ArchiveFormat = "zip"
	if archiveOpts.MinBytes <= 0 {
		archiveOpts.MinBytes = 4096
	}
	res, err := DownloadFileWithFallback(ctx, archiveOpts)
	if err != nil {
		return DownloadResult{}, err
	}

	if opts.OnProgress != nil {
		opts.OnProgress(DownloadProgress{
			Name:    opts.Name,
			Source:  res.Source,
			Percent: 100,
			Stage:   "extracting",
		})
	}

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("invalid zip archive from %s: %w", res.Source, err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if strings.EqualFold(filepath.Base(f.Name), targetBase) {
			rc, err := f.Open()
			if err != nil {
				return DownloadResult{}, err
			}
			tmpPath := randomTempPath(opts.DestPath)
			out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				_ = rc.Close()
				return DownloadResult{}, err
			}
			n, head, sumHex, copyErr := copyStreamWithProgress(func() {}, rc, out, 128*1024*1024, 0, time.Minute, nil)
			_ = out.Close()
			_ = rc.Close()
			if copyErr != nil {
				_ = os.Remove(tmpPath)
				return DownloadResult{}, copyErr
			}
			if opts.ExpectBinary {
				if err := validateBinaryMagic(head); err != nil {
					_ = os.Remove(tmpPath)
					return DownloadResult{}, err
				}
			}
			if err := os.Rename(tmpPath, opts.DestPath); err != nil {
				_ = os.Remove(tmpPath)
				return DownloadResult{}, err
			}
			if opts.ExtractCompanionDLLs {
				targetDir := filepath.Dir(f.Name)
				destDir := filepath.Dir(opts.DestPath)
				for _, sib := range zr.File {
					if sib.FileInfo().IsDir() || filepath.Dir(sib.Name) != targetDir {
						continue
					}
					sibBase := filepath.Base(sib.Name)
					if !strings.HasSuffix(strings.ToLower(sibBase), ".dll") {
						continue
					}
					src, err := sib.Open()
					if err != nil {
						continue
					}
					sibDest := filepath.Join(destDir, sibBase)
					sibTmp := randomTempPath(sibDest)
					dst, err := os.OpenFile(sibTmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
					if err != nil {
						_ = src.Close()
						continue
					}
					_, _, _, copyErr := copyStreamWithProgress(func() {}, src, dst, 64*1024*1024, 0, time.Minute, nil)
					_ = dst.Close()
					_ = src.Close()
					if copyErr != nil {
						_ = os.Remove(sibTmp)
						continue
					}
					if err := os.Rename(sibTmp, sibDest); err != nil {
						_ = os.Remove(sibTmp)
					}
				}
			}
			return DownloadResult{Source: res.Source, Bytes: n, SHA256: sumHex}, nil
		}
	}
	return DownloadResult{}, fmt.Errorf("archive missing %s", targetBase)
}

// DownloadAndExtractTarGzWithFallback downloads a .tar.gz/.tgz archive with fallback mirrors,
// extracts targetBase, verifies its executable header, and atomically moves it to opts.DestPath.
func DownloadAndExtractTarGzWithFallback(ctx context.Context, opts DownloadOptions, targetBase string) (DownloadResult, error) {
	if err := os.MkdirAll(filepath.Dir(opts.DestPath), 0o755); err != nil {
		return DownloadResult{}, err
	}
	archivePath := randomTempPath(opts.DestPath) + ".tgz"
	defer os.Remove(archivePath)

	archiveOpts := opts
	archiveOpts.DestPath = archivePath
	archiveOpts.ManualDest = opts.DestPath
	archiveOpts.ExpectBinary = false
	archiveOpts.ArchiveFormat = "gzip"
	if archiveOpts.MinBytes <= 0 {
		archiveOpts.MinBytes = 4096
	}
	res, err := DownloadFileWithFallback(ctx, archiveOpts)
	if err != nil {
		return DownloadResult{}, err
	}

	if opts.OnProgress != nil {
		opts.OnProgress(DownloadProgress{
			Name:    opts.Name,
			Source:  res.Source,
			Percent: 100,
			Stage:   "extracting",
		})
	}

	af, err := os.Open(archivePath)
	if err != nil {
		return DownloadResult{}, err
	}
	defer af.Close()

	gz, err := gzip.NewReader(af)
	if err != nil {
		return DownloadResult{}, fmt.Errorf("invalid gzip archive from %s: %w", res.Source, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return DownloadResult{}, err
		}
		if strings.EqualFold(filepath.Base(hdr.Name), targetBase) {
			tmpPath := randomTempPath(opts.DestPath)
			out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				return DownloadResult{}, err
			}
			n, head, sumHex, copyErr := copyStreamWithProgress(func() {}, tr, out, 128*1024*1024, 0, time.Minute, nil)
			_ = out.Close()
			if copyErr != nil {
				_ = os.Remove(tmpPath)
				return DownloadResult{}, copyErr
			}
			if opts.ExpectBinary {
				if err := validateBinaryMagic(head); err != nil {
					_ = os.Remove(tmpPath)
					return DownloadResult{}, err
				}
			}
			if err := os.Rename(tmpPath, opts.DestPath); err != nil {
				_ = os.Remove(tmpPath)
				return DownloadResult{}, err
			}
			return DownloadResult{Source: res.Source, Bytes: n, SHA256: sumHex}, nil
		}
	}
	return DownloadResult{}, fmt.Errorf("archive missing %s", targetBase)
}

// FetchBytesWithFallback fetches small text/metadata resources (such as checksums.txt)
// using system proxy and GitHub mirror fallback.
func FetchBytesWithFallback(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	if maxBytes <= 0 {
		maxBytes = 2 * 1024 * 1024
	}
	candidates := buildGitHubDownloadCandidates(rawURL)
	var attemptErrs []string
	for idx, cand := range candidates {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		dialTimeout, headerTimeout := candidateTimeouts(cand, idx, len(candidates))
		client := newDownloadHTTPClient(dialTimeout, headerTimeout)
		reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cand.URL, nil)
		if err != nil {
			cancel()
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(err)))
			continue
		}
		req.Header.Set("User-Agent", "local-mcp-go/"+Version)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(err)))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			cancel()
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: HTTP %d", cand.Label, resp.StatusCode))
			continue
		}
		var buf bytes.Buffer
		_, head, _, copyErr := copyStreamWithProgress(cancel, resp.Body, &buf, maxBytes, resp.ContentLength, 12*time.Second, nil)
		_ = resp.Body.Close()
		cancel()
		if copyErr != nil {
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: %s", cand.Label, shortDownloadErr(copyErr)))
			continue
		}
		if isHTMLResponse(resp.Header.Get("Content-Type"), head) {
			attemptErrs = append(attemptErrs, fmt.Sprintf("%s: unexpected HTML response", cand.Label))
			continue
		}
		rememberDownloadSource(cand)
		return buf.Bytes(), cand.Label, nil
	}
	return nil, "", formatDownloadFailure("", rawURL, "", attemptErrs)
}
