package core

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/p2p"
)

// TunnelOptions holds configuration for launching or switching a tunnel.
type TunnelOptions struct {
	Mode            string `json:"mode"`
	CFToken         string `json:"cfToken,omitempty"`
	CFHostname      string `json:"cfHostname,omitempty"`
	FRPServer       string `json:"frpServer,omitempty"`
	FRPPort         int    `json:"frpPort,omitempty"`
	FRPToken        string `json:"frpToken,omitempty"`
	FRPDomain       string `json:"frpDomain,omitempty"`
	TSAuthKey       string `json:"tsAuthKey,omitempty"`
	TSHostname      string `json:"tsHostname,omitempty"`
	P2PPort         int    `json:"p2pPort,omitempty"`
	P2PSignalURL    string `json:"p2pSignalUrl,omitempty"`
	P2PSTUNServers  string `json:"p2pStunServers,omitempty"`
	P2PUPnP         bool   `json:"p2pUpnp,omitempty"`
	P2PExternalHost string `json:"p2pExternalHost,omitempty"`
	P2PExternalPort int    `json:"p2pExternalPort,omitempty"`
}

// TunnelProviderInfo describes a supported tunnel provider and local binary availability.
type TunnelProviderInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Binary        string `json:"binary,omitempty"`
	Available     bool   `json:"available"`
	AutoDownload  bool   `json:"autoDownload"`
	InstalledPath string `json:"installedPath,omitempty"`
	NeedsInput    bool   `json:"needsInput"`
}

// TunnelSnapshot represents the live state of the tunnel manager for UI/CLI inspection.
type TunnelSnapshot struct {
	Status                   string               `json:"status"` // "local", "connecting", "connected", "error"
	Phase                    string               `json:"phase,omitempty"`
	DesiredRunning           bool                 `json:"desiredRunning"`
	Mode                     string               `json:"mode"`
	ResolvedProvider         string               `json:"resolvedProvider,omitempty"`
	PublicURL                string               `json:"publicUrl,omitempty"`
	PublicMcpURL             string               `json:"publicMcpUrl,omitempty"`
	LastError                string               `json:"lastError,omitempty"`
	FailureReason            string               `json:"failureReason,omitempty"`
	Warning                  string               `json:"warning,omitempty"`
	StartedAt                string               `json:"startedAt,omitempty"`
	LastHealthCheckAt        string               `json:"lastHealthCheckAt,omitempty"`
	LastHealthyAt            string               `json:"lastHealthyAt,omitempty"`
	ConsecutiveProbeFailures int                  `json:"consecutiveProbeFailures,omitempty"`
	RetryAttempt             int                  `json:"retryAttempt,omitempty"`
	NextRetryAt              string               `json:"nextRetryAt,omitempty"`
	Revision                 uint64               `json:"revision"`
	InstanceID               string               `json:"instanceId,omitempty"`
	CFHostname               string               `json:"cfHostname,omitempty"`
	FRPServer                string               `json:"frpServer,omitempty"`
	FRPPort                  int                  `json:"frpPort,omitempty"`
	FRPDomain                string               `json:"frpDomain,omitempty"`
	TSHostname               string               `json:"tsHostname,omitempty"`
	P2PPort                  int                  `json:"p2pPort,omitempty"`
	P2PSignalURL             string               `json:"p2pSignalUrl,omitempty"`
	P2PSTUNServers           string               `json:"p2pStunServers,omitempty"`
	P2PUPnP                  bool                 `json:"p2pUpnp"`
	P2PExternalHost          string               `json:"p2pExternalHost,omitempty"`
	P2PExternalPort          int                  `json:"p2pExternalPort,omitempty"`
	P2P                      *p2p.HostSnapshot    `json:"p2p,omitempty"`
	HasCFToken               bool                 `json:"hasCfToken"`
	HasFRPToken              bool                 `json:"hasFrpToken"`
	HasTSAuthKey             bool                 `json:"hasTsAuthKey"`
	Download                 *DownloadProgress    `json:"download,omitempty"`
	Providers                []TunnelProviderInfo `json:"providers"`
}

// TunnelManager manages the lifecycle of a live public tunnel process and syncs RuntimeConfig.
type TunnelManager struct {
	config *RuntimeConfig

	mu                       sync.Mutex
	gen                      uint64
	cmd                      *exec.Cmd
	builtinSSH               *builtinSSHTunnel
	p2pHost                  *p2p.Host
	cancel                   context.CancelFunc
	releaseChild             func()
	status                   string
	phase                    string
	desiredRunning           bool
	mode                     string
	resolvedProvider         string
	publicURL                string
	lastError                string
	failureReason            string
	warning                  string
	download                 *DownloadProgress
	startedAt                time.Time
	lastHealthCheckAt        time.Time
	lastHealthyAt            time.Time
	consecutiveProbeFailures int
	opts                     TunnelOptions
	parentCtx                context.Context
	autoRecoverable          bool
	retryAttempt             int
	retryTimer               *time.Timer
	nextRetryAt              time.Time
	recoveryInFlight         bool
	recoverySeq              uint64
	watchdogCancel           context.CancelFunc
	stableTimer              *time.Timer
	revision                 uint64
	instanceID               string
	certReadyCh              chan struct{}
	cfStorm                  *cfCancelStormTracker
	onStateChange            func(TunnelSnapshot)

	subMu       sync.Mutex
	nextSubID   uint64
	subscribers map[uint64]chan TunnelSnapshot

	// Tunable watchdog/recovery parameters & injectable hooks for testing.
	watchdogInterval      time.Duration
	watchdogProbeTimeout  time.Duration
	watchdogRetryInterval time.Duration
	watchdogFailThreshold int
	stableWindow          time.Duration
	wakeJumpThreshold     time.Duration
	probePublicFn         func(ctx context.Context, publicURL string) (*HealthProbeResult, error)
	probeLocalFn          func(ctx context.Context, port int) (*HealthProbeResult, error)
	probeNetworkFn        func(ctx context.Context) bool
	startRecoveryFn       func(parent context.Context, opts TunnelOptions) (TunnelSnapshot, error)
	nowWallFn             func() time.Time
}

var (
	tunnelANSIRe     = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
	tunnelHTTPSURLRe = regexp.MustCompile(`https://[a-zA-Z0-9.-]+(?:\.[a-zA-Z]{2,})+(?::\d+)?(?:/[^\s"'<>]*)?`)
)

func stripTunnelANSIAndControls(s string) string {
	clean := tunnelANSIRe.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ExtractTunnelPublicURL extracts a clean, canonical public HTTPS tunnel origin
// (e.g. https://abc.tunnl.gg, https://xyz.lhr.life, https://foo.trycloudflare.com,
// https://node.tail123.ts.net) from a raw tunnel stdout/stderr line.
// It strips ANSI escape sequences and control characters and rejects marketing,
// dashboard, or apex-domain links (such as https://tunnl.gg/dashboard?utm_source=ssh).
func ExtractTunnelPublicURL(line, provider string) string {
	clean := stripTunnelANSIAndControls(line)
	matches := tunnelHTTPSURLRe.FindAllString(clean, -1)
	if len(matches) == 0 {
		return ""
	}
	isReservedSub := func(sub string) bool {
		switch sub {
		case "", "www", "proxy", "api", "docs", "dashboard", "admin", "status", "login", "app":
			return true
		default:
			return false
		}
	}
	matchesProviderHost := func(host string) bool {
		checkSuffix := func(suffix string, rejectReserved bool) bool {
			if !strings.HasSuffix(host, suffix) || len(host) <= len(suffix) {
				return false
			}
			sub := strings.TrimSuffix(host, suffix)
			if sub == "" || strings.HasPrefix(sub, ".") || strings.HasSuffix(sub, ".") {
				return false
			}
			if rejectReserved && isReservedSub(sub) {
				return false
			}
			return true
		}
		switch provider {
		case "tunnl_gg":
			return checkSuffix(".tunnl.gg", true)
		case "localhost_run":
			return checkSuffix(".lhr.life", true) || checkSuffix(".localhost.run", true)
		case "tailscale_funnel":
			return checkSuffix(".ts.net", false)
		case "cloudflare_quick":
			return checkSuffix(".trycloudflare.com", true)
		default:
			return checkSuffix(".tunnl.gg", true) ||
				checkSuffix(".lhr.life", true) ||
				checkSuffix(".ts.net", false) ||
				checkSuffix(".trycloudflare.com", true)
		}
	}

	for _, raw := range matches {
		cand := strings.TrimRight(raw, ".,;:!?)]}\"'")
		u, err := url.Parse(cand)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			continue
		}
		if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
		if !matchesProviderHost(host) {
			continue
		}
		if port := u.Port(); port != "" && port != "443" {
			return "https://" + host + ":" + port
		}
		return "https://" + host
	}
	return ""
}

