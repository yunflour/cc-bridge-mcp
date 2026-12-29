package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/x500x/local-mcp-go/internal/agents"
	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/masking"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
	"github.com/x500x/local-mcp-go/internal/tools"
)

// Router handles the /admin console, /assets/*, and /api/ui/* endpoints.
type adminSlowSnapshot struct {
	engines      any
	skills       any
	skillSources any
	autostart    any
	quota        any
	updatedAt    time.Time
}

type Router struct {
	config         *core.RuntimeConfig
	auth           *core.AuthService
	audit          *core.AuditLogger
	hub            *agents.Hub
	tunnel         *core.TunnelManager
	shares         *core.FileShareManager
	upstreams      *mcpclient.Manager
	masking        *masking.Manager
	localTLS       *core.LocalTLSManager
	planGate       *tools.PlanGateManager
	onToolsChanged func()

	skillsMu       sync.Mutex // Orders discovery and publication of the skill cache.
	slowMu         sync.RWMutex
	slowCache      adminSlowSnapshot
	slowRefreshing bool
	slowEvictTimer *time.Timer

	adminPresence atomic.Int64
	closeOnce     sync.Once
	closeCh       chan struct{}
}

// NewRouter creates a UI Router with zero eager background scans until /admin is visited.
func NewRouter(
	cfg *core.RuntimeConfig,
	auth *core.AuthService,
	audit *core.AuditLogger,
	hub *agents.Hub,
	tunnel *core.TunnelManager,
	shares *core.FileShareManager,
	upstreams *mcpclient.Manager,
	onToolsChanged func(),
) *Router {
	return &Router{
		config:         cfg,
		auth:           auth,
		audit:          audit,
		hub:            hub,
		tunnel:         tunnel,
		shares:         shares,
		upstreams:      upstreams,
		onToolsChanged: onToolsChanged,
		closeCh:        make(chan struct{}),
	}
}

// Close terminates any active /admin presence SSE streams so HTTP shutdown does not block.
func (u *Router) Close() {
	u.closeOnce.Do(func() {
		if u.closeCh != nil {
			close(u.closeCh)
		}
	})
}

// HasActiveAdminClients reports whether at least one /admin browser tab currently holds an open presence stream.
func (u *Router) HasActiveAdminClients() bool {
	return u.adminPresence.Load() > 0
}

// SetMasking attaches a privacy masking manager to the UI router.
func (u *Router) SetMasking(m *masking.Manager) {
	u.masking = m
}

// SetLocalTLS attaches a local TLS manager to the UI router.
func (u *Router) SetLocalTLS(m *core.LocalTLSManager) {
	u.localTLS = m
}

// SetPlanGate attaches the code-level Plan Mode hard gate manager to the UI router.
func (u *Router) SetPlanGate(pg *tools.PlanGateManager) {
	u.planGate = pg
}

func (u *Router) refreshAdminSlowCache() {
	u.slowMu.Lock()
	if u.slowRefreshing {
		u.slowMu.Unlock()
		return
	}
	u.slowRefreshing = true
	u.slowMu.Unlock()

	defer func() {
		u.slowMu.Lock()
		u.slowRefreshing = false
		u.slowMu.Unlock()
	}()

	engines := agents.DetectEngines(nil)
	autostart := core.AutostartStatus()
	quota := u.hub.QuotaOverview()

	u.skillsMu.Lock()
	defer u.skillsMu.Unlock()
	_, skills, skillSources := core.DiscoverSkillsDetailed(u.config.State())
	u.slowMu.Lock()
	u.slowCache = adminSlowSnapshot{
		engines:      engines,
		skills:       skills,
		skillSources: skillSources,
		autostart:    autostart,
		quota:        quota,
		updatedAt:    time.Now(),
	}
	if u.slowEvictTimer == nil {
		u.slowEvictTimer = time.AfterFunc(90*time.Second, func() {
			u.slowMu.Lock()
			idle := !u.slowCache.updatedAt.IsZero() && time.Since(u.slowCache.updatedAt) >= 85*time.Second
			if idle {
				u.slowCache = adminSlowSnapshot{}
			}
			u.slowEvictTimer = nil
			u.slowMu.Unlock()
			if idle {
				core.ReclaimOSMemory()
			}
		})
	} else {
		u.slowEvictTimer.Reset(90 * time.Second)
	}
	u.slowMu.Unlock()
	time.AfterFunc(2500*time.Millisecond, core.ReclaimOSMemory)
}

func (u *Router) getAdminSlowSnapshot() adminSlowSnapshot {
	u.slowMu.RLock()
	snap := u.slowCache
	stale := snap.updatedAt.IsZero() || time.Since(snap.updatedAt) > 60*time.Second
	u.slowMu.RUnlock()
	if stale {
		go u.refreshAdminSlowCache()
	}
	return snap
}

func (u *Router) isUIAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	s := u.config.State()
	if s.ConnectionMode == "local" && u.auth.IsTrustedDirectLoopback(r) {
		return true
	}
	if u.auth.HasValidSecretKey(r) {
		if w != nil {
			if valid, _ := u.auth.VerifyUISessionCookie(r); !valid {
				u.auth.IssueUISessionCookie(w, r)
			}
		}
		return true
	}
	if valid, refresh := u.auth.VerifyUISessionCookie(r); valid {
		if refresh && w != nil {
			u.auth.IssueUISessionCookie(w, r)
		}
		return true
	}
	return false
}

func readJSONBody(r *http.Request, dst any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 4*1024*1024)).Decode(dst)
}

// Handle dispatches UI, asset, and /api/ui/* HTTP requests. Returns true if handled.
func (u *Router) Handle(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.Path

	// Root browser portal page
	if p == "/" && core.IsBrowserHTMLRequest(r) {
		s := u.config.State()
		lang := i18n.ResolveRequest(s.UILanguage, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(core.RenderPortalPage(s.ServerName, s.DeviceID, s.Version, lang)))
		}
		return true
	}

	// Favicon, apple-touch-icon & manifest dynamically resolved by preset or platform
	if p == "/apple-touch-icon.png" || p == "/favicon.png" || p == "/favicon.ico" {
		s := u.config.State()
		return ServeDeviceIcon(w, r, s.CustomIconPath, s.Platform)
	}
	if p == "/icon.svg" {
		return ServeEmbeddedAsset(w, r, "icon.svg")
	}

	// Asset version metadata
	if p == "/assets/version.json" {
		core.SendJSON(w, http.StatusOK, map[string]any{"version": AssetVersion(), "appVersion": core.Version}, nil)
		return true
	}

	// Embedded static assets under /assets/*
	if strings.HasPrefix(p, "/assets/") {
		return ServeEmbeddedAsset(w, r, strings.TrimPrefix(p, "/assets/"))
	}

	// Browser Management Console (/admin)
	if p == "/admin" || p == "/admin/" {
		s := u.config.State()
		lang := i18n.ResolveRequest(s.UILanguage, r)
		adminPath := core.RequestBasePath(r) + "/admin"
		if !u.isUIAuthenticated(w, r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(core.RenderAuthLoginPage(s.ServerName, adminPath, "", lang)))
			return true
		}
		// Strip ?secret-key= from browser URL once session cookie is issued
		if r.Method == http.MethodGet && (r.URL.Query().Get("secret-key") != "" || r.URL.Query().Get("key") != "") {
			http.Redirect(w, r, adminPath, http.StatusFound)
			return true
		}
		_ = u.getAdminSlowSnapshot()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		WriteAdminConsoleHTML(w, s.ServerName, s.Version, s.UILanguage, lang)
		return true
	}

	// Upstream Sub-MCP OAuth 2.1 Browser Callback (validated by single-use 192-bit cryptographic state)
	if r.Method == http.MethodGet && p == "/api/oauth/mcp/callback" {
		if u.upstreams == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(renderMCPOAuthCallbackHTML("", 0, fmt.Errorf("上游 MCP 管理器未启用"))))
			return true
		}
		serverName, snap, err := u.upstreams.CompleteOAuthCallback(r.Context(), r.URL.Query())
		if err == nil && u.onToolsChanged != nil {
			u.onToolsChanged()
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		_, _ = w.Write([]byte(renderMCPOAuthCallbackHTML(serverName, snap.ToolCount, err)))
		return true
	}

	if !strings.HasPrefix(p, "/api/ui/") {
		return false
	}

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}

	if r.Method == http.MethodGet && p == "/api/ui/i18n" {
		s := u.config.State()
		lang := i18n.ResolveRequest(s.UILanguage, r)
		payload := i18n.InitPayload(s.UILanguage, lang)
		payload["ok"] = true
		core.SendJSON(w, http.StatusOK, payload, nil)
		return true
	}

	// Unauthenticated login / logout endpoints
	if r.Method == http.MethodPost && p == "/api/ui/login" {
		ip := u.auth.ClientIP(r)
		if ok, retry := u.auth.CheckLoginRateLimit(ip); !ok {
			core.SendJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": fmt.Sprintf("Too many attempts, retry in %ds", retry)}, nil)
			return true
		}
		var body struct {
			Key       string `json:"key"`
			SecretKey string `json:"secretKey"`
		}
		_ = readJSONBody(r, &body)
		cand := body.Key
		if cand == "" {
			cand = body.SecretKey
		}
		if !u.auth.ValidateSecretKeyString(cand) {
			u.auth.RecordLoginResult(ip, false)
			core.SendJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "Invalid secret key"}, nil)
			return true
		}
		u.auth.RecordLoginResult(ip, true)
		u.auth.IssueUISessionCookie(w, r)
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true}, nil)
		return true
	}

	if r.Method == http.MethodPost && p == "/api/ui/logout" {
		u.auth.ClearUISessionCookieForRequest(w, r)
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true}, nil)
		return true
	}

	// All remaining /api/ui/* endpoints require UI auth
	if !u.isUIAuthenticated(w, r) {
		core.SendJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "Unauthorized"}, nil)
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !u.auth.HasValidSecretKey(r) && u.auth.HasCrossSiteWebOrigin(r) {
		core.SendJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Cross-site request blocked"}, nil)
		return true
	}

	u.dispatchAuthedAPI(w, r)
	return true
}