// NewTunnelManager constructs a TunnelManager bound to cfg.
func NewTunnelManager(cfg *RuntimeConfig) *TunnelManager {
	st := cfg.State()
	mode := st.TunnelMode
	if mode == "" || st.ConnectionMode == "local" {
		mode = "local"
	}
	status := "local"
	phase := "stopped"
	pubBase := ""
	if st.PublicMcpURL != "" {
		status = "connected"
		phase = "connected"
		pubBase = strings.TrimSuffix(st.PublicMcpURL, st.McpPath)
	}
	frpPort := st.FRPServerPort
	if frpPort <= 0 {
		frpPort = 7000
	}
	var instBytes [8]byte
	_, _ = rand.Read(instBytes[:])
	return &TunnelManager{
		config:                cfg,
		status:                status,
		phase:                 phase,
		mode:                  mode,
		revision:              1,
		instanceID:            hex.EncodeToString(instBytes[:]),
		cfStorm:               newCFCancelStormTracker(),
		publicURL:             pubBase,
		subscribers:           make(map[uint64]chan TunnelSnapshot),
		watchdogInterval:      15 * time.Second,
		watchdogProbeTimeout:  5 * time.Second,
		watchdogRetryInterval: 3 * time.Second,
		watchdogFailThreshold: 3,
		stableWindow:          60 * time.Second,
		wakeJumpThreshold:     15 * time.Second,
		opts: TunnelOptions{
			Mode:       mode,
			CFToken:    st.CFTunnelToken,
			CFHostname: st.CFTunnelHostname,
			FRPServer:  st.FRPServerAddr,
			FRPPort:    frpPort,
			FRPToken:   st.FRPAuthToken,
			FRPDomain:  st.FRPCustomDomain,
			TSAuthKey:       st.TSAuthKey,
			TSHostname:      st.TSHostname,
			P2PPort:         st.P2PPort,
			P2PSignalURL:    st.P2PSignalURL,
			P2PSTUNServers:  st.P2PSTUNServers,
			P2PUPnP:         st.P2PUPnP,
			P2PExternalHost: st.P2PExternalHost,
			P2PExternalPort: st.P2PExternalPort,
		},
	}
}

// SaveOptions merges tunnel options into TunnelManager and RuntimeConfig.
// Secret tokens (CFToken, FRPToken, TSAuthKey) are preserved when omitted/empty.
func (tm *TunnelManager) SaveOptions(opts TunnelOptions) {
	tm.mu.Lock()
	if opts.Mode != "" {
		tm.opts.Mode = opts.Mode
		tm.mode = opts.Mode
	}
	if v := NormalizeCloudflareToken(opts.CFToken); v != "" {
		tm.opts.CFToken = v
	}
	if v := NormalizeCloudflareHostname(opts.CFHostname); v != "" || opts.Mode == "cloudflare_auth" {
		tm.opts.CFHostname = v
	}
	if v := strings.TrimSpace(opts.FRPServer); v != "" || opts.Mode == "frp_custom" {
		tm.opts.FRPServer = v
	}
	if opts.FRPPort > 0 {
		tm.opts.FRPPort = opts.FRPPort
	}
	if v := strings.TrimSpace(opts.FRPToken); v != "" {
		tm.opts.FRPToken = v
	}
	if v := strings.TrimSpace(opts.FRPDomain); v != "" || opts.Mode == "frp_custom" {
		tm.opts.FRPDomain = v
	}
	if v := strings.TrimSpace(opts.TSAuthKey); v != "" {
		tm.opts.TSAuthKey = v
	}
	if v := strings.TrimSpace(opts.TSHostname); v != "" || opts.Mode == "tailscale_funnel" {
		tm.opts.TSHostname = v
	}
	if opts.Mode == "p2p_direct" || opts.Mode == "p2p" {
		tm.opts.P2PPort = opts.P2PPort
		tm.opts.P2PSignalURL = strings.TrimSpace(opts.P2PSignalURL)
		tm.opts.P2PSTUNServers = strings.TrimSpace(opts.P2PSTUNServers)
		tm.opts.P2PUPnP = opts.P2PUPnP
		tm.opts.P2PExternalHost = strings.TrimSpace(opts.P2PExternalHost)
		tm.opts.P2PExternalPort = opts.P2PExternalPort
	} else {
		if opts.P2PPort > 0 {
			tm.opts.P2PPort = opts.P2PPort
		}
		if v := strings.TrimSpace(opts.P2PSignalURL); v != "" {
			tm.opts.P2PSignalURL = v
		}
		if v := strings.TrimSpace(opts.P2PSTUNServers); v != "" {
			tm.opts.P2PSTUNServers = v
		}
		if opts.P2PUPnP {
			tm.opts.P2PUPnP = true
		}
		if v := strings.TrimSpace(opts.P2PExternalHost); v != "" {
			tm.opts.P2PExternalHost = v
		}
		if opts.P2PExternalPort > 0 {
			tm.opts.P2PExternalPort = opts.P2PExternalPort
		}
	}
	saved := tm.opts
	tm.mu.Unlock()

	tm.config.UpdateState(func(st *ConfigState) {
		if saved.Mode != "" {
			st.TunnelMode = saved.Mode
			if saved.Mode == "local" {
				st.ConnectionMode = "local"
			} else {
				st.ConnectionMode = "tunnel"
			}
		}
		st.CFTunnelToken = saved.CFToken
		st.CFTunnelHostname = saved.CFHostname
		st.FRPServerAddr = saved.FRPServer
		if saved.FRPPort > 0 {
			st.FRPServerPort = saved.FRPPort
		}
		st.FRPAuthToken = saved.FRPToken
		st.FRPCustomDomain = saved.FRPDomain
		st.TSAuthKey = saved.TSAuthKey
		st.TSHostname = saved.TSHostname
		st.P2PPort = saved.P2PPort
		st.P2PSignalURL = saved.P2PSignalURL
		st.P2PSTUNServers = saved.P2PSTUNServers
		st.P2PUPnP = saved.P2PUPnP
		st.P2PExternalHost = saved.P2PExternalHost
		st.P2PExternalPort = saved.P2PExternalPort
	})
}

func exeExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func managedBinDirs(artifactDir string) []string {
	dirs := make([]string, 0, 6)
	if artifactDir != "" {
		dirs = append(dirs, filepath.Join(artifactDir, "bin"))
	} else if appDir := ResolvePortableAppDir(""); appDir != "" {
		dirs = append(dirs, filepath.Join(appDir, ".mcp-artifacts", "bin"))
	}
	// Read-only lookup of existing upstream install dirs (never written to by cc-bridge-mcp)
	if appData := os.Getenv("APPDATA"); appData != "" {
		dirs = append(dirs,
			filepath.Join(appData, "local-mcp", ".mcp-artifacts", "bin"),
			filepath.Join(appData, "local-mcp", "bin"),
		)
	}
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		dirs = append(dirs, filepath.Join(localApp, "local-mcp", "bin"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local-mcp", "bin"),
			filepath.Join(home, ".local-mcp", ".mcp-artifacts", "bin"),
		)
	}
	return dirs
}

func isAndroidAppSandbox() bool {
	return IsAndroidRuntime() && strings.TrimSpace(os.Getenv("LOCALMCP_NATIVE_LIB_DIR")) != ""
}

// ResolveTunnelBinary locates a tunnel client binary across managed artifact/upstream dirs,
// standard OS install paths, and PATH.
func ResolveTunnelBinary(artifactDir, name string) string {
	fileName := name + exeExt()
	candidates := make([]string, 0, 14)
	if nativeDir := strings.TrimSpace(os.Getenv("LOCALMCP_NATIVE_LIB_DIR")); nativeDir != "" {
		candidates = append(candidates,
			filepath.Join(nativeDir, "lib"+name+".so"),
			filepath.Join(nativeDir, fileName),
		)
	}
	// On Android 10+ (API 29+), SELinux W^X blocks execve() from app data dirs
	// (/data/data/<pkg>/files/...). Skip managedBinDirs inside the APK sandbox
	// so stale downloaded binaries cannot shadow jniLibs or trigger EACCES.
	if !isAndroidAppSandbox() {
		for _, d := range managedBinDirs(artifactDir) {
			candidates = append(candidates, filepath.Join(d, fileName))
		}
	}
	switch name {
	case "ssh":
		if runtime.GOOS == "windows" {
			candidates = append(candidates, `C:\Windows\System32\OpenSSH\ssh.exe`)
		} else {
			candidates = append(candidates, "/usr/bin/ssh", "/usr/local/bin/ssh")
		}
	case "cloudflared":
		if runtime.GOOS == "windows" {
			candidates = append(candidates,
				`C:\Program Files (x86)\cloudflared\cloudflared.exe`,
				`C:\Program Files\cloudflared\cloudflared.exe`,
			)
		} else {
			candidates = append(candidates, "/opt/homebrew/bin/cloudflared", "/usr/local/bin/cloudflared", "/usr/bin/cloudflared")
		}
	case "frpc":
		if runtime.GOOS != "windows" {
			candidates = append(candidates, "/opt/homebrew/bin/frpc", "/usr/local/bin/frpc", "/usr/bin/frpc")
		}
	case "tailscale":
		if runtime.GOOS == "windows" {
			candidates = append(candidates, `C:\Program Files\Tailscale\tailscale.exe`)
		} else if runtime.GOOS == "darwin" {
			candidates = append(candidates, "/Applications/Tailscale.app/Contents/MacOS/Tailscale", "/opt/homebrew/bin/tailscale")
		} else {
			candidates = append(candidates, "/usr/bin/tailscale", "/usr/local/bin/tailscale")
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Size() >= 1024 {
			return c
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return ""
}

func targetBinPath(artifactDir, name string) string {
	base := artifactDir
	if base == "" {
		if appDir := ResolvePortableAppDir(""); appDir != "" {
			base = filepath.Join(appDir, ".mcp-artifacts")
		}
	}
	return filepath.Join(base, "bin", name+exeExt())
}

// EnsureCloudflared finds or automatically downloads cloudflared into artifactDir/bin.
func EnsureCloudflared(ctx context.Context, artifactDir string) (string, error) {
	return ensureCloudflared(ctx, artifactDir, nil)
}

func ensureCloudflared(ctx context.Context, artifactDir string, onProgress func(DownloadProgress)) (string, error) {
	if p := ResolveTunnelBinary(artifactDir, "cloudflared"); p != "" {
		return p, nil
	}
	if isAndroidAppSandbox() {
		return "", fmt.Errorf(i18n.T("tunnel.err.android_wx_not_bundled"), "cloudflared")
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return "", fmt.Errorf(i18n.T("tunnel.err.unsupported_arch"), arch)
	}
	dest := targetBinPath(artifactDir, "cloudflared")
	switch runtime.GOOS {
	case "windows":
		u := fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-%s.exe", arch)
		if _, err := DownloadFileWithFallback(ctx, DownloadOptions{
			Name:         "cloudflared",
			URL:          u,
			DestPath:     dest,
			MinBytes:     64 * 1024,
			ExpectBinary: true,
			OnProgress:   onProgress,
		}); err != nil {
			return "", fmt.Errorf(i18n.T("tunnel.err.download_cloudflared"), err)
		}
		return dest, nil
	case "linux", "android":
		u := fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-%s", arch)
		if _, err := DownloadFileWithFallback(ctx, DownloadOptions{
			Name:         "cloudflared",
			URL:          u,
			DestPath:     dest,
			MinBytes:     64 * 1024,
			ExpectBinary: true,
			OnProgress:   onProgress,
		}); err != nil {
			return "", fmt.Errorf(i18n.T("tunnel.err.download_cloudflared"), err)
		}
		return dest, nil
	case "darwin":
		u := fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-darwin-%s.tgz", arch)
		if _, err := DownloadAndExtractTarGzWithFallback(ctx, DownloadOptions{
			Name:         "cloudflared",
			URL:          u,
			DestPath:     dest,
			MinBytes:     64 * 1024,
			ExpectBinary: true,
			OnProgress:   onProgress,
		}, "cloudflared"); err != nil {
			return "", fmt.Errorf(i18n.T("tunnel.err.download_cloudflared"), err)
		}
		return dest, nil
	default:
		return "", fmt.Errorf(i18n.T("tunnel.err.unsupported_os_cloudflared"), runtime.GOOS)
	}
}

// EnsureFrpc finds or automatically downloads frpc into artifactDir/bin.
func EnsureFrpc(ctx context.Context, artifactDir string) (string, error) {
	return ensureFrpc(ctx, artifactDir, nil)
}

func ensureFrpc(ctx context.Context, artifactDir string, onProgress func(DownloadProgress)) (string, error) {
	if p := ResolveTunnelBinary(artifactDir, "frpc"); p != "" {
		return p, nil
	}
	if isAndroidAppSandbox() {
		return "", fmt.Errorf(i18n.T("tunnel.err.android_wx_not_bundled"), "frpc")
	}
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return "", fmt.Errorf(i18n.T("tunnel.err.unsupported_arch"), arch)
	}
	const frpVer = "0.61.1"
	dest := targetBinPath(artifactDir, "frpc")
	if runtime.GOOS == "windows" {
		u := fmt.Sprintf("https://github.com/fatedier/frp/releases/download/v%s/frp_%s_windows_%s.zip", frpVer, frpVer, arch)
		if _, err := DownloadAndExtractZipWithFallback(ctx, DownloadOptions{
			Name:         "frpc",
			URL:          u,
			DestPath:     dest,
			MinBytes:     64 * 1024,
			ExpectBinary: true,
			OnProgress:   onProgress,
		}, "frpc.exe"); err != nil {
			return "", fmt.Errorf(i18n.T("tunnel.err.download_frpc"), err)
		}
		return dest, nil
	}
	frpOS := runtime.GOOS
	if frpOS == "android" {
		frpOS = "linux"
	}
	u := fmt.Sprintf("https://github.com/fatedier/frp/releases/download/v%s/frp_%s_%s_%s.tar.gz", frpVer, frpVer, frpOS, arch)
	if _, err := DownloadAndExtractTarGzWithFallback(ctx, DownloadOptions{
		Name:         "frpc",
		URL:          u,
		DestPath:     dest,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
		OnProgress:   onProgress,
	}, "frpc"); err != nil {
		return "", fmt.Errorf(i18n.T("tunnel.err.download_frpc"), err)
	}
	return dest, nil
}

// EnsureTailscaleOrTsfunnel returns (binaryPath, isStandaloneTsfunnel, error).
// Prefers system tailscale if installed; otherwise finds or downloads upstream's standalone localmcp-tsfunnel.
func EnsureTailscaleOrTsfunnel(ctx context.Context, artifactDir string) (string, bool, error) {
	return ensureTailscaleOrTsfunnel(ctx, artifactDir, nil)
}

func ensureTailscaleOrTsfunnel(ctx context.Context, artifactDir string, onProgress func(DownloadProgress)) (string, bool, error) {
	if p := ResolveTunnelBinary(artifactDir, "tailscale"); p != "" {
		return p, false, nil
	}
	if p := ResolveTunnelBinary(artifactDir, "localmcp-tsfunnel"); p != "" {
		return p, true, nil
	}
	if isAndroidAppSandbox() {
		return "", true, fmt.Errorf(i18n.T("tunnel.err.android_wx_not_bundled"), "localmcp-tsfunnel")
	}
	a := "x64"
	if runtime.GOARCH == "arm64" {
		a = "arm64"
	}
	var asset string
	switch runtime.GOOS {
	case "windows":
		asset = fmt.Sprintf("localmcp-tsfunnel-win-%s.exe", a)
	case "darwin":
		asset = fmt.Sprintf("localmcp-tsfunnel-mac-%s", a)
	default:
		asset = fmt.Sprintf("localmcp-tsfunnel-linux-%s", a)
	}
	u := "https://github.com/ssesweb/local-mcp/releases/latest/download/" + asset
	dest := targetBinPath(artifactDir, "localmcp-tsfunnel")
	if _, err := DownloadFileWithFallback(ctx, DownloadOptions{
		Name:         "localmcp-tsfunnel",
		URL:          u,
		DestPath:     dest,
		MinBytes:     64 * 1024,
		ExpectBinary: true,
		OnProgress:   onProgress,
	}); err != nil {
		return "", true, fmt.Errorf(i18n.T("tunnel.err.tailscale_missing"), err)
	}
	return dest, true, nil
}

// EnsureSSH finds or automatically downloads a portable ssh client (Windows Win32-OpenSSH).
func EnsureSSH(ctx context.Context, artifactDir string) (string, error) {
	return ensureSSH(ctx, artifactDir, nil)
}

func ensureSSH(ctx context.Context, artifactDir string, onProgress func(DownloadProgress)) (string, error) {
	if p := ResolveTunnelBinary(artifactDir, "ssh"); p != "" {
		return p, nil
	}
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("%s", i18n.T("tunnel.err.ssh_not_found"))
	}
	var asset string
	switch runtime.GOARCH {
	case "amd64":
		asset = "OpenSSH-Win64.zip"
	case "arm64":
		asset = "OpenSSH-ARM64.zip"
	default:
		return "", fmt.Errorf(i18n.T("tunnel.err.unsupported_arch"), runtime.GOARCH)
	}
	u := "https://github.com/PowerShell/Win32-OpenSSH/releases/latest/download/" + asset
	dest := targetBinPath(artifactDir, "ssh")
	if _, err := DownloadAndExtractZipWithFallback(ctx, DownloadOptions{
		Name:                 "ssh",
		URL:                  u,
		DestPath:             dest,
		MinBytes:             64 * 1024,
		ExpectBinary:         true,
		ExtractCompanionDLLs: true,
		OnProgress:           onProgress,
	}, "ssh.exe"); err != nil {
		return "", fmt.Errorf(i18n.T("tunnel.err.download_ssh"), err)
	}
	return dest, nil
}

// CleanTunnelEnv returns os.Environ() with proxy variables and TUNNEL_TOKEN stripped
// and loopback NO_PROXY enforced.
func CleanTunnelEnv() []string { return cleanTunnelEnv() }

func cleanTunnelEnv() []string {
	drop := map[string]bool{
		"HTTP_PROXY":   true,
		"HTTPS_PROXY":  true,
		"ALL_PROXY":    true,
		"NO_PROXY":     true,
		"TUNNEL_TOKEN": true,
	}
	out := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if drop[strings.ToUpper(kv[:idx])] {
				continue
			}
		}
		out = append(out, kv)
	}
	out = append(out, "NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1")
	return out
}

// DetectTunnelProviders returns all 8 supported providers, checking managed dirs + PATH,
// and marking auto-downloadable providers (cloudflared, frpc, tsfunnel) as ready to use.
func DetectTunnelProviders(artifactDir ...string) []TunnelProviderInfo {
	art := ""
	if len(artifactDir) > 0 {
		art = artifactDir[0]
	}
	cfPath := ResolveTunnelBinary(art, "cloudflared")
	sshPath := ResolveTunnelBinary(art, "ssh")
	frpPath := ResolveTunnelBinary(art, "frpc")
	tsPath := ResolveTunnelBinary(art, "tailscale")
	if tsPath == "" {
		tsPath = ResolveTunnelBinary(art, "localmcp-tsfunnel")
	}

	sshAutoDownload := sshPath == "" && runtime.GOOS == "windows" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")
	sshBinary := "ssh"
	if sshPath == "" && !sshAutoDownload {
		sshBinary = "ssh (built-in)"
	}
	return []TunnelProviderInfo{
		{ID: "auto", Name: i18n.T("tunnel.provider.auto"), Binary: "cloudflared / ssh", Available: true, AutoDownload: cfPath == "" && sshPath == "", NeedsInput: false},
		{ID: "cloudflare_quick", Name: "Cloudflare Quick", Binary: "cloudflared", Available: true, AutoDownload: cfPath == "", InstalledPath: cfPath, NeedsInput: false},
		{ID: "cloudflare_auth", Name: "Cloudflare Tunnel", Binary: "cloudflared", Available: true, AutoDownload: cfPath == "", InstalledPath: cfPath, NeedsInput: true},
		{ID: "tunnl_gg", Name: "Tunnl.gg (SSH)", Binary: sshBinary, Available: true, AutoDownload: sshAutoDownload, InstalledPath: sshPath, NeedsInput: false},
		{ID: "localhost_run", Name: "localhost.run (SSH)", Binary: sshBinary, Available: true, AutoDownload: sshAutoDownload, InstalledPath: sshPath, NeedsInput: false},
		{ID: "frp_custom", Name: i18n.T("tunnel.provider.frp_custom"), Binary: "frpc", Available: true, AutoDownload: frpPath == "", InstalledPath: frpPath, NeedsInput: true},
		{ID: "tailscale_funnel", Name: "Tailscale Funnel", Binary: "tailscale / tsfunnel", Available: true, AutoDownload: tsPath == "", InstalledPath: tsPath, NeedsInput: false},
		{ID: "p2p_direct", Name: i18n.T("tunnel.provider.p2p_direct"), Binary: "built-in UDP", Available: true, AutoDownload: false, NeedsInput: false},
		{ID: "local", Name: i18n.T("tunnel.provider.local"), Binary: "", Available: true, NeedsInput: false},
	}
}