func (u *Router) dispatchAuthedAPI(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	s := u.config.State()
	lang := i18n.ResolveRequest(s.UILanguage, r)
	t := func(key string, args ...any) string { return i18n.TLang(lang, key, args...) }

	if u.handleMaskingAPI(w, r) {
		return
	}
	switch {
	case r.Method == http.MethodGet && p == "/api/ui/ping":
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "ts": time.Now().UnixMilli()}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/session-check":
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "authenticated": true, "deviceId": s.DeviceID}, nil)

	// Browser Management Console (/admin) APIs
	case r.Method == http.MethodGet && p == "/api/ui/admin/presence":
		flusher, ok := w.(http.Flusher)
		if !ok {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "Streaming unsupported"}, nil)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		u.adminPresence.Add(1)
		defer u.adminPresence.Add(-1)
		_, _ = io.WriteString(w, ": connected\n\n")
		flusher.Flush()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-u.closeCh:
				return
			case <-ticker.C:
				if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}

	case r.Method == http.MethodGet && p == "/api/ui/admin/tunnel/status":
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"tunnel":     u.tunnel.Snapshot(),
			"serverTime": time.Now().UTC().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/tunnel/events":
		flusher, ok := w.(http.Flusher)
		if !ok {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "Streaming unsupported"}, nil)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsub := u.tunnel.Subscribe()
		defer unsub()

		writeSnap := func(snap core.TunnelSnapshot) error {
			b, err := json.Marshal(snap)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", b); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}

		if err := writeSnap(u.tunnel.Snapshot()); err != nil {
			return
		}
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-u.closeCh:
				return
			case snap, open := <-ch:
				if !open {
					return
				}
				if err := writeSnap(snap); err != nil {
					return
				}
			case <-ticker.C:
				if _, err := fmt.Fprintf(w, "event: heartbeat\ndata: {\"timestamp\":%d}\n\n", time.Now().UnixMilli()); err != nil {
					return
				}
				flusher.Flush()
			}
		}

	case r.Method == http.MethodGet && p == "/api/ui/admin/state":
		localScheme := "http"
		if s.LocalHTTPS {
			localScheme = "https"
		}
		mcpURL := fmt.Sprintf("%s://127.0.0.1:%d%s?secret-key=%s", localScheme, s.Port, s.McpPath, s.SecretKey)
		if s.PublicMcpURL != "" {
			mcpURL = s.PublicMcpURL + "?secret-key=" + s.SecretKey
		}
		var localTLSStatus any
		if u.localTLS != nil {
			localTLSStatus = u.localTLS.Status()
		}
		slow := u.getAdminSlowSnapshot()
		guideContent := ""
		if s.GuideFilePath != "" {
			if b, err := os.ReadFile(s.GuideFilePath); err == nil {
				guideContent = string(b)
			}
		}
		rootStatus := make(map[string]bool, len(s.AllowedRoots))
		for _, root := range s.AllowedRoots {
			st, err := os.Stat(root)
			rootStatus[root] = err == nil && st.IsDir()
		}
		exePath, _ := os.Executable()
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"deviceId":       s.DeviceID,
			"deviceName":     s.DeviceName,
			"serverName":       s.ServerName,
			"uiLanguage":       s.UILanguage,
			"resolvedLanguage": lang,
			"languages":        i18n.Languages(),
			"version":          s.Version,
			"platform":       s.Platform,
			"platformLabel":  core.PlatformLabel(s.Platform),
			"executablePath": exePath,
			"port":           s.Port,
			"host":           s.Host,
			"mcpPath":        s.McpPath,
			"connectionMode":  s.ConnectionMode,
			"tunnelMode":      s.TunnelMode,
			"localHttps":      s.LocalHTTPS,
			"localTlsCert":    s.LocalTLSCert,
			"localTlsKey":     s.LocalTLSKey,
			"localTlsHosts":   strings.Join(s.LocalTLSHosts, ","),
			"localTls":        localTLSStatus,
			"autoOpenBrowser": s.AutoOpenBrowser,
			"hideWindow":      s.HideWindow,
			"hideTaskWindows": s.HideTaskWindows,
			"debugMode":       s.DebugMode,
			"publicMcpUrl":    s.PublicMcpURL,
			"startedAt":      s.StartedAt.Format(time.RFC3339),
			"uptimeSeconds":  int(time.Since(s.StartedAt).Seconds()),
			"hasControlPin":  u.config.HasConfiguredControlPin(),
			"envFilePath":    s.EnvFilePath,
			"mcpUrl":         mcpURL,
			"secretKey":      s.SecretKey,
			"allowedRoots":   s.ConfiguredRoots(),
			"autoAllowedRoots": s.AllowedRoots[len(s.ConfiguredRoots()):],
			"rootStatus":     rootStatus,
			"localDrives":    core.DetectLocalDrives(),
			"engines":        slow.engines,
			"slowReady":      !slow.updatedAt.IsZero(),
			"tunnel":         u.tunnel.Snapshot(),
			"quota":          slow.quota,
			"autostart":      slow.autostart,
			"skills":         slow.skills,
			"skillSources":   slow.skillSources,
			"enabledSkills":    s.EnabledSkills,
			"disabledSkills":   s.DisabledSkills,
			"pinnedSkills":     s.PinnedSkills,
			"pluginSkillsMode": core.NormalizePluginSkillsMode(s.PluginSkillsMode),
			"skillModes":       nonNilSkillModes(s.SkillModes),
			"fileShares":     u.shares.List(),
			"guidePath":      s.GuideFilePath,
			"guideContent":   guideContent,
			"iconPreset":     s.CustomIconPath,
			"collabNodes":    core.ListCollabNodes(s.ArtifactDir),
			"upstreamMcp":    u.upstreams.Summary(),
			"masking":        u.maskingStatePayload(),
			"planMode": map[string]any{
				"enabled":          s.PlanModeGate,
				"whitelist":        s.PlanModeWhitelist,
				"defaultWhitelist": core.DefaultPlanModeWhitelist(),
				"turnIdleSeconds":  s.PlanModeTurnIdleSeconds,
				"prompt":           s.PlanModePrompt,
				"defaultPrompt":    core.DefaultPlanModePrompt(),
				"isCustomPrompt":   strings.TrimSpace(s.PlanModePrompt) != "" && strings.TrimSpace(s.PlanModePrompt) != strings.TrimSpace(core.DefaultPlanModePrompt()),
				"runtime":          u.planGate.Summary(s),
			},
			"permissions": map[string]bool{
				"allowWrites":          s.AllowWrites,
				"allowShell":           s.AllowShell,
				"allowUnsafeShell":     s.AllowUnsafeShell,
				"allowScreenshot":      s.AllowScreenshot,
				"allowOpen":            s.AllowOpen,
				"allowGui":             s.AllowGui,
				"allowAgents":          s.AllowAgents,
				"geminiNativeApproval": s.GeminiNativeApproval,
				"autoSyncClaudeMcp":    s.AutoSyncClaudeMCP,
				"autoEnableSkills":     s.AutoEnableSkills,
				"planModeGate":         s.PlanModeGate,
			},
			"recentEvents": u.audit.Recent(120),
			"runtimeLogs":  core.RecentRuntimeLogs(200),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/config":
		var body struct {
			Permissions       map[string]bool `json:"permissions"`
			AllowedRoots      *[]string       `json:"allowedRoots"`
			CreateMissingDirs bool            `json:"createMissingDirs"`
			ServerName        *string         `json:"serverName"`
			ControlPin        *string         `json:"controlPin"`
			SecretKey         *string         `json:"secretKey"`
			IconPreset        *string         `json:"iconPreset"`
			Port              *int            `json:"port"`
			AutoOpenBrowser   *bool           `json:"autoOpenBrowser"`
			HideWindow        *bool           `json:"hideWindow"`
			HideTaskWindows   *bool           `json:"hideTaskWindows"`
			DebugMode         *bool           `json:"debugMode"`
			UILanguage        *string         `json:"uiLanguage"`
			LocalHTTPS              *bool     `json:"localHttps"`
			LocalTLSCert            *string   `json:"localTlsCert"`
			LocalTLSKey             *string   `json:"localTlsKey"`
			LocalTLSHosts           *string   `json:"localTlsHosts"`
			PlanModeWhitelist       *[]string `json:"planModeWhitelist"`
			PlanModeTurnIdleSeconds *int      `json:"planModeTurnIdleSeconds"`
			PlanModeIdleMinutes     *int      `json:"planModeIdleMinutes"`
			PlanModePrompt          *string   `json:"planModePrompt"`
			PluginSkillsMode        *string   `json:"pluginSkillsMode"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if body.Port != nil && (*body.Port < 1 || *body.Port > 65535) {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.invalid_port")}, nil)
			return
		}
		var nextLang string
		if body.UILanguage != nil {
			nextLang = i18n.NormalizeSetting(*body.UILanguage)
			if nextLang == "" {
				core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.invalid_language")}, nil)
				return
			}
		}
		var nextSecret string
		if body.SecretKey != nil {
			nextSecret = strings.TrimSpace(*body.SecretKey)
			if nextSecret == "" || strings.ContainsAny(nextSecret, " \t\r\n") {
				core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.invalid_secret_empty_ws")}, nil)
				return
			}
		}
		var normalizedRoots []string
		if body.AllowedRoots != nil {
			normalizedRoots = core.NormalizeRoots(s.Cwd, *body.AllowedRoots)
			if body.CreateMissingDirs {
				for _, dir := range normalizedRoots {
					if _, err := os.Stat(dir); os.IsNotExist(err) {
						if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
							core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.mkdir_failed", dir, mkErr)}, nil)
							return
						}
					}
				}
			}
		}
		syncMcpWanted := false
		resetPlanGate := false
		refreshSkillsWanted := false
		u.config.UpdateState(func(st *core.ConfigState) {
			if body.Permissions != nil {
				if v, ok := body.Permissions["allowWrites"]; ok {
					st.AllowWrites = v
				}
				if v, ok := body.Permissions["allowShell"]; ok {
					st.AllowShell = v
				}
				if v, ok := body.Permissions["allowUnsafeShell"]; ok {
					st.AllowUnsafeShell = v
				}
				if v, ok := body.Permissions["allowScreenshot"]; ok {
					st.AllowScreenshot = v
				}
				if v, ok := body.Permissions["allowOpen"]; ok {
					st.AllowOpen = v
				}
				if v, ok := body.Permissions["allowGui"]; ok {
					st.AllowGui = v
				}
				if v, ok := body.Permissions["allowAgents"]; ok {
					st.AllowAgents = v
				}
				if v, ok := body.Permissions["geminiNativeApproval"]; ok {
					st.GeminiNativeApproval = v
				}
				if v, ok := body.Permissions["autoSyncClaudeMcp"]; ok {
					st.AutoSyncClaudeMCP = v
					if v {
						syncMcpWanted = true
					}
				}
				if v, ok := body.Permissions["autoEnableSkills"]; ok {
					st.AutoEnableSkills = v
					refreshSkillsWanted = true
				}
				if v, ok := body.Permissions["planModeGate"]; ok {
					if v && !st.PlanModeGate {
						resetPlanGate = true
					}
					st.PlanModeGate = v
				}
			}
			if body.PlanModeWhitelist != nil {
				wl := core.NormalizePlanModeWhitelist(*body.PlanModeWhitelist)
				if len(wl) == 0 {
					wl = core.DefaultPlanModeWhitelist()
				}
				st.PlanModeWhitelist = wl
			}
			if body.PluginSkillsMode != nil {
				st.PluginSkillsMode = core.NormalizePluginSkillsMode(*body.PluginSkillsMode)
				refreshSkillsWanted = true
			}
			if body.PlanModeTurnIdleSeconds != nil {
				secs := *body.PlanModeTurnIdleSeconds
				if secs < 1 {
					secs = core.DefaultPlanModeTurnIdleSecs
				} else if secs > 7200 {
					secs = 7200
				}
				st.PlanModeTurnIdleSeconds = secs
			} else if body.PlanModeIdleMinutes != nil {
				mins := *body.PlanModeIdleMinutes
				secs := mins * 60
				if secs < 1 {
					secs = core.DefaultPlanModeTurnIdleSecs
				} else if secs > 7200 {
					secs = 7200
				}
				st.PlanModeTurnIdleSeconds = secs
			}
			if body.AllowedRoots != nil {
				st.AllowedRoots = normalizedRoots
				syncMcpWanted = true
				refreshSkillsWanted = true
			}
			if body.ServerName != nil {
				name := strings.TrimSpace(*body.ServerName)
				if name != "" {
					name, _ = core.TruncateUTF8Bytes(name, 80)
					st.ServerName = name
				}
			}
			if body.ControlPin != nil {
				st.ControlPin = strings.TrimSpace(*body.ControlPin)
			}
			if body.IconPreset != nil {
				st.CustomIconPath = strings.TrimSpace(*body.IconPreset)
			}
			if body.Port != nil {
				st.Port = *body.Port
			}
			if body.AutoOpenBrowser != nil {
				st.AutoOpenBrowser = *body.AutoOpenBrowser
			}
			if body.HideWindow != nil {
				st.HideWindow = *body.HideWindow
			}
			if body.HideTaskWindows != nil {
				st.HideTaskWindows = *body.HideTaskWindows
			}
			if body.DebugMode != nil {
				st.DebugMode = *body.DebugMode
			}
			if body.UILanguage != nil {
				st.UILanguage = nextLang
			}
			if body.LocalHTTPS != nil {
				st.LocalHTTPS = *body.LocalHTTPS
			}
			if body.LocalTLSCert != nil {
				st.LocalTLSCert = core.ExpandHome(strings.TrimSpace(*body.LocalTLSCert))
			}
			if body.LocalTLSKey != nil {
				st.LocalTLSKey = core.ExpandHome(strings.TrimSpace(*body.LocalTLSKey))
			}
			if body.LocalTLSHosts != nil {
				parts := strings.Split(*body.LocalTLSHosts, ",")
				hosts := make([]string, 0, len(parts))
				for _, part := range parts {
					if h := strings.TrimSpace(part); h != "" {
						hosts = append(hosts, h)
					}
				}
				st.LocalTLSHosts = hosts
			}
		})
		if resetPlanGate && u.planGate != nil {
			u.planGate.ResetAll()
		}
		if body.PlanModePrompt != nil {
			if err := u.config.SavePlanModePrompt(*body.PlanModePrompt); err != nil {
				core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
				return
			}
		}
		if body.AllowedRoots != nil && len(normalizedRoots) > 0 {
			u.config.SyncAutoAllowedDirs()
		}
		if syncMcpWanted && u.upstreams != nil {
			go u.upstreams.SyncClaudeCodeServers()
		}
		if body.UILanguage != nil {
			i18n.SetDefault(nextLang)
			cookieVal := nextLang
			maxAge := 365 * 24 * 3600
			if nextLang == "auto" {
				cookieVal = ""
				maxAge = -1
			}
			http.SetCookie(w, &http.Cookie{
				Name:     "lmcp_lang",
				Value:    cookieVal,
				Path:     "/",
				MaxAge:   maxAge,
				SameSite: http.SameSiteLaxMode,
			})
		}
		if body.SecretKey != nil {
			u.config.SetSecretKey(nextSecret)
			u.auth.IssueUISessionCookie(w, r)
		}
		if err := u.config.PersistToEnv(); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_env_failed", err.Error())}, nil)
			return
		}
		if refreshSkillsWanted {
			u.slowMu.RLock()
			warm := !u.slowCache.updatedAt.IsZero() || u.slowCache.skills != nil
			u.slowMu.RUnlock()
			if warm {
				u.skillsMu.Lock()
				_, skills, sources := core.DiscoverSkillsDetailed(u.config.State())
				u.slowMu.Lock()
				u.slowCache.skills = skills
				u.slowCache.skillSources = sources
				u.slowMu.Unlock()
				u.skillsMu.Unlock()
			}
		}
		var tlsStatus any
		if u.localTLS != nil && (body.LocalHTTPS != nil || body.LocalTLSCert != nil || body.LocalTLSKey != nil || body.LocalTLSHosts != nil) {
			if u.config.State().LocalHTTPS {
				stTLS, tlsErr := u.localTLS.EnsureCert()
				if tlsErr != nil {
					core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": tlsErr.Error(), "localTls": stTLS}, nil)
					return
				}
				tlsStatus = stTLS
			} else {
				tlsStatus = u.localTLS.Status()
			}
		}
		if body.HideWindow != nil {
			core.ApplyConsoleWindowHidden(*body.HideWindow)
		}
		if u.onToolsChanged != nil {
			u.onToolsChanged()
		}
		resp := map[string]any{"ok": true, "persisted": true, "savedAt": time.Now().Format(time.RFC3339)}
		if tlsStatus != nil {
			resp["localTls"] = tlsStatus
		}
		core.SendJSON(w, http.StatusOK, resp, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/plan-mode/reset":
		cleared := 0
		if u.planGate != nil {
			cleared = u.planGate.ResetAll()
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"resetSessions":  cleared,
			"runtime":        u.planGate.Summary(u.config.State()),
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/tls/ca.crt":
		if u.localTLS == nil {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Local TLS unavailable"}, nil)
			return
		}
		pemBytes, err := u.localTLS.CACertPEM()
		if err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
		w.Header().Set("Content-Disposition", `attachment; filename="localmcp-local-ca.crt"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(pemBytes)

	case r.Method == http.MethodPost && p == "/api/ui/admin/tls/regenerate":
		if u.localTLS == nil {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Local TLS unavailable"}, nil)
			return
		}
		var req struct {
			ResetCA bool `json:"resetCa"`
		}
		_ = readJSONBody(r, &req)
		stTLS, err := u.localTLS.Regenerate(req.ResetCA)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "localTls": stTLS}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "localTls": stTLS}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/save":
		if err := u.config.PersistToEnv(); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_env_failed", err.Error())}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"envFilePath": u.config.State().EnvFilePath,
			"savedAt":     time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/reload":
		reloaded := u.config.Reload(true)
		if u.upstreams != nil {
			_ = u.upstreams.ReloadFromDisk()
		}
		if u.onToolsChanged != nil {
			u.onToolsChanged()
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "reloaded": reloaded}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/rotate-key":
		var body struct {
			SecretKey string `json:"secretKey"`
		}
		_ = readJSONBody(r, &body)
		nextKey := strings.TrimSpace(body.SecretKey)
		if nextKey != "" {
			if strings.ContainsAny(nextKey, " \t\r\n") {
				core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.invalid_secret_ws")}, nil)
				return
			}
		} else {
			b := make([]byte, 24)
			_, _ = rand.Read(b)
			nextKey = hex.EncodeToString(b)
		}
		u.config.SetSecretKey(nextKey)
		if err := u.config.PersistToEnv(); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_env_failed", err.Error())}, nil)
			return
		}
		u.auth.IssueUISessionCookie(w, r)
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "secretKey": nextKey, "savedAt": time.Now().Format(time.RFC3339)}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/tunnel/save":
		var req core.TunnelOptions
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		u.tunnel.SaveOptions(req)
		if err := u.config.PersistToEnv(); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_tunnel_failed", err.Error())}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnel": u.tunnel.Snapshot(), "savedAt": time.Now().Format(time.RFC3339)}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/logs/clear":
		core.ClearRuntimeLogs()
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/tunnel/start":
		var req core.TunnelOptions
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.LogInfo("webui", "tunnel switch requested: mode=%s", req.Mode)
		u.tunnel.SaveOptions(req)
		snap, err := u.tunnel.Start(context.Background(), req)
		if err != nil {
			_ = u.config.PersistToEnv()
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "tunnel": snap}, nil)
			return
		}
		if err := u.config.PersistToEnv(); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_env_failed", err.Error())}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnel": snap, "savedAt": time.Now().Format(time.RFC3339)}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/tunnel/stop":
		core.LogInfo("webui", "tunnel stop requested")
		u.tunnel.Stop()
		_ = u.config.PersistToEnv()
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "tunnel": u.tunnel.Snapshot()}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/tunnel/retry":
		core.LogInfo("webui", "tunnel manual retry requested")
		triggered := u.tunnel.RetryNow()
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "triggered": triggered, "tunnel": u.tunnel.Snapshot()}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/service":
		var req struct {
			Action string `json:"action"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		var msg string
		var err error
		if req.Action == "uninstall" {
			msg, err = core.UninstallAutostart()
		} else {
			msg, err = core.InstallAutostart(s.Cwd)
		}
		if err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		autoSt := core.AutostartStatus()
		u.slowMu.Lock()
		u.slowCache.autostart = autoSt
		u.slowMu.Unlock()
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "autostart": autoSt}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mesh":
		var req struct {
			Action string `json:"action"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if req.Action == "uninstall" {
			res := core.UninstallMeshSkills("")
			core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res}, nil)
			return
		}
		res := core.InstallMeshSkills("")
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/guide":
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if s.GuideFilePath == "" {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Guide path not configured"}, nil)
			return
		}
		if err := os.MkdirAll(filepath.Dir(s.GuideFilePath), 0o755); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if err := os.WriteFile(s.GuideFilePath, []byte(req.Content), 0o644); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "path": s.GuideFilePath}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/skills":
		var req struct {
			EnabledSkills    []string          `json:"enabledSkills"`
			DisabledSkills   []string          `json:"disabledSkills"`
			PinnedSkills     []string          `json:"pinnedSkills"`
			PluginSkillsMode *string           `json:"pluginSkillsMode"`
			SkillModes       map[string]string `json:"skillModes"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		u.skillsMu.Lock()
		defer u.skillsMu.Unlock()

		// A partial legacy request can use a bare name while the opposite list
		// uses the stable key. Match aliases only when discovery exposes one.
		current := u.config.State()
		aliases := make(map[string]string)
		if (req.EnabledSkills != nil && req.DisabledSkills == nil && len(current.DisabledSkills) > 0) ||
			(req.DisabledSkills != nil && req.EnabledSkills == nil && len(current.EnabledSkills) > 0) {
			_, skills, _ := core.DiscoverSkillsDetailed(current)
			for _, sk := range skills {
				if sk.Name != sk.ConfigKey {
					aliases[strings.ToLower(sk.Name)] = strings.ToLower(sk.ConfigKey)
				}
			}
		}
		pruneOpposite := func(existing, changed []string) []string {
			keyOf := func(name string) string {
				key := strings.ToLower(strings.TrimSpace(name))
				if stable, ok := aliases[key]; ok {
					return stable
				}
				return key
			}
			keys := make(map[string]struct{}, len(changed))
			for _, name := range changed {
				keys[keyOf(name)] = struct{}{}
			}
			kept := make([]string, 0, len(existing))
			for _, name := range existing {
				if _, ok := keys[keyOf(name)]; !ok {
					kept = append(kept, name)
				}
			}
			return kept
		}
		if err := u.config.UpdateStateAndPersistToEnv(func(st *core.ConfigState) {
			if req.EnabledSkills != nil {
				st.EnabledSkills = req.EnabledSkills
				if req.DisabledSkills == nil && len(st.DisabledSkills) > 0 {
					st.DisabledSkills = pruneOpposite(st.DisabledSkills, req.EnabledSkills)
				}
			}
			if req.DisabledSkills != nil {
				st.DisabledSkills = req.DisabledSkills
				if req.EnabledSkills == nil && len(st.EnabledSkills) > 0 {
					st.EnabledSkills = pruneOpposite(st.EnabledSkills, req.DisabledSkills)
				}
			}
			if req.PinnedSkills != nil {
				st.PinnedSkills = req.PinnedSkills
			}
			if req.PluginSkillsMode != nil {
				st.PluginSkillsMode = core.NormalizePluginSkillsMode(*req.PluginSkillsMode)
			}
			if req.SkillModes != nil {
				st.SkillModes = core.NormalizeSkillModesMap(req.SkillModes)
			}
		}); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": t("api.err.save_env_failed", err.Error())}, nil)
			return
		}
		nextState := u.config.State()
		_, skills, sources := core.DiscoverSkillsDetailed(nextState)
		u.slowMu.Lock()
		u.slowCache.skills = skills
		u.slowCache.skillSources = sources
		u.slowMu.Unlock()
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"enabledSkills":    nextState.EnabledSkills,
			"disabledSkills":   nextState.DisabledSkills,
			"pinnedSkills":     nextState.PinnedSkills,
			"pluginSkillsMode": core.NormalizePluginSkillsMode(nextState.PluginSkillsMode),
			"skillModes":       nonNilSkillModes(nextState.SkillModes),
			"skills":           skills,
			"sources":          sources,
			"savedAt":          time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/skills/list":
		u.skillsMu.Lock()
		s = u.config.State()
		primaryDir, skills, sources := core.DiscoverSkillsDetailed(s)
		u.slowMu.Lock()
		u.slowCache.skills = skills
		u.slowCache.skillSources = sources
		u.slowMu.Unlock()
		u.skillsMu.Unlock()
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"primarySkillDir":  primaryDir,
			"enabledSkills":    s.EnabledSkills,
			"disabledSkills":   s.DisabledSkills,
			"pinnedSkills":     s.PinnedSkills,
			"pluginSkillsMode": core.NormalizePluginSkillsMode(s.PluginSkillsMode),
			"skillModes":       nonNilSkillModes(s.SkillModes),
			"skills":           skills,
			"sources":          sources,
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/skills/read":
		target := strings.TrimSpace(r.URL.Query().Get("name"))
		configKey := strings.TrimSpace(r.URL.Query().Get("configKey"))
		if target == "" && configKey == "" {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.missing_skill_name")}, nil)
			return
		}
		_, skills, _ := core.DiscoverSkillsDetailed(s)
		for _, sk := range skills {
			if (configKey != "" && strings.EqualFold(sk.ConfigKey, configKey)) || (configKey == "" && strings.EqualFold(sk.Name, target)) {
				raw, err := os.ReadFile(sk.Path)
				if err != nil {
					core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
					return
				}
				content, truncated := core.TruncateUTF8Bytes(string(raw), 131072)
				core.SendJSON(w, http.StatusOK, map[string]any{
					"ok":        true,
					"skill":     sk,
					"content":   content,
					"truncated": truncated,
				}, nil)
				return
			}
		}
		core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": t("api.err.skill_not_found")}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/skills/open":
		if !s.AllowOpen {
			core.SendJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": t("api.err.open_disabled")}, nil)
			return
		}
		var req struct {
			Name      string `json:"name"`
			ConfigKey string `json:"configKey"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		target := strings.TrimSpace(req.Name)
		configKey := strings.TrimSpace(req.ConfigKey)
		_, skills, _ := core.DiscoverSkillsDetailed(s)
		for _, sk := range skills {
			if (configKey != "" && strings.EqualFold(sk.ConfigKey, configKey)) || (configKey == "" && strings.EqualFold(sk.Name, target)) {
				if err := tools.OpenInOS(sk.Dir); err != nil {
					core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
					return
				}
				core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "dir": sk.Dir}, nil)
				return
			}
		}
		core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": t("api.err.skill_not_found")}, nil)

	// File Transfer & Share Link APIs
	case r.Method == http.MethodGet && p == "/api/ui/admin/files/list":
		rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
		if rawPath == "" {
			items := make([]map[string]any, 0, len(s.AllowedRoots))
			for _, root := range s.AllowedRoots {
				items = append(items, map[string]any{
					"name":  root,
					"path":  root,
					"isDir": true,
					"size":  int64(0),
				})
			}
			core.SendJSON(w, http.StatusOK, map[string]any{
				"ok":           true,
				"path":         "",
				"parent":       "",
				"allowedRoots": s.AllowedRoots,
				"entries":      items,
			}, nil)
			return
		}
		resolved, err := u.config.ResolveAllowedPath(rawPath, true, "read")
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		dirEntries, err := os.ReadDir(resolved)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.read_dir_failed", err.Error())}, nil)
			return
		}
		type fileItem struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			IsDir bool   `json:"isDir"`
			Size  int64  `json:"size"`
			Mtime string `json:"mtime"`
		}
		items := make([]fileItem, 0, len(dirEntries))
		for _, e := range dirEntries {
			if core.IsPrivateRuntimeSegment(e.Name()) {
				continue
			}
			full := filepath.Join(resolved, e.Name())
			info, err := e.Info()
			isDir := e.IsDir()
			var sz int64
			var mt string
			if err == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					if _, allowErr := u.config.ResolveAllowedPath(full, true, "read"); allowErr != nil {
						continue
					}
					if st, stErr := os.Stat(full); stErr == nil {
						info = st
						isDir = st.IsDir()
					}
				}
				sz = info.Size()
				mt = info.ModTime().UTC().Format(time.RFC3339)
			}
			items = append(items, fileItem{
				Name:  e.Name(),
				Path:  full,
				IsDir: isDir,
				Size:  sz,
				Mtime: mt,
			})
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].IsDir != items[j].IsDir {
				return items[i].IsDir
			}
			return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
		})
		parent := filepath.Dir(resolved)
		if parent == resolved {
			parent = ""
		} else if _, pErr := u.config.ResolveAllowedPath(parent, true, "read"); pErr != nil {
			parent = ""
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":           true,
			"path":         resolved,
			"parent":       parent,
			"allowedRoots": s.AllowedRoots,
			"entries":      items,
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/files/upload":
		if !s.AllowWrites {
			core.SendJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": t("api.err.writes_disabled")}, nil)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 256<<20)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.parse_upload_failed", err.Error())}, nil)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		targetDir := strings.TrimSpace(r.FormValue("dir"))
		if targetDir == "" && len(s.AllowedRoots) > 0 {
			targetDir = s.AllowedRoots[0]
		}
		resolvedDir, err := u.config.ResolveAllowedPath(targetDir, true, "write")
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		files := r.MultipartForm.File["file"]
		if len(files) == 0 {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.no_upload_file")}, nil)
			return
		}
		uploaded := make([]map[string]any, 0, len(files))
		for _, hdr := range files {
			base := filepath.Base(strings.ReplaceAll(hdr.Filename, "\\", "/"))
			if base == "" || base == "." || base == ".." {
				continue
			}
			dstPath := filepath.Join(resolvedDir, base)
			if _, err := u.config.ResolveAllowedPath(dstPath, false, "write"); err != nil {
				core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
				return
			}
			src, err := hdr.Open()
			if err != nil {
				core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
				return
			}
			dst, err := os.Create(dstPath)
			if err != nil {
				_ = src.Close()
				core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
				return
			}
			written, copyErr := io.Copy(dst, src)
			_ = src.Close()
			closeErr := dst.Close()
			if copyErr != nil || closeErr != nil {
				if copyErr == nil {
					copyErr = closeErr
				}
				core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": copyErr.Error()}, nil)
				return
			}
			uploaded = append(uploaded, map[string]any{
				"name": base,
				"path": dstPath,
				"size": written,
			})
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"dir":      resolvedDir,
			"uploaded": uploaded,
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/files/download":
		rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
		resolved, err := u.config.ResolveAllowedPath(rawPath, true, "read")
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		f, err := os.Open(resolved)
		if err != nil {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.download_dir_unsupported")}, nil)
			return
		}
		fileName := filepath.Base(resolved)
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
			strings.ReplaceAll(fileName, `"`, `_`), url.PathEscape(fileName)))
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, fileName, info.ModTime(), f)

	case r.Method == http.MethodGet && p == "/api/ui/admin/files/shares":
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"shares": u.shares.List(),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/files/share":
		var req struct {
			Path         string `json:"path"`
			TTLMinutes   int    `json:"ttlMinutes"`
			MaxDownloads int    `json:"maxDownloads"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		share, err := u.shares.CreateDownloadLink(strings.TrimSpace(req.Path), req.TTLMinutes, req.MaxDownloads)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"share":  share,
			"shares": u.shares.List(),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/files/revoke":
		var req struct {
			Token string `json:"token"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		revoked := u.shares.Revoke(strings.TrimSpace(req.Token))
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"revoked": revoked,
			"shares":  u.shares.List(),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/collab":
		var req struct {
			Nodes []core.CollabNode `json:"nodes"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if err := core.SaveCollabNodes(s.ArtifactDir, req.Nodes); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "nodes": req.Nodes}, nil)

	// Upstream Local MCP Aggregation APIs
	case r.Method == http.MethodGet && p == "/api/ui/admin/mcp":
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"configPath": u.upstreams.ConfigPath(),
			"summary":    u.upstreams.Summary(),
			"servers":    u.upstreams.Snapshots(),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/save":
		var req struct {
			PreviousName string                 `json:"previousName"`
			Server       mcpclient.ServerConfig `json:"server"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		snap, err := u.upstreams.UpsertServer(req.Server, req.PreviousName)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"server":  snap,
			"summary": u.upstreams.Summary(),
			"savedAt": time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/delete":
		var req struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if err := u.upstreams.DeleteServer(strings.TrimSpace(req.Name)); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"summary": u.upstreams.Summary(),
			"savedAt": time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/toggle":
		var req struct {
			Name          string    `json:"name"`
			Enabled       *bool     `json:"enabled"`
			DisabledTools *[]string `json:"disabledTools"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		snap, err := u.upstreams.SetServerEnabled(strings.TrimSpace(req.Name), req.Enabled, req.DisabledTools)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"server":  snap,
			"summary": u.upstreams.Summary(),
			"savedAt": time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/batch-toggle":
		var req struct {
			Names   []string `json:"names"`
			Enabled bool     `json:"enabled"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		snaps, err := u.upstreams.BatchSetEnabled(req.Names, req.Enabled)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"servers": snaps,
			"summary": u.upstreams.Summary(),
			"savedAt": time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/reconnect":
		var req struct {
			Name string `json:"name"`
		}
		_ = readJSONBody(r, &req)
		if err := u.upstreams.ReconnectServer(strings.TrimSpace(req.Name)); err != nil {
			core.SendJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"warning": err.Error(),
				"servers": u.upstreams.Snapshots(),
				"summary": u.upstreams.Summary(),
			}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"servers": u.upstreams.Snapshots(),
			"summary": u.upstreams.Summary(),
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/mcp/discover":
		sources := mcpclient.DiscoverLocalMCPConfigs(s.Port, s.ConfiguredRoots()...)
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"sources": sources,
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/test":
		var req struct {
			Server mcpclient.ServerConfig `json:"server"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		res := mcpclient.TestConnection(r.Context(), req.Server)
		core.SendJSON(w, http.StatusOK, res, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/import":
		var req struct {
			JSON      string                   `json:"json"`
			Servers   []mcpclient.ServerConfig `json:"servers"`
			Overwrite bool                     `json:"overwrite"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		list := req.Servers
		if strings.TrimSpace(req.JSON) != "" {
			parsed, err := mcpclient.ParseImportJSON([]byte(req.JSON))
			if err != nil {
				core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
				return
			}
			list = append(list, parsed...)
		}
		imported, err := u.upstreams.ImportServers(list, req.Overwrite)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"imported": imported,
			"servers":  u.upstreams.Snapshots(),
			"summary":  u.upstreams.Summary(),
			"savedAt":  time.Now().Format(time.RFC3339),
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/oauth/start":
		var req struct {
			Name         string `json:"name"`
			ClientID     string `json:"clientId"`
			ClientSecret string `json:"clientSecret"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		callbackURI := buildMCPOAuthCallbackURI(r, s)
		authURL, state, err := u.upstreams.StartOAuthFlow(
			r.Context(),
			strings.TrimSpace(req.Name),
			callbackURI,
			strings.TrimSpace(req.ClientID),
			strings.TrimSpace(req.ClientSecret),
		)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{
				"ok":            false,
				"error":         err.Error(),
				"needsClientId": strings.Contains(err.Error(), "Client ID"),
			}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"authUrl":     authURL,
			"state":       state,
			"callbackUri": callbackURI,
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mcp/oauth/disconnect":
		var req struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(r, &req); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		snap, err := u.upstreams.DisconnectOAuth(r.Context(), strings.TrimSpace(req.Name))
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if u.onToolsChanged != nil {
			u.onToolsChanged()
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"server":  snap,
			"servers": u.upstreams.Snapshots(),
			"summary": u.upstreams.Summary(),
		}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/browse-dirs":
		rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
		drives := core.DetectLocalDrives()
		home, _ := os.UserHomeDir()
		if rawPath == "" {
			items := make([]map[string]any, 0, len(drives)+2)
			for _, d := range drives {
				items = append(items, map[string]any{"name": d, "path": d, "kind": "drive"})
			}
			core.SendJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"path":    "",
				"parent":  "",
				"home":    home,
				"cwd":     s.Cwd,
				"drives":  drives,
				"entries": items,
			}, nil)
			return
		}
		expanded := core.ExpandHome(rawPath)
		if runtime.GOOS == "windows" && len(expanded) == 2 && expanded[1] == ':' {
			expanded += `\`
		}
		abs, err := filepath.Abs(expanded)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		dirEntries, err := os.ReadDir(abs)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.read_dir_failed", err.Error())}, nil)
			return
		}
		items := make([]map[string]any, 0, len(dirEntries))
		for _, e := range dirEntries {
			if !e.IsDir() {
				continue
			}
			items = append(items, map[string]any{
				"name": e.Name(),
				"path": filepath.Join(abs, e.Name()),
				"kind": "dir",
			})
		}
		sort.Slice(items, func(i, j int) bool {
			return strings.ToLower(items[i]["name"].(string)) < strings.ToLower(items[j]["name"].(string))
		})
		parent := filepath.Dir(abs)
		if parent == abs {
			parent = "" // at drive/filesystem root; go back to drives list
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"path":    abs,
			"parent":  parent,
			"home":    home,
			"cwd":     s.Cwd,
			"drives":  drives,
			"entries": items,
		}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/mkdir":
		var body struct {
			Path string `json:"path"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		target := strings.TrimSpace(body.Path)
		if target == "" {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.dir_path_empty")}, nil)
			return
		}
		abs, err := filepath.Abs(core.ExpandHome(target))
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "path": abs}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/open-path":
		if !s.AllowOpen {
			core.SendJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": t("api.err.open_disabled")}, nil)
			return
		}
		var body struct {
			Path string `json:"path"`
		}
		if err := readJSONBody(r, &body); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		target := strings.TrimSpace(body.Path)
		if target == "" {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.path_empty")}, nil)
			return
		}
		if _, err := os.Stat(target); err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.path_not_found", target)}, nil)
			return
		}
		if err := tools.OpenInOS(target); err != nil {
			core.SendJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true}, nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/update-check":
		core.SendJSON(w, http.StatusOK, core.CheckSelfUpdate(r.Context()), nil)

	case r.Method == http.MethodGet && p == "/api/ui/admin/update/status":
		core.SendJSON(w, http.StatusOK, core.GetSelfUpdateStatus(), nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/update/apply":
		var body struct {
			DownloadURL string `json:"downloadUrl"`
			ChecksumURL string `json:"checksumUrl"`
			AssetName   string `json:"assetName"`
			Restart     *bool  `json:"restart"`
		}
		_ = readJSONBody(r, &body)
		restartAfter := true
		if body.Restart != nil {
			restartAfter = *body.Restart
		}
		st, err := core.StartSelfUpdateAsync(body.DownloadURL, body.ChecksumURL, body.AssetName, restartAfter)
		if err != nil {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/restart":
		if !core.TriggerRestart() {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.restart_unsupported")}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "restarting": true}, nil)

	case r.Method == http.MethodPost && p == "/api/ui/admin/shutdown":
		if !core.TriggerShutdown() {
			core.SendJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": t("api.err.shutdown_unsupported")}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "shuttingDown": true}, nil)

	default:
		core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Unknown UI API endpoint: " + p}, nil)
	}
}

func buildMCPOAuthCallbackURI(r *http.Request, s core.ConfigState) string {
	proto := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		proto = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = fmt.Sprintf("127.0.0.1:%d", s.Port)
	}
	basePath := core.RequestBasePath(r)
	return proto + "://" + host + basePath + "/api/oauth/mcp/callback"
}

func renderMCPOAuthCallbackHTML(serverName string, toolCount int, err error) string {
	safeName := html.EscapeString(serverName)
	if safeName == "" {
		safeName = "MCP"
	}
	payload := map[string]any{
		"type":   "lmcp_mcp_oauth_done",
		"ok":     err == nil,
		"server": serverName,
	}
	if err != nil {
		payload["error"] = err.Error()
	}
	jsBytes, _ := json.Marshal(payload)

	if err != nil {
		safeErr := html.EscapeString(err.Error())
		return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OAuth 授权失败</title></head>` +
			`<body style="font-family:system-ui,-apple-system,sans-serif;background:#0f172a;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:20px;box-sizing:border-box">` +
			`<div style="max-width:460px;width:100%;background:#1e293b;border:1px solid rgba(239,68,68,0.4);border-radius:12px;padding:28px;text-align:center;box-shadow:0 12px 32px rgba(0,0,0,0.35)">` +
			`<div style="font-size:36px;margin-bottom:12px">⚠️</div>` +
			`<h2 style="margin:0 0 10px;font-size:18px;color:#fca5a5">` + safeName + ` OAuth 授权未完成</h2>` +
			`<p style="margin:0 0 20px;font-size:13.5px;color:#cbd5e1;line-height:1.55;word-break:break-word">` + safeErr + `</p>` +
			`<button onclick="window.close()" style="background:#334155;color:#f8fafc;border:1px solid #475569;border-radius:8px;padding:8px 18px;font-size:13.5px;cursor:pointer">关闭窗口返回管理台</button>` +
			`</div><script>try{if(window.opener){window.opener.postMessage(` + string(jsBytes) + `,'*');}}catch(_){}</script></body></html>`
	}

	return fmt.Sprintf(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OAuth 授权成功</title></head>`+
		`<body style="font-family:system-ui,-apple-system,sans-serif;background:#0f172a;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:20px;box-sizing:border-box">`+
		`<div style="max-width:460px;width:100%%;background:#1e293b;border:1px solid rgba(34,197,94,0.4);border-radius:12px;padding:28px;text-align:center;box-shadow:0 12px 32px rgba(0,0,0,0.35)">`+
		`<div style="font-size:36px;margin-bottom:12px">✅</div>`+
		`<h2 style="margin:0 0 10px;font-size:18px;color:#86efac">%s OAuth 授权成功</h2>`+
		`<p style="margin:0 0 20px;font-size:13.5px;color:#cbd5e1;line-height:1.55">已自动重连并同步 <strong>%d</strong> 个工具，独立凭证已安全持久保存，后续将自动静默刷新续期。</p>`+
		`<button onclick="window.close()" style="background:#2563eb;color:#fff;border:0;border-radius:8px;padding:8px 18px;font-size:13.5px;cursor:pointer">关闭窗口返回管理台</button>`+
		`</div><script>try{if(window.opener){window.opener.postMessage(%s,'*');}}catch(_){}setTimeout(function(){try{window.close();}catch(_){}},1200);</script></body></html>`,
		safeName, toolCount, string(jsBytes))
}

func nonNilSkillModes(m map[string]string) map[string]string {
	if len(m) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