// SetOnStateChange registers a callback invoked whenever the tunnel connects, stops, or enters an error state.
func (m *TunnelManager) SetOnStateChange(fn func(TunnelSnapshot)) {
	m.mu.Lock()
	m.onStateChange = fn
	m.mu.Unlock()
}

func (m *TunnelManager) notifyStateChange() {
	snap := m.Snapshot()
	m.mu.Lock()
	fn := m.onStateChange
	m.mu.Unlock()
	if fn != nil {
		fn(snap)
	}
	m.broadcastSnapshot(snap)
}

// Snapshot returns the current live tunnel status and provider availability.
func (m *TunnelManager) Snapshot() TunnelSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.config.State()
	started := ""
	if !m.startedAt.IsZero() && m.status == "connected" {
		started = m.startedAt.UTC().Format(time.RFC3339)
	}
	lastCheck := ""
	if !m.lastHealthCheckAt.IsZero() {
		lastCheck = m.lastHealthCheckAt.UTC().Format(time.RFC3339)
	}
	lastHealthy := ""
	if !m.lastHealthyAt.IsZero() {
		lastHealthy = m.lastHealthyAt.UTC().Format(time.RFC3339)
	}
	nextRetry := ""
	if !m.nextRetryAt.IsZero() && m.phase == "retry_wait" {
		nextRetry = m.nextRetryAt.UTC().Format(time.RFC3339)
	}
	phase := m.phase
	if phase == "" {
		switch m.status {
		case "connected":
			phase = "connected"
		case "connecting":
			phase = "starting"
		case "error":
			phase = "error"
		default:
			phase = "stopped"
		}
	}
	var dlCopy *DownloadProgress
	if m.download != nil {
		c := *m.download
		dlCopy = &c
	}
	var p2pSnap *p2p.HostSnapshot
	if m.p2pHost != nil {
		s := m.p2pHost.Snapshot()
		p2pSnap = &s
	}
	return TunnelSnapshot{
		Status:                   m.status,
		Phase:                    phase,
		DesiredRunning:           m.desiredRunning,
		Mode:                     m.mode,
		ResolvedProvider:         m.resolvedProvider,
		PublicURL:                m.publicURL,
		PublicMcpURL:             st.PublicMcpURL,
		LastError:                m.lastError,
		FailureReason:            m.failureReason,
		Warning:                  m.warning,
		StartedAt:                started,
		LastHealthCheckAt:        lastCheck,
		LastHealthyAt:            lastHealthy,
		ConsecutiveProbeFailures: m.consecutiveProbeFailures,
		RetryAttempt:             m.retryAttempt,
		NextRetryAt:              nextRetry,
		Revision:                 m.revision,
		InstanceID:               m.instanceID,
		CFHostname:               m.opts.CFHostname,
		FRPServer:                m.opts.FRPServer,
		FRPPort:                  m.opts.FRPPort,
		FRPDomain:                m.opts.FRPDomain,
		TSHostname:               m.opts.TSHostname,
		P2PPort:                  m.opts.P2PPort,
		P2PSignalURL:             m.opts.P2PSignalURL,
		P2PSTUNServers:           m.opts.P2PSTUNServers,
		P2PUPnP:                  m.opts.P2PUPnP,
		P2PExternalHost:          m.opts.P2PExternalHost,
		P2PExternalPort:          m.opts.P2PExternalPort,
		P2P:                      p2pSnap,
		HasCFToken:               m.opts.CFToken != "",
		HasFRPToken:              m.opts.FRPToken != "",
		HasTSAuthKey:             m.opts.TSAuthKey != "",
		Download:                 dlCopy,
		Providers:                DetectTunnelProviders(st.ArtifactDir),
	}
}

func (m *TunnelManager) setDownloadProgress(p *DownloadProgress) {
	m.mu.Lock()
	if p == nil {
		m.download = nil
	} else {
		c := *p
		m.download = &c
	}
	m.mu.Unlock()
}

// Stop terminates any running tunnel process, cancels all recovery tasks, and switches back to local mode.
func (m *TunnelManager) Stop() {
	m.mu.Lock()
	prevStatus := m.status
	prevMode := m.mode
	prevProvider := m.resolvedProvider
	prevPhase := m.phase
	m.desiredRunning = false
	m.autoRecoverable = false
	m.recoveryInFlight = false
	m.retryAttempt = 0
	m.stopRetryTimerLocked()
	cleanup := m.detachProviderLocked()
	m.status = "local"
	m.phase = "stopped"
	m.mode = "local"
	m.resolvedProvider = ""
	m.publicURL = ""
	m.lastError = ""
	m.failureReason = ""
	m.warning = ""
	m.consecutiveProbeFailures = 0
	m.download = nil
	m.startedAt = time.Time{}
	m.revision++
	m.mu.Unlock()

	cleanup()

	m.config.UpdateState(func(cs *ConfigState) {
		cs.ConnectionMode = "local"
		cs.TunnelMode = "local"
		cs.QuickTunnel = false
		cs.PublicMcpURL = ""
	})
	if prevStatus != "local" || prevPhase != "stopped" || (prevMode != "" && prevMode != "local") {
		LogInfo("tunnel", "stopped (previous mode=%s provider=%s), switched to local mode", prevMode, prevProvider)
		m.notifyStateChange()
	}
}

func (m *TunnelManager) stopLocked() {
	m.gen++
	if m.retryTimer != nil {
		m.retryTimer.Stop()
		m.retryTimer = nil
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.cmd != nil {
		if m.cmd.Process != nil {
			_ = m.cmd.Process.Kill()
		}
		m.cmd = nil
	}
	if m.builtinSSH != nil {
		m.builtinSSH.Close()
		m.builtinSSH = nil
	}
	if m.p2pHost != nil {
		_ = m.p2pHost.Close()
		m.p2pHost = nil
	}
	if m.releaseChild != nil {
		m.releaseChild()
		m.releaseChild = nil
	}
}

// tunnelRetryDelay returns the next reconnect delay: 6 fast exponential rounds
// (5s..60s), followed by a 3-minute low-frequency fallback interval so long
// network outages or router reboots recover automatically.
func tunnelRetryDelay(attempt int) time.Duration {
	fast := []time.Duration{
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		60 * time.Second,
		60 * time.Second,
	}
	if attempt >= 0 && attempt < len(fast) {
		return fast[attempt]
	}
	// Low-frequency fallback: 3 minutes + small deterministic jitter (0..15s)
	jitter := time.Duration((attempt*7)%16) * time.Second
	return 3*time.Minute + jitter
}

// scheduleRecoveryLocked schedules an automatic reconnect attempt when the
// tunnel exits unexpectedly. Caller must hold m.mu.
func (m *TunnelManager) scheduleRecoveryLocked() {
	if !m.desiredRunning || m.status == "local" || m.mode == "" || m.mode == "local" {
		return
	}
	if m.parentCtx != nil && m.parentCtx.Err() != nil {
		return
	}
	if m.recoveryInFlight {
		return
	}
	m.autoRecoverable = true
	delay := tunnelRetryDelayWithJitter(m.retryAttempt)
	if delay == 0 {
		delay = tunnelRetryDelay(0)
	}
	m.retryAttempt++
	m.stopRetryTimerLocked()
	seq := m.recoverySeq
	m.phase = "retry_wait"
	m.nextRetryAt = time.Now().UTC().Add(delay)
	m.revision++
	LogWarn("tunnel", "scheduling auto-reconnect for mode=%s in %s (attempt %d)", m.mode, delay, m.retryAttempt)
	m.retryTimer = time.AfterFunc(delay, func() {
		m.fireScheduledRecovery(seq)
	})
}

// TriggerRecoveryIfNeeded immediately wakes a recoverable error/retry_wait state (e.g. on
// OS sleep/wake or screen unlock) without waiting for the backoff timer.
func (m *TunnelManager) TriggerRecoveryIfNeeded() bool {
	m.mu.Lock()
	canWake := m.desiredRunning &&
		(m.autoRecoverable || m.phase == "retry_wait" || m.phase == "error") &&
		m.status != "connected" &&
		m.cmd == nil && m.builtinSSH == nil &&
		m.mode != "" && m.mode != "local"
	m.mu.Unlock()
	if !canWake {
		return false
	}
	return m.requestRecovery(0, "recovery_trigger", true, false)
}

func autoTunnelProviders(artifactDir string) []string {
	if ResolveTunnelBinary(artifactDir, "cloudflared") != "" {
		return []string{"cloudflare_quick", "tunnl_gg", "localhost_run"}
	}
	if ResolveTunnelBinary(artifactDir, "ssh") != "" {
		return []string{"tunnl_gg", "localhost_run", "cloudflare_quick"}
	}
	return []string{"cloudflare_quick", "tunnl_gg", "localhost_run"}
}

// Start stops any existing tunnel and starts the requested provider (auto-downloading client binaries if needed).
func (m *TunnelManager) Start(parent context.Context, req TunnelOptions) (TunnelSnapshot, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" || mode == "local" {
		m.Stop()
		return m.Snapshot(), nil
	}
	if mode == "p2p" {
		mode = "p2p_direct"
	}
	m.mu.Lock()
	m.desiredRunning = true
	m.retryAttempt = 0
	m.recoveryInFlight = false
	m.stopRetryTimerLocked()
	m.mu.Unlock()
	return m.startInternal(parent, req, false)
}

func (m *TunnelManager) startInternal(parent context.Context, req TunnelOptions, isRecovery bool) (TunnelSnapshot, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" || mode == "local" {
		m.Stop()
		return m.Snapshot(), nil
	}
	if mode == "p2p" {
		mode = "p2p_direct"
	}

	if mode == "auto" {
		candidates := autoTunnelProviders(m.config.State().ArtifactDir)
		var lastSnap TunnelSnapshot
		var lastErr error
		allPermanent := true
		for _, candidate := range candidates {
			if parent.Err() != nil {
				return m.Snapshot(), parent.Err()
			}
			snap, err, superseded := m.startProvider(parent, req, mode, candidate, isRecovery)
			if err == nil && snap.Status == "connected" {
				return snap, nil
			}
			lastSnap, lastErr = snap, err
			if err != nil && !isPermanentFailureReason(classifyTunnelError(err.Error())) {
				allPermanent = false
			}
			if superseded || parent.Err() != nil {
				return lastSnap, lastErr
			}
			if errors.Is(err, context.Canceled) && parent.Err() != nil {
				return lastSnap, lastErr
			}
		}
		if !isRecovery && !allPermanent && parent.Err() == nil {
			m.requestRecovery(0, "all_providers_failed", false, false)
		}
		return m.Snapshot(), lastErr
	}

	snap, err, _ := m.startProvider(parent, req, mode, mode, isRecovery)
	return snap, err
}

func (m *TunnelManager) startProvider(parent context.Context, req TunnelOptions, mode string, resolved string, isRecovery bool) (TunnelSnapshot, error, bool) {
	m.mu.Lock()
	merged := m.opts
	merged.Mode = mode
	if v := NormalizeCloudflareToken(req.CFToken); v != "" {
		merged.CFToken = v
	} else {
		merged.CFToken = NormalizeCloudflareToken(merged.CFToken)
	}
	if v := NormalizeCloudflareHostname(req.CFHostname); v != "" {
		merged.CFHostname = v
	} else {
		merged.CFHostname = NormalizeCloudflareHostname(merged.CFHostname)
	}
	if strings.TrimSpace(req.FRPServer) != "" {
		merged.FRPServer = strings.TrimSpace(req.FRPServer)
	}
	if req.FRPPort > 0 {
		merged.FRPPort = req.FRPPort
	}
	if strings.TrimSpace(req.FRPToken) != "" {
		merged.FRPToken = strings.TrimSpace(req.FRPToken)
	}
	if strings.TrimSpace(req.FRPDomain) != "" {
		merged.FRPDomain = strings.TrimSpace(req.FRPDomain)
	}
	if strings.TrimSpace(req.TSAuthKey) != "" {
		merged.TSAuthKey = strings.TrimSpace(req.TSAuthKey)
	}
	if strings.TrimSpace(req.TSHostname) != "" {
		merged.TSHostname = strings.TrimSpace(req.TSHostname)
	}
	if req.P2PPort > 0 {
		merged.P2PPort = req.P2PPort
	}
	if strings.TrimSpace(req.P2PSignalURL) != "" {
		merged.P2PSignalURL = strings.TrimSpace(req.P2PSignalURL)
	}
	if strings.TrimSpace(req.P2PSTUNServers) != "" {
		merged.P2PSTUNServers = strings.TrimSpace(req.P2PSTUNServers)
	}
	if req.P2PUPnP {
		merged.P2PUPnP = true
	}
	if strings.TrimSpace(req.P2PExternalHost) != "" {
		merged.P2PExternalHost = strings.TrimSpace(req.P2PExternalHost)
	}
	if req.P2PExternalPort > 0 {
		merged.P2PExternalPort = req.P2PExternalPort
	}
	m.opts = merged
	m.parentCtx = parent
	m.desiredRunning = true
	m.certReadyCh = make(chan struct{})
	cleanupPrev := m.detachProviderLocked()
	myGen := m.gen
	ctx, cancel := context.WithCancel(parent)
	m.cancel = cancel
	m.status = "connecting"
	if isRecovery {
		m.phase = "reconnecting"
	} else {
		m.phase = "starting"
	}
	m.mode = mode
	m.resolvedProvider = resolved
	m.lastError = ""
	m.warning = ""
	m.publicURL = ""
	m.consecutiveProbeFailures = 0
	m.download = nil
	m.revision++
	m.mu.Unlock()

	cleanupPrev()
	m.notifyStateChange()

	isStale := func() bool {
		m.mu.Lock()
		stale := m.gen != myGen
		m.mu.Unlock()
		return stale
	}

	st := m.config.State()
	LogInfo("tunnel", "starting mode=%s provider=%s", mode, resolved)

	onDownloadProgress := func(p DownloadProgress) {
		if !isStale() {
			m.setDownloadProgress(&p)
		}
	}
	clearDownloadProgress := func() {
		if !isStale() {
			m.setDownloadProgress(nil)
		}
	}
	failStart := func(err error) (TunnelSnapshot, error, bool) {
		cancel()
		stale := isStale()
		if !stale {
			reason := classifyTunnelError(err.Error())
			m.setErrorWithReason(mode, resolved, err, reason)
			if mode != "auto" && !isRecovery && !isPermanentFailureReason(reason) {
				m.requestRecovery(myGen, reason, false, false)
			}
		}
		return m.Snapshot(), err, stale
	}

	var cmd *exec.Cmd
	var builtinSSHSpec *struct {
		host string
		port int
		user string
	}
	var fixedURL string
	var readyURL string

	knownHostsOpt := "UserKnownHostsFile=/dev/null"
	if runtime.GOOS == "windows" {
		knownHostsOpt = "UserKnownHostsFile=NUL"
	}

	switch resolved {
	case "cloudflare_quick":
		bin, err := ensureCloudflared(ctx, st.ArtifactDir, onDownloadProgress)
		clearDownloadProgress()
		if err != nil {
			return failStart(err)
		}
		env, usingProxy := buildTunnelEnv(true)
		if IsAndroidRuntime() {
			qt, err := provisionCloudflareQuickTunnel(ctx)
			if err != nil {
				return failStart(err)
			}
			cfgPath, err := writeCloudflareQuickFiles(st.ArtifactDir, qt, st.Port)
			if err != nil {
				return failStart(err)
			}
			edges, err := resolveCloudflareEdgeAddrs(ctx)
			if err != nil {
				return failStart(err)
			}
			args := []string{"tunnel", "--config", cfgPath, "--protocol", "http2", "--edge-ip-version", "4", "--no-autoupdate"}
			for _, edge := range edges {
				args = append(args, "--edge", edge)
			}
			args = append(args, "run", qt.ID)
			cmd = exec.CommandContext(ctx, bin, args...)
			cmd.Dir = st.ArtifactDir
			cmd.Env = env
			readyURL = "https://" + qt.Hostname
		} else {
			args := []string{"tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", st.Port), "--no-autoupdate"}
			if usingProxy {
				args = append(args, "--protocol", "http2")
			}
			cmd = exec.CommandContext(ctx, bin, args...)
			cmd.Env = env
		}

	case "cloudflare_auth":
		if merged.CFToken == "" || merged.CFHostname == "" {
			return failStart(fmt.Errorf("%s", i18n.T("tunnel.err.cf_missing_params")))
		}
		bin, err := ensureCloudflared(ctx, st.ArtifactDir, onDownloadProgress)
		clearDownloadProgress()
		if err != nil {
			return failStart(err)
		}
		// Keep cloudflared free of HTTP(S)_PROXY env vars so local origin forwarding
		// (http://127.0.0.1:<port>) is never routed through a system proxy, and pass
		// the token via TUNNEL_TOKEN env instead of argv.
		env := append(cleanTunnelEnv(), "TUNNEL_TOKEN="+merged.CFToken)
		args := []string{"tunnel", "--no-autoupdate"}
		if IsAndroidRuntime() {
			edges, err := resolveCloudflareEdgeAddrs(ctx)
			if err != nil {
				return failStart(err)
			}
			args = append(args, "--protocol", "http2", "--edge-ip-version", "4")
			for _, edge := range edges {
				args = append(args, "--edge", edge)
			}
		} else if proto := cloudflareTunnelProtocol(); proto != "" && proto != "auto" {
			args = append(args, "--protocol", proto)
		}
		args = append(args, "run")
		cmd = exec.CommandContext(ctx, bin, args...)
		if IsAndroidRuntime() {
			cmd.Dir = st.ArtifactDir
		}
		cmd.Env = env
		readyURL = "https://" + merged.CFHostname

	case "frp_custom":
		if merged.FRPServer == "" || merged.FRPDomain == "" {
			return failStart(fmt.Errorf("%s", i18n.T("tunnel.err.frp_missing_params")))
		}
		bin, err := ensureFrpc(ctx, st.ArtifactDir, onDownloadProgress)
		clearDownloadProgress()
		if err != nil {
			return failStart(err)
		}
		toml, domain := BuildFRPCConfig(merged.FRPServer, merged.FRPPort, merged.FRPToken, merged.FRPDomain, st.Port)
		tomlPath := filepath.Join(st.ArtifactDir, "frpc.toml")
		_ = os.MkdirAll(filepath.Dir(tomlPath), 0o700)
		if err := os.WriteFile(tomlPath, []byte(toml), 0o600); err != nil {
			return failStart(err)
		}
		cmd = exec.CommandContext(ctx, bin, "-c", tomlPath)
		cmd.Env = cleanTunnelEnv()
		fixedURL = "https://" + domain

	case "tunnl_gg":
		bin := ResolveTunnelBinary(st.ArtifactDir, "ssh")
		if bin == "" && runtime.GOOS == "windows" {
			bin, _ = ensureSSH(ctx, st.ArtifactDir, onDownloadProgress)
			m.setDownloadProgress(nil)
		}
		if bin != "" {
			cmd = exec.CommandContext(ctx, bin, "-o", "StrictHostKeyChecking=no", "-o", knownHostsOpt, "-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=30", "-R", fmt.Sprintf("80:127.0.0.1:%d", st.Port), "proxy.tunnl.gg")
			cmd.Env = cleanTunnelEnv()
		} else {
			builtinSSHSpec = &struct {
				host string
				port int
				user string
			}{host: "proxy.tunnl.gg", port: 22, user: "localmcp"}
		}

	case "localhost_run":
		bin := ResolveTunnelBinary(st.ArtifactDir, "ssh")
		if bin == "" && runtime.GOOS == "windows" {
			bin, _ = ensureSSH(ctx, st.ArtifactDir, onDownloadProgress)
			m.setDownloadProgress(nil)
		}
		if bin != "" {
			cmd = exec.CommandContext(ctx, bin, "-p", "2222", "-o", "StrictHostKeyChecking=no", "-o", knownHostsOpt, "-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=30", "-R", fmt.Sprintf("80:127.0.0.1:%d", st.Port), "nokey@localhost.run")
			cmd.Env = cleanTunnelEnv()
		} else {
			builtinSSHSpec = &struct {
				host string
				port int
				user string
			}{host: "localhost.run", port: 2222, user: "nokey"}
		}

	case "tailscale_funnel":
		bin, isStandalone, err := ensureTailscaleOrTsfunnel(ctx, st.ArtifactDir, onDownloadProgress)
		clearDownloadProgress()
		if err != nil {
			return failStart(err)
		}
		if isStandalone {
			host := merged.TSHostname
			if host == "" {
				host = "localmcp-" + strings.ReplaceAll(strings.ToLower(st.DeviceID), "_", "-")
			}
			stateDir := filepath.Join(st.ArtifactDir, "tsfunnel-state")
			_ = os.MkdirAll(stateDir, 0o700)
			cmd = exec.CommandContext(ctx, bin, "--hostname", host, "--state-dir", stateDir, "--target", fmt.Sprintf("http://127.0.0.1:%d", st.Port), "--retry-interval", "3s")
			env, _ := buildTunnelEnv(true)
			if merged.TSAuthKey != "" {
				env = append(env, "TS_AUTHKEY="+merged.TSAuthKey)
			}
			cmd.Env = env
		} else {
			cmd = exec.CommandContext(ctx, bin, "funnel", fmt.Sprintf("%d", st.Port))
			env, _ := buildTunnelEnv(true)
			cmd.Env = env
		}

	case "p2p_direct":
		var stunList []string
		if merged.P2PSTUNServers != "" {
			for _, s := range strings.Split(merged.P2PSTUNServers, ",") {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					stunList = append(stunList, trimmed)
				}
			}
		}
		host, err := p2p.StartHost(ctx, p2p.HostConfig{
			DeviceID:      st.DeviceID,
			SecretKey:     st.SecretKey,
			LocalHTTPPort: st.Port,
			ListenPort:    merged.P2PPort,
			SignalURL:     merged.P2PSignalURL,
			STUNServers:   stunList,
			EnableUPnP:    merged.P2PUPnP,
			ExternalHost:  merged.P2PExternalHost,
			ExternalPort:  merged.P2PExternalPort,
		})
		if err != nil {
			return failStart(err)
		}
		m.mu.Lock()
		if m.gen != myGen {
			m.mu.Unlock()
			_ = host.Close()
			cancel()
			return m.Snapshot(), context.Canceled, true
		}
		snap := host.Snapshot()
		m.p2pHost = host
		m.cancel = cancel
		m.status = "connected"
		m.phase = "connected"
		m.mode = mode
		m.resolvedProvider = resolved
		m.publicURL = snap.ConnectURI
		m.lastError = ""
		m.failureReason = ""
		m.autoRecoverable = false
		m.recoveryInFlight = false
		m.lastHealthyAt = time.Now().UTC()
		m.revision++
		m.armStabilityTimerLocked(myGen)
		if m.startedAt.IsZero() {
			m.startedAt = time.Now().UTC()
		}
		m.mu.Unlock()

		m.config.UpdateState(func(cs *ConfigState) {
			cs.ConnectionMode = "tunnel"
			cs.TunnelMode = resolved
			cs.QuickTunnel = false
			cs.PublicMcpURL = snap.ConnectURI
		})
		m.notifyStateChange()
		return m.Snapshot(), nil, false

	default:
		return failStart(fmt.Errorf(i18n.T("tunnel.err.unsupported_mode"), resolved))
	}

	// Keep the most recent child output so that if the tunnel client dies we can
	// report the actual reason in the UI instead of a bare "exit status 1".
	var outMu sync.Mutex
	var outTail []string
	record := func(line string) {
		line = strings.TrimSpace(RedactProxyURL(line))
		if line == "" {
			return
		}
		outMu.Lock()
		outTail = append(outTail, line)
		if len(outTail) > 12 {
			outTail = outTail[len(outTail)-12:]
		}
		outMu.Unlock()
	}

	var cfTracker *cloudflaredLineTracker
	if resolved == "cloudflare_quick" || resolved == "cloudflare_auth" {
		cfTracker = newCloudflaredLineTracker(readyURL)
	}

	urlCh := make(chan string, 1)
	exitCh := make(chan struct{})
	handleLine := func(line string) {
		if isStale() {
			return
		}
		record(line)
		LogDebug("tunnel:"+resolved, "%s", line)
		if isTsfunnelCertReadyEvent(line) {
			m.mu.Lock()
			if m.certReadyCh != nil {
				select {
				case <-m.certReadyCh:
				default:
					close(m.certReadyCh)
				}
			}
			m.mu.Unlock()
		}
		if cfTracker != nil {
			if u, ready := cfTracker.Feed(line); ready {
				select {
				case urlCh <- u:
				default:
				}
				m.applyConnectedURL(myGen, mode, resolved, u)
			}
			if cfTracker.IsRegistered() && m.cfStorm != nil && m.cfStorm.ObserveLine(line, time.Now()) {
				LogWarn("tunnel", "detected cloudflared context-canceled storm (TUN/FakeIP half-open); rebuilding tunnel")
				go m.triggerCancelStormRebuild(myGen)
				return
			}
			if cfTracker.IsRegistered() && isCloudflaredOriginErrorLine(line) {
				m.setWarningForGen(myGen, i18n.T("tunnel.warn.cf_origin_error", RedactProxyURL(strings.TrimSpace(line))))
			}
			return
		}
		if u := ExtractTunnelPublicURL(line, resolved); u != "" {
			select {
			case urlCh <- u:
			default:
			}
			m.applyConnectedURL(myGen, mode, resolved, u)
		}
	}

	// handleProviderExit updates state on unexpected process/SSH exit without holding m.mu
	// during config updates, external callbacks, or recovery scheduling.
	handleProviderExit := func(err error, wasActive bool, rel func()) {
		if rel != nil {
			rel()
		}
		if !wasActive {
			return
		}
		detail := ""
		outMu.Lock()
		if len(outTail) > 0 {
			detail = strings.Join(outTail, " | ")
		}
		outMu.Unlock()

		var msg string
		if err != nil {
			msg = i18n.T("tunnel.err.process_exited", err.Error())
		} else {
			msg = i18n.T("tunnel.err.process_exited_unexpected")
		}
		if detail != "" {
			msg += "（" + detail + "）"
		}
		reason := classifyTunnelError(detail + " " + msg)
		if reason == "tunnel_error" {
			reason = "process_exited"
		}

		m.mu.Lock()
		if m.gen != myGen || m.status == "local" || !m.desiredRunning {
			m.mu.Unlock()
			return
		}
		watchdogCancel := m.watchdogCancel
		m.watchdogCancel = nil
		if m.stableTimer != nil {
			m.stableTimer.Stop()
			m.stableTimer = nil
		}
		m.status = "error"
		m.phase = "error"
		m.lastError = msg
		m.failureReason = reason
		m.publicURL = ""
		m.consecutiveProbeFailures = 0
		m.revision++
		m.mu.Unlock()

		if watchdogCancel != nil {
			watchdogCancel()
		}
		LogError("tunnel", "provider=%s exited: %s", resolved, msg)
		m.config.UpdateState(func(cs *ConfigState) {
			cs.PublicMcpURL = ""
		})
		m.notifyStateChange()
		if mode != "auto" {
			m.requestRecovery(myGen, reason, false, false)
		}
	}

	if isStale() || ctx.Err() != nil {
		cancel()
		return m.Snapshot(), context.Canceled, true
	}

	if builtinSSHSpec != nil {
		tun, err := startBuiltinSSHTunnel(ctx, builtinSSHSpec.host, builtinSSHSpec.port, builtinSSHSpec.user, st.Port, handleLine)
		if err != nil {
			return failStart(err)
		}
		m.mu.Lock()
		if m.gen != myGen {
			m.mu.Unlock()
			tun.Close()
			cancel()
			return m.Snapshot(), context.Canceled, true
		}
		m.builtinSSH = tun
		m.cancel = cancel
		m.resolvedProvider = resolved
		m.mu.Unlock()

		go func() {
			err := <-tun.done
			m.mu.Lock()
			wasActive := m.builtinSSH == tun
			if wasActive {
				m.builtinSSH = nil
				m.cancel = nil
			}
			m.mu.Unlock()
			handleProviderExit(err, wasActive, nil)
			close(exitCh)
		}()
	} else {
		HideWindow(cmd)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		LogDebug("tunnel", "exec bin=%s args=%v", cmd.Path, cmd.Args[1:])
		if err := cmd.Start(); err != nil {
			return failStart(err)
		}

		release, bindErr := bindChildLifetime(cmd)
		if bindErr != nil {
			release = func() {}
		}

		m.mu.Lock()
		if m.gen != myGen {
			m.mu.Unlock()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			release()
			cancel()
			return m.Snapshot(), context.Canceled, true
		}
		m.cmd = cmd
		m.cancel = cancel
		m.releaseChild = release
		m.resolvedProvider = resolved
		m.mu.Unlock()

		scan := func(r io.Reader) {
			if r == nil {
				return
			}
			sc := bufio.NewScanner(r)
			for sc.Scan() {
				handleLine(sc.Text())
			}
		}
		go scan(stdout)
		go scan(stderr)

		go func() {
			err := cmd.Wait()
			var release func()
			m.mu.Lock()
			wasActive := m.cmd == cmd
			if wasActive {
				m.cmd = nil
				m.cancel = nil
				release = m.releaseChild
				m.releaseChild = nil
			}
			m.mu.Unlock()
			handleProviderExit(err, wasActive, release)
			close(exitCh)
		}()
	}

	if fixedURL != "" {
		m.applyConnectedURL(myGen, mode, resolved, strings.TrimRight(fixedURL, "/"))
		return m.Snapshot(), nil, false
	}

	waitTimeout := 25 * time.Second
	if mode == "auto" && resolved == "cloudflare_quick" {
		waitTimeout = 15 * time.Second
	}

	select {
	case u := <-urlCh:
		m.applyConnectedURL(myGen, mode, resolved, u)
		if resolved == "cloudflare_auth" {
			go m.probeCloudflareAuthHealth(ctx, myGen, u, st.Port)
		}
		return m.Snapshot(), nil, false
	case <-exitCh:
		snap := m.Snapshot()
		if snap.LastError != "" {
			return snap, fmt.Errorf("%s", snap.LastError), isStale()
		}
		return snap, fmt.Errorf("%s", i18n.T("tunnel.err.process_exited_unexpected")), isStale()
	case <-time.After(waitTimeout):
		var timeoutErr error
		var cleanup func()
		stale := false
		shouldNotify := false
		shouldRecover := false
		m.mu.Lock()
		stale = m.gen != myGen
		if !stale && m.publicURL == "" {
			if cfTracker != nil {
				detail := cfTracker.LastError()
				if detail == "" {
					outMu.Lock()
					if len(outTail) > 0 {
						detail = outTail[len(outTail)-1]
					}
					outMu.Unlock()
				}
				if detail != "" {
					m.lastError = i18n.T("tunnel.err.cf_edge_timeout", detail)
				} else {
					m.lastError = i18n.T("tunnel.err.timeout")
				}
			} else {
				m.lastError = i18n.T("tunnel.err.timeout")
			}
			cleanup = m.detachProviderLocked()
			m.status = "error"
			m.phase = "error"
			m.failureReason = "startup_timeout"
			m.revision++
			timeoutErr = fmt.Errorf("%s", m.lastError)
			shouldNotify = true
			shouldRecover = mode != "auto" && !isRecovery
		}
		m.mu.Unlock()
		if cleanup != nil {
			cleanup()
		}
		if shouldNotify {
			m.notifyStateChange()
		}
		if shouldRecover {
			m.requestRecovery(0, "startup_timeout", false, false)
		}
		return m.Snapshot(), timeoutErr, stale
	case <-parent.Done():
		m.Stop()
		return m.Snapshot(), parent.Err(), true
	}
}

func (m *TunnelManager) applyConnectedURL(expectedGen uint64, mode, resolved, baseURL string) {
	nowUTC := time.Now().UTC()
	localPort := m.config.State().Port
	m.mu.Lock()
	if expectedGen != 0 && m.gen != expectedGen {
		m.mu.Unlock()
		return
	}
	alreadySame := m.status == "connected" && m.phase == "connected" && m.resolvedProvider == resolved && m.publicURL == baseURL
	m.status = "connected"
	m.phase = "connected"
	m.mode = mode
	m.resolvedProvider = resolved
	m.publicURL = baseURL
	m.lastError = ""
	m.failureReason = ""
	m.warning = ""
	m.consecutiveProbeFailures = 0
	m.lastHealthyAt = nowUTC
	m.autoRecoverable = false
	m.recoveryInFlight = false
	m.stopRetryTimerLocked()
	if m.startedAt.IsZero() {
		m.startedAt = nowUTC
	}
	curGen := m.gen
	if !alreadySame {
		m.revision++
		m.armStabilityTimerLocked(curGen)
		m.startWatchdogLocked(curGen, baseURL, localPort)
	}
	m.mu.Unlock()

	var pubMcpURL, secretKey string
	m.config.UpdateState(func(cs *ConfigState) {
		cs.ConnectionMode = "tunnel"
		cs.TunnelMode = resolved
		cs.QuickTunnel = IsQuickTunnelMode(resolved)
		cs.PublicMcpURL = baseURL + cs.McpPath
		pubMcpURL = cs.PublicMcpURL
		secretKey = cs.SecretKey
	})
	if !alreadySame {
		LogInfo("tunnel", "connected mode=%s provider=%s publicUrl=%s", mode, resolved, baseURL)
		if pubMcpURL != "" {
			if secretKey != "" {
				fmt.Printf("  Public MCP URL:   %s?secret-key=%s\n", pubMcpURL, secretKey)
			} else {
				fmt.Printf("  Public MCP URL:   %s\n", pubMcpURL)
			}
		}
		m.notifyStateChange()
	}
}

func (m *TunnelManager) setError(mode, resolved string, err error) {
	m.setErrorWithReason(mode, resolved, err, classifyTunnelError(err.Error()))
}

func (m *TunnelManager) setErrorWithReason(mode, resolved string, err error, reason string) {
	redacted := RedactProxyURL(err.Error())
	m.mu.Lock()
	m.status = "error"
	m.phase = "error"
	m.mode = mode
	m.resolvedProvider = resolved
	m.publicURL = ""
	m.download = nil
	m.warning = ""
	m.lastError = redacted
	m.failureReason = reason
	m.revision++
	m.mu.Unlock()
	LogError("tunnel", "mode=%s provider=%s failed (%s): %s", mode, resolved, reason, redacted)
	m.notifyStateChange()
}

// cloudflaredLineTracker gates Cloudflare Tunnel readiness on an actual edge
// registration ("Registered tunnel connection") rather than the initial
// hostname banner, preventing false "connected" states that serve HTTP 530.
type cloudflaredLineTracker struct {
	mu          sync.Mutex
	pendingURL  string
	registered  bool
	lastErrLine string
}

func newCloudflaredLineTracker(knownURL string) *cloudflaredLineTracker {
	return &cloudflaredLineTracker{pendingURL: strings.TrimRight(strings.TrimSpace(knownURL), "/")}
}

// Feed inspects one cloudflared log line and returns (url, true) only after
// both the tunnel URL and a live edge registration have been observed.
func (t *cloudflaredLineTracker) Feed(line string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if u := ExtractTunnelPublicURL(line, "cloudflare_quick"); u != "" {
		t.pendingURL = u
	}
	if strings.Contains(line, "Registered tunnel connection") {
		t.registered = true
	}
	if isCloudflaredErrorLine(line) {
		t.lastErrLine = strings.TrimSpace(RedactProxyURL(line))
	}
	if t.registered && t.pendingURL != "" {
		return t.pendingURL, true
	}
	return "", false
}

func (t *cloudflaredLineTracker) LastError() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastErrLine
}

func (t *cloudflaredLineTracker) IsRegistered() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.registered
}

func isCloudflaredContextCanceledNoise(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "failed to proxy http") && strings.Contains(lower, "context canceled")
}

func isCloudflaredErrorLine(line string) bool {
	if isCloudflaredContextCanceledNoise(line) {
		return false
	}
	return strings.Contains(line, " ERR ") ||
		strings.Contains(line, "Unable to establish connection") ||
		strings.Contains(line, "Serve tunnel error") ||
		strings.Contains(line, "Failed to dial") ||
		strings.Contains(line, "TLS handshake")
}

func isCloudflaredOriginErrorLine(line string) bool {
	if isCloudflaredContextCanceledNoise(line) {
		return false
	}
	lower := strings.ToLower(line)
	return strings.Contains(lower, "unable to reach the origin service") ||
		strings.Contains(lower, "no ingress rules") ||
		strings.Contains(lower, "origin_error") ||
		(strings.Contains(line, " ERR ") && (strings.Contains(lower, "request failed") ||
			strings.Contains(lower, "connection refused") ||
			strings.Contains(lower, "bad gateway") ||
			strings.Contains(lower, "proxyerror")))
}

const (
	cfStormWindow     = 45 * time.Second
	cfStormThreshold  = 7
	cfStormCooldown   = 120 * time.Second
	cfStormMaxPerHour = 3
)

// cfCancelStormTracker detects TUN/FakeIP half-open HTTP/2 tunnel stalls where
// cloudflared emits a burst of "failed to proxy HTTP: context canceled" errors,
// while suppressing isolated client-cancel noise and enforcing cooldown/hourly caps.
type cfCancelStormTracker struct {
	mu           sync.Mutex
	fakeIPSeen   bool
	cancelTimes  []time.Time
	rebuildTimes []time.Time
	lastRebuild  time.Time
}

func newCFCancelStormTracker() *cfCancelStormTracker {
	return &cfCancelStormTracker{}
}

// ObserveLine inspects a cloudflared log line and returns true if a storm-driven
// tunnel rebuild should be triggered now.
func (s *cfCancelStormTracker) ObserveLine(line string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.Contains(line, "198.18.") || strings.Contains(line, "198.19.") {
		s.fakeIPSeen = true
	}
	if !isCloudflaredContextCanceledNoise(line) {
		return false
	}

	cutoff := now.Add(-cfStormWindow)
	kept := s.cancelTimes[:0]
	for _, t := range s.cancelTimes {
		if !t.Before(cutoff) {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	s.cancelTimes = kept

	if len(s.cancelTimes) < cfStormThreshold {
		return false
	}
	if !s.lastRebuild.IsZero() && now.Sub(s.lastRebuild) < cfStormCooldown {
		return false
	}
	hourCutoff := now.Add(-time.Hour)
	rebuilds := s.rebuildTimes[:0]
	for _, t := range s.rebuildTimes {
		if !t.Before(hourCutoff) {
			rebuilds = append(rebuilds, t)
		}
	}
	s.rebuildTimes = rebuilds
	if len(s.rebuildTimes) >= cfStormMaxPerHour {
		return false
	}

	s.cancelTimes = nil
	s.lastRebuild = now
	s.rebuildTimes = append(s.rebuildTimes, now)
	return true
}

// ResetStorm clears accumulated cancel timestamps upon healthy public 200 recovery.
func (s *cfCancelStormTracker) ResetStorm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelTimes = nil
}

func (m *TunnelManager) triggerCancelStormRebuild(expectedGen uint64) {
	m.requestRecovery(expectedGen, "cancel_storm", true, true)
}

func cloudflareTunnelProtocol() string {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("LOCAL_MCP_CF_PROTOCOL")))
	switch v {
	case "http2", "quic", "auto":
		return v
	default:
		return "http2"
	}
}

// NormalizeCloudflareToken extracts the raw Cloudflare Zero Trust tunnel token
// even if the user pasted the full install or run command from the dashboard
// (e.g. `cloudflared.exe service install eyJ...` or `cloudflared tunnel run --token eyJ...`).
func NormalizeCloudflareToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	trimQuotes := func(v string) string {
		return strings.Trim(v, "\"'`;,")
	}
	fields := strings.Fields(s)
	if len(fields) == 1 {
		tok := trimQuotes(fields[0])
		if strings.HasPrefix(tok, "--token=") {
			return trimQuotes(strings.TrimPrefix(tok, "--token="))
		}
		return tok
	}
	for i, f := range fields {
		clean := trimQuotes(f)
		if strings.HasPrefix(clean, "--token=") {
			if v := trimQuotes(strings.TrimPrefix(clean, "--token=")); v != "" {
				return v
			}
		}
		if (clean == "--token" || clean == "-t" || strings.EqualFold(clean, "install")) && i+1 < len(fields) {
			if v := trimQuotes(fields[i+1]); v != "" && !strings.HasPrefix(v, "-") {
				return v
			}
		}
		if strings.HasPrefix(clean, "eyJ") && len(clean) >= 24 {
			return clean
		}
	}
	return trimQuotes(s)
}

// NormalizeCloudflareHostname strips any http(s) scheme, path, query, fragment,
// or trailing dot/slash and returns the lowercase hostname.
func NormalizeCloudflareHostname(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") {
		s = s[len("https://"):]
	} else if strings.HasPrefix(lower, "http://") {
		s = s[len("http://"):]
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(strings.TrimRight(s, "./"))
	return strings.ToLower(s)
}

func (m *TunnelManager) setWarningForGen(gen uint64, msg string) {
	m.mu.Lock()
	applied := false
	if m.gen == gen && m.status == "connected" && m.warning != msg {
		m.warning = msg
		applied = true
	}
	m.mu.Unlock()
	if applied && msg != "" {
		LogWarn("tunnel", "%s", msg)
	}
}

func (m *TunnelManager) probeCloudflareAuthHealth(ctx context.Context, gen uint64, publicURL string, localPort int) {
	select {
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
		return
	}
	m.mu.Lock()
	stale := m.gen != gen || m.status != "connected"
	m.mu.Unlock()
	if stale {
		return
	}

	LogDebug("tunnel", "probing %s/health ...", publicURL)
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := ProbePublicHealth(probeCtx, publicURL)
	if res != nil {
		LogDebug("tunnel", "probe %s/health result: status=%d healthy=%v err=%v", publicURL, res.StatusCode, res.Healthy, err)
	} else {
		LogDebug("tunnel", "probe %s/health error: %v", publicURL, err)
	}
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		m.setWarningForGen(gen, i18n.T("tunnel.warn.cf_probe_failed", publicURL, RedactProxyURL(err.Error())))
		return
	}
	if res.Healthy {
		if m.cfStorm != nil {
			m.cfStorm.ResetStorm()
		}
		m.setWarningForGen(gen, "")
		return
	}
	switch {
	case res.StatusCode == 404:
		m.setWarningForGen(gen, i18n.T("tunnel.warn.cf_route_not_found", publicURL, localPort))
	case res.StatusCode >= 500:
		m.setWarningForGen(gen, i18n.T("tunnel.warn.cf_origin_unreachable", publicURL, res.StatusCode, localPort))
	default:
		m.setWarningForGen(gen, i18n.T("tunnel.warn.cf_unexpected_response", publicURL, res.StatusCode, localPort))
	}
}

// normalizeMountPath cleans an optional URL mount path prefix such as "/a" or "/team/pc1".
// It strips query/fragment, collapses duplicate slashes, trims trailing slashes, strips a
// trailing "/mcp" (if a user pasted a full MCP endpoint URL), and rejects unsafe or reserved
// prefixes. Returns "" for root mount.
func normalizeMountPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, "/")
	cleaned := make([]string, 0, len(parts))
	for _, seg := range parts {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		cleaned = append(cleaned, seg)
	}
	if len(cleaned) > 0 && strings.EqualFold(cleaned[len(cleaned)-1], "mcp") {
		cleaned = cleaned[:len(cleaned)-1]
	}
	if len(cleaned) == 0 {
		return ""
	}
	// Disallow mounting directly under /.well-known to avoid colliding with OAuth discovery routes.
	if strings.EqualFold(cleaned[0], ".well-known") {
		return ""
	}
	return "/" + strings.Join(cleaned, "/")
}

// ParseFRPCustomDomain splits a user-supplied FRP custom domain (with optional mount path)
// such as "mcp.example.com", "https://mcp.example.com/a", or "https://mcp.example.com/a/mcp"
// into the normalized lowercase hostname and optional mount basePath ("" or "/a").
func ParseFRPCustomDomain(raw string) (domain, basePath string) {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") {
		s = s[len("https://"):]
	} else if strings.HasPrefix(lower, "http://") {
		s = s[len("http://"):]
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	rest := ""
	if i := strings.IndexByte(s, '/'); i >= 0 {
		rest = s[i:]
		s = s[:i]
	}
	domain = strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "."))
	basePath = normalizeMountPath(rest)
	return domain, basePath
}

// PublicBasePath returns the configured mount path prefix (e.g. "/a") when LocalMCP is
// exposed under a shared domain with path-based routing, or "" when mounted at the domain root.
func (s ConfigState) PublicBasePath() string {
	if s.PublicMcpURL != "" {
		if u, err := url.Parse(s.PublicMcpURL); err == nil && u.Path != "" {
			p := strings.TrimRight(u.Path, "/")
			mcpPath := strings.TrimRight(s.McpPath, "/")
			if mcpPath != "" && strings.HasSuffix(p, mcpPath) {
				p = strings.TrimSuffix(p, mcpPath)
			}
			if bp := normalizeMountPath(p); bp != "" {
				return bp
			}
		}
	}
	if s.TunnelMode == "frp_custom" && s.FRPCustomDomain != "" {
		_, bp := ParseFRPCustomDomain(s.FRPCustomDomain)
		return bp
	}
	return ""
}

// BuildFRPCConfig normalizes the FRP custom domain (and optional mount path like
// "mcp.example.com/a") and renders a frpc.toml whose proxy name is scoped to the
// domain, mount path, and local port so multiple hosts can share one frps server
// (and even the same domain via distinct path prefixes) without proxy name or route
// collisions. The second return value is the normalized public target ("domain" or
// "domain/path") used to build https://<target>.
func BuildFRPCConfig(server string, port int, token, rawDomain string, localPort int) (tomlContent, domain string) {
	if port <= 0 {
		port = 7000
	}
	host, basePath := ParseFRPCustomDomain(rawDomain)

	var slug strings.Builder
	appendSlug := func(in string) {
		for _, r := range strings.ToLower(in) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				slug.WriteRune(r)
			} else if slug.Len() > 0 && slug.String()[slug.Len()-1] != '-' {
				slug.WriteByte('-')
			}
		}
	}
	appendSlug(host)
	if basePath != "" {
		if slug.Len() > 0 && slug.String()[slug.Len()-1] != '-' {
			slug.WriteByte('-')
		}
		appendSlug(basePath)
	}
	proxyName := fmt.Sprintf("localmcp-%d", localPort)
	if s := strings.Trim(slug.String(), "-"); s != "" {
		proxyName = fmt.Sprintf("localmcp-%s-%d", s, localPort)
	}

	locationsLine := ""
	if basePath != "" {
		locationsLine = fmt.Sprintf(
			"locations = [%q, %q, %q, %q]\n",
			basePath,
			"/.well-known/oauth-protected-resource"+basePath,
			"/.well-known/oauth-authorization-server"+basePath,
			"/.well-known/openid-configuration"+basePath,
		)
	}

	// loginFailExit defaults to true in frp: disable it so transient startup
	// network errors keep retrying instead of exiting immediately with status 1.
	tomlContent = fmt.Sprintf(
		"serverAddr = %q\nserverPort = %d\nloginFailExit = false\nauth.method = \"token\"\nauth.token = %q\n\n[[proxies]]\nname = %q\ntype = \"http\"\nlocalIP = \"127.0.0.1\"\nlocalPort = %d\ncustomDomains = [%q]\n%s",
		server, port, token, proxyName, localPort, host, locationsLine,
	)
	return tomlContent, host + basePath
}

