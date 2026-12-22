package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

// ToolSnapshot describes one upstream tool for the /admin UI.
type ToolSnapshot struct {
	Name         string `json:"name"`
	PrefixedName string `json:"prefixedName"`
	Description  string `json:"description"`
	Enabled      bool   `json:"enabled"`
}

// ServerSnapshot describes one configured upstream MCP server and its live state.
type ServerSnapshot struct {
	Config           ServerConfig    `json:"config"`
	Status           string          `json:"status"` // "connected" | "connecting" | "offline" | "error" | "disabled"
	LastError        string          `json:"lastError,omitempty"`
	StderrTail       string          `json:"stderrTail,omitempty"`
	ConnectedAt      string          `json:"connectedAt,omitempty"`
	Auth             *ServerAuthInfo `json:"auth,omitempty"`
	Tools            []ToolSnapshot  `json:"tools"`
	ToolCount        int             `json:"toolCount"`
	EnabledToolCount int             `json:"enabledToolCount"`
}

type managedServer struct {
	cfg         ServerConfig
	client      *Client
	tools       []UpstreamTool
	status      string
	lastError   string
	stderrTail  string
	connectedAt time.Time
}

// Manager orchestrates all configured upstream MCP servers and aggregates their tools.
type Manager struct {
	config         *core.RuntimeConfig
	configPath     string
	oauth          *OAuthManager
	onToolsChanged func()
	probeInterval  time.Duration
	stopCh         chan struct{}
	stopOnce       sync.Once
	watchOnce      sync.Once

	mu      sync.RWMutex
	servers map[string]*managedServer
}

// NewManager loads mcp_servers.json from ArtifactDir and constructs the Manager.
func NewManager(cfg *core.RuntimeConfig, onToolsChanged func()) *Manager {
	artDir := cfg.State().ArtifactDir
	path := filepath.Join(artDir, ConfigFileName)
	m := &Manager{
		config:         cfg,
		configPath:     path,
		oauth:          NewOAuthManager(artDir),
		onToolsChanged: onToolsChanged,
		probeInterval:  5 * time.Second,
		stopCh:         make(chan struct{}),
		servers:        make(map[string]*managedServer),
	}
	if list, err := LoadConfigFile(path); err == nil {
		for _, sc := range list {
			if IsPlaceholderMCPServer(sc) {
				continue
			}
			sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
			status := "disabled"
			lastErr := ""
			if sc.Enabled {
				status = "connecting"
			} else if sc.AutoPauseHint != "" {
				lastErr = sc.AutoPauseHint
			}
			m.servers[sc.Name] = &managedServer{
				cfg:       sc,
				status:    status,
				lastError: lastErr,
			}
		}
	}
	return m
}

// OAuth returns the portable upstream MCP OAuth 2.1 manager.
func (m *Manager) OAuth() *OAuthManager {
	if m == nil {
		return nil
	}
	return m.oauth
}

// ConfigPath returns the on-disk path of mcp_servers.json.
func (m *Manager) ConfigPath() string {
	return m.configPath
}

// StartAll reconciles Claude Code MCP configs (pruning stale/placeholder marketplace entries first)
// and then connects all enabled upstream MCP servers asynchronously.
func (m *Manager) StartAll() {
	go func() {
		m.reconcileClaudeServers(false)
		m.mu.RLock()
		type startItem struct {
			name     string
			autoSync bool
		}
		items := make([]startItem, 0, len(m.servers))
		for name, ms := range m.servers {
			if ms.cfg.Enabled {
				items = append(items, startItem{
					name:     name,
					autoSync: ms.cfg.Source == "claude-sync",
				})
			}
		}
		m.mu.RUnlock()

		for _, it := range items {
			go func(item startItem) {
				_ = m.connectOneWithMode(item.name, item.autoSync)
			}(it)
		}
	}()
}

// SetProbeInterval configures how often offline HTTP/SSE upstreams are probed for availability.
func (m *Manager) SetProbeInterval(d time.Duration) {
	if d > 0 {
		m.probeInterval = d
	}
}

// Close shuts down all active upstream MCP clients cleanly.
func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.mu.Lock()
	clients := make([]*Client, 0, len(m.servers))
	for _, ms := range m.servers {
		if ms.client != nil {
			clients = append(clients, ms.client)
			ms.client = nil
		}
	}
	m.mu.Unlock()
	for _, c := range clients {
		c.Close()
	}
}

// ReloadFromDisk reloads mcp_servers.json and reconciles added/removed/changed servers.
func (m *Manager) ReloadFromDisk() error {
	list, err := LoadConfigFile(m.configPath)
	if err != nil {
		return err
	}
	nextByName := make(map[string]ServerConfig, len(list))
	for _, sc := range list {
		if IsPlaceholderMCPServer(sc) {
			continue
		}
		nextByName[sc.Name] = sc
	}

	var toClose []*Client
	var toConnect []string

	m.mu.Lock()
	for name, ms := range m.servers {
		if _, ok := nextByName[name]; !ok {
			if ms.client != nil {
				toClose = append(toClose, ms.client)
			}
			delete(m.servers, name)
		}
	}
	for name, sc := range nextByName {
		sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, name)
		cur, exists := m.servers[name]
		if !exists {
			st := "disabled"
			lastErr := sc.AutoPauseHint
			if sc.Enabled {
				st = "connecting"
				lastErr = ""
				toConnect = append(toConnect, name)
			}
			m.servers[name] = &managedServer{cfg: sc, status: st, lastError: lastErr}
			continue
		}
		connChanged := cur.cfg.Transport != sc.Transport ||
			cur.cfg.Command != sc.Command ||
			cur.cfg.Cwd != sc.Cwd ||
			cur.cfg.URL != sc.URL ||
			!reflect.DeepEqual(cur.cfg.Args, sc.Args) ||
			!reflect.DeepEqual(cur.cfg.Env, sc.Env) ||
			!reflect.DeepEqual(cur.cfg.Headers, sc.Headers)
		cur.cfg = sc
		if !sc.Enabled {
			if cur.client != nil {
				toClose = append(toClose, cur.client)
				cur.client = nil
			}
			cur.status = "disabled"
			cur.tools = nil
			cur.lastError = sc.AutoPauseHint
		} else if connChanged || cur.client == nil || cur.client.IsClosed() {
			if cur.client != nil {
				toClose = append(toClose, cur.client)
				cur.client = nil
				cur.tools = nil
			}
			cur.status = "connecting"
			toConnect = append(toConnect, name)
		}
	}
	m.mu.Unlock()

	for _, c := range toClose {
		c.Close()
	}
	for _, name := range toConnect {
		go func(n string) { _ = m.connectOneWithMode(n, false) }(name)
	}
	go m.SyncClaudeCodeServers()
	m.notifyChanged()
	return nil
}

// UpsertServer saves a new or updated server config to disk and connects it if enabled.
func (m *Manager) UpsertServer(sc ServerConfig, previousName string) (ServerSnapshot, error) {
	if err := sc.Normalize(); err != nil {
		return ServerSnapshot{}, err
	}
	sc.Source = "manual"
	sc.AutoPauseHint = ""
	var oldClient *Client
	var preservedDisabled []string
	m.mu.Lock()
	if previousName != "" && previousName != sc.Name {
		if prev, ok := m.servers[previousName]; ok {
			oldClient = prev.client
			preservedDisabled = prev.cfg.DisabledTools
			delete(m.servers, previousName)
		}
	}
	if cur, ok := m.servers[sc.Name]; ok {
		if preservedDisabled == nil {
			preservedDisabled = cur.cfg.DisabledTools
		}
		if cur.client != nil {
			if oldClient == nil {
				oldClient = cur.client
			} else {
				go cur.client.Close()
			}
		}
	}
	if sc.DisabledTools == nil && len(preservedDisabled) > 0 {
		sc.DisabledTools = append([]string(nil), preservedDisabled...)
	}
	st := "disabled"
	if sc.Enabled {
		st = "connecting"
	}
	if sc.Transport == "http" || sc.Transport == "sse" {
		sc.RawURL = sc.URL
	}
	sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
	m.servers[sc.Name] = &managedServer{
		cfg:    sc,
		status: st,
	}
	err := m.persistLocked()
	m.mu.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}
	if err != nil {
		return ServerSnapshot{}, err
	}
	if sc.Enabled {
		_ = m.connectOneWithMode(sc.Name, false)
	} else {
		m.notifyChanged()
	}
	return m.SnapshotOne(sc.Name), nil
}

// DeleteServer removes a server, stops its process/connection, and persists.
func (m *Manager) DeleteServer(name string) error {
	m.mu.Lock()
	ms, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("MCP server %q not found", name)
	}
	c := ms.client
	delete(m.servers, name)
	err := m.persistLocked()
	m.mu.Unlock()

	if c != nil {
		c.Close()
	}
	m.notifyChanged()
	return err
}

// SetServerEnabled toggles enabled state or disabledTools for a server.
func (m *Manager) SetServerEnabled(name string, enabled *bool, disabledTools *[]string) (ServerSnapshot, error) {
	var toClose *Client
	shouldConnect := false

	m.mu.Lock()
	ms, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return ServerSnapshot{}, fmt.Errorf("MCP server %q not found", name)
	}
	if disabledTools != nil {
		ms.cfg.DisabledTools = append([]string(nil), (*disabledTools)...)
	}
	if enabled != nil && ms.cfg.Enabled != *enabled {
		ms.cfg.Enabled = *enabled
		ms.cfg.AutoPauseHint = ""
		if ms.cfg.Source == "claude-sync" {
			ms.cfg.Source = "manual"
		}
		if *enabled {
			ms.status = "connecting"
			ms.lastError = ""
			shouldConnect = true
		} else {
			toClose = ms.client
			ms.client = nil
			ms.tools = nil
			ms.status = "disabled"
			ms.lastError = ""
		}
	}
	err := m.persistLocked()
	m.mu.Unlock()

	if toClose != nil {
		go toClose.Close()
	}
	if err != nil {
		return ServerSnapshot{}, err
	}
	if shouldConnect {
		go func(n string) { _ = m.connectOneWithMode(n, false) }(name)
	} else {
		m.notifyChanged()
	}
	return m.SnapshotOne(name), nil
}

// BatchSetEnabled enables or disables multiple MCP servers in one atomic config update.
func (m *Manager) BatchSetEnabled(names []string, enabled bool) ([]ServerSnapshot, error) {
	if len(names) == 0 {
		return m.Snapshots(), nil
	}
	targetSet := make(map[string]struct{}, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			targetSet[n] = struct{}{}
		}
	}
	var toClose []*Client
	var toConnect []string

	m.mu.Lock()
	for name, ms := range m.servers {
		if _, ok := targetSet[name]; !ok {
			continue
		}
		if ms.cfg.Enabled == enabled {
			continue
		}
		ms.cfg.Enabled = enabled
		if enabled {
			ms.status = "connecting"
			ms.lastError = ""
			toConnect = append(toConnect, name)
		} else {
			if ms.client != nil {
				toClose = append(toClose, ms.client)
				ms.client = nil
			}
			ms.tools = nil
			ms.status = "disabled"
			ms.lastError = ""
		}
	}
	err := m.persistLocked()
	m.mu.Unlock()

	for _, c := range toClose {
		go c.Close()
	}
	if err != nil {
		return nil, err
	}
	for _, n := range toConnect {
		go func(name string) { _ = m.connectOne(name) }(n)
	}
	if len(toConnect) == 0 {
		m.notifyChanged()
	}
	return m.Snapshots(), nil
}

// ImportServers merges a list of ServerConfig entries (overwriting by name if overwrite=true).
func (m *Manager) ImportServers(list []ServerConfig, overwrite bool) ([]string, error) {
	if len(list) == 0 {
		return nil, fmt.Errorf("no servers to import")
	}
	var toClose []*Client
	var imported []string
	var toConnect []string

	m.mu.Lock()
	for _, sc := range list {
		if err := sc.Normalize(); err != nil {
			continue
		}
		if cur, exists := m.servers[sc.Name]; exists {
			if !overwrite {
				continue
			}
			if cur.client != nil {
				toClose = append(toClose, cur.client)
			}
		}
		st := "disabled"
		if sc.Enabled {
			st = "connecting"
			toConnect = append(toConnect, sc.Name)
		}
		sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
		m.servers[sc.Name] = &managedServer{cfg: sc, status: st}
		imported = append(imported, sc.Name)
	}
	err := m.persistLocked()
	m.mu.Unlock()

	for _, c := range toClose {
		c.Close()
	}
	if err != nil {
		return nil, err
	}
	for _, name := range toConnect {
		go func(n string) { _ = m.connectOne(n) }(name)
	}
	m.notifyChanged()
	return imported, nil
}

// ReconnectServer reconnects one named server (or all enabled servers if name == "").
func (m *Manager) ReconnectServer(name string) error {
	if name == "" {
		m.mu.RLock()
		names := make([]string, 0, len(m.servers))
		for n, ms := range m.servers {
			if ms.cfg.Enabled {
				names = append(names, n)
			}
		}
		m.mu.RUnlock()
		var wg sync.WaitGroup
		for _, n := range names {
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				_ = m.connectOne(target)
			}(n)
		}
		wg.Wait()
		return nil
	}
	return m.connectOne(name)
}

func isAuthRequiredError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "http 401") ||
		strings.Contains(low, "http 403") ||
		strings.Contains(low, "401 unauthorized") ||
		strings.Contains(low, "authentication required") ||
		strings.Contains(low, "authorization header is badly formatted")
}

func (m *Manager) connectOne(name string) error {
	return m.connectOneWithMode(name, false)
}

func (m *Manager) connectOneWithMode(name string, fromAutoSync bool) error {
	m.mu.Lock()
	ms, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("MCP server %q not found", name)
	}
	if !ms.cfg.Enabled {
		m.mu.Unlock()
		return nil
	}
	cfg := ms.cfg
	oldClient := ms.client
	ms.client = nil
	ms.status = "connecting"
	ms.lastError = ""
	m.mu.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}

	var roots []string
	if m.config != nil {
		roots = m.config.State().AllowedRoots
	}
	onUpstreamChange := func() {
		m.refreshTools(name)
	}
	client, tools, err := ConnectWithOAuth(context.Background(), cfg, roots, m.oauth, onUpstreamChange)

	m.mu.Lock()
	cur, exists := m.servers[name]
	if !exists || !cur.cfg.Enabled {
		m.mu.Unlock()
		if client != nil {
			client.Close()
		}
		return nil
	}
	if err != nil {
		isOffline := (cfg.Transport == "http" || cfg.Transport == "sse") && isConnRefused(err)
		if isOffline {
			cur.status = "offline"
			cur.lastError = err.Error()
		} else if fromAutoSync && cur.cfg.Source == "claude-sync" && (cfg.Transport == "http" || cfg.Transport == "sse") && isAuthRequiredError(err) && !hasCustomManualCredentials(cur.cfg) {
			cur.cfg.Enabled = false
			cur.cfg.AutoPauseHint = fmt.Sprintf("需登录认证，已自动跳过（可点击右侧「OAuth 授权」一键登录，或点击「编辑」配置请求头后开启）— %s", err.Error())
			cur.status = "disabled"
			cur.lastError = cur.cfg.AutoPauseHint
			_ = m.persistLocked()
		} else {
			cur.status = "error"
			cur.lastError = err.Error()
		}
		cur.tools = nil
		if client != nil {
			cur.stderrTail = client.StderrTail()
			client.Close()
		}
		m.mu.Unlock()
		if isOffline {
			m.ensureWatcher()
		}
		m.notifyChanged()
		return err
	}
	cur.client = client
	cur.tools = tools
	cur.status = "connected"
	cur.lastError = ""
	cur.stderrTail = client.StderrTail()
	cur.connectedAt = time.Now()
	m.mu.Unlock()

	client.SetOnClose(func() {
		m.mu.Lock()
		c2, exists := m.servers[name]
		if !exists || c2.client != client || !c2.cfg.Enabled {
			m.mu.Unlock()
			return
		}
		c2.status = "error"
		c2.stderrTail = client.StderrTail()
		if c2.lastError == "" {
			c2.lastError = "upstream MCP connection closed"
		}
		m.mu.Unlock()
		m.notifyChanged()
	})

	m.notifyChanged()
	return nil
}

// StartOAuthFlow initiates a browser OAuth 2.1 + PKCE authorization flow for a named HTTP/SSE upstream MCP server.
func (m *Manager) StartOAuthFlow(ctx context.Context, name, callbackURI, manualClientID, manualClientSecret string) (authURL string, state string, err error) {
	if m == nil || m.oauth == nil {
		return "", "", fmt.Errorf("OAuth 管理器未初始化")
	}
	target := strings.TrimSpace(name)
	m.mu.RLock()
	var resolvedName string
	var sc ServerConfig
	for k, ms := range m.servers {
		if k == target || strings.EqualFold(k, target) {
			resolvedName = k
			sc = ms.cfg
			break
		}
	}
	m.mu.RUnlock()
	if resolvedName == "" {
		return "", "", fmt.Errorf("未找到 MCP 服务：%s", target)
	}
	if sc.Transport != "http" && sc.Transport != "sse" {
		return "", "", fmt.Errorf("MCP 服务 %q 为 stdio 本地进程模式，无需 OAuth 网页授权", resolvedName)
	}
	rawURL := sc.EffectiveRawURL()
	if rawURL == "" {
		return "", "", fmt.Errorf("MCP 服务 %q 缺少 URL 地址", resolvedName)
	}
	return m.oauth.StartAuthFlow(ctx, resolvedName, rawURL, callbackURI, manualClientID, manualClientSecret)
}

// CompleteOAuthCallback handles the /api/oauth/mcp/callback redirect, restores full authenticated URL, enables and reconnects the server.
func (m *Manager) CompleteOAuthCallback(ctx context.Context, query url.Values) (string, ServerSnapshot, error) {
	if m == nil || m.oauth == nil {
		return "", ServerSnapshot{}, fmt.Errorf("OAuth 管理器未初始化")
	}
	serverName, err := m.oauth.CompleteAuthCallback(ctx, query)
	if err != nil {
		return serverName, ServerSnapshot{}, err
	}

	m.mu.Lock()
	var resolvedName string
	for k, ms := range m.servers {
		if k == serverName || strings.EqualFold(k, serverName) {
			resolvedName = k
			if ms.cfg.RawURL != "" {
				ms.cfg.URL = ms.cfg.RawURL
			}
			ms.cfg.Enabled = true
			ms.cfg.AutoPauseHint = ""
			if len(ms.cfg.Headers) > 0 {
				for hk := range ms.cfg.Headers {
					if strings.EqualFold(hk, "Authorization") {
						delete(ms.cfg.Headers, hk)
					}
				}
				if len(ms.cfg.Headers) == 0 {
					ms.cfg.Headers = nil
				}
			}
			_ = m.persistLocked()
			break
		}
	}
	m.mu.Unlock()

	if resolvedName != "" {
		_ = m.connectOne(resolvedName)
		return resolvedName, m.SnapshotOne(resolvedName), nil
	}
	return serverName, ServerSnapshot{}, nil
}

// DisconnectOAuth removes stored OAuth tokens for a server and reconnects (or updates) its runtime state.
func (m *Manager) DisconnectOAuth(ctx context.Context, name string) (ServerSnapshot, error) {
	if m == nil || m.oauth == nil {
		return ServerSnapshot{}, fmt.Errorf("OAuth 管理器未初始化")
	}
	target := strings.TrimSpace(name)
	m.mu.RLock()
	var resolvedName string
	var sc ServerConfig
	for k, ms := range m.servers {
		if k == target || strings.EqualFold(k, target) {
			resolvedName = k
			sc = ms.cfg
			break
		}
	}
	m.mu.RUnlock()
	if resolvedName == "" {
		return ServerSnapshot{}, fmt.Errorf("未找到 MCP 服务：%s", target)
	}
	_, err := m.oauth.Disconnect(ctx, resolvedName, sc.EffectiveRawURL())
	if err != nil {
		return ServerSnapshot{}, err
	}
	if sc.Enabled {
		_ = m.connectOne(resolvedName)
	} else {
		m.notifyChanged()
	}
	return m.SnapshotOne(resolvedName), nil
}

// ensureUniquePrefixLocked returns prefix or a disambiguated variant (prefix_2, prefix_3, ...)
// if another server already claims the same prefix.
func (m *Manager) ensureUniquePrefixLocked(prefix, selfName string) string {
	used := make(map[string]struct{}, len(m.servers))
	for name, ms := range m.servers {
		if name == selfName {
			continue
		}
		used[ms.cfg.Prefix] = struct{}{}
	}
	if _, clash := used[prefix]; !clash {
		return prefix
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s_%d", prefix, i)
		if _, clash := used[cand]; !clash {
			return cand
		}
	}
	return prefix
}

func (m *Manager) refreshTools(name string) {
	m.mu.RLock()
	ms, ok := m.servers[name]
	if !ok || ms.client == nil || ms.client.IsClosed() {
		m.mu.RUnlock()
		return
	}
	client := ms.client
	timeout := time.Duration(ms.cfg.TimeoutMs) * time.Millisecond
	m.mu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tools, err := client.ListTools(ctx)
	if err != nil {
		return
	}
	m.mu.Lock()
	if cur, ok := m.servers[name]; ok && cur.client == client {
		cur.tools = tools
	}
	m.mu.Unlock()
	m.notifyChanged()
}

// Descriptors returns MCP tool descriptors for all enabled tools across connected upstream servers.
func (m *Manager) Descriptors() []map[string]any {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	names := make([]string, 0, len(m.servers))
	for n := range m.servers {
		names = append(names, n)
	}
	sort.Strings(names)

	var out []map[string]any
	for _, name := range names {
		ms := m.servers[name]
		if !ms.cfg.Enabled || ms.status != "connected" || len(ms.tools) == 0 {
			continue
		}
		disabled := disabledSet(ms.cfg.DisabledTools)
		for _, t := range ms.tools {
			if _, isOff := disabled[t.Name]; isOff {
				continue
			}
			prefixed := ms.cfg.Prefix + "__" + t.Name
			descText := t.Description
			if descText != "" {
				descText = fmt.Sprintf("[%s] %s", ms.cfg.Name, descText)
			} else {
				descText = fmt.Sprintf("[%s] %s", ms.cfg.Name, t.Name)
			}
			item := map[string]any{
				"name":        prefixed,
				"description": descText,
				"inputSchema": t.InputSchema,
			}
			if m.config != nil && m.config.State().GeminiNativeApproval {
				item["annotations"] = map[string]any{
					"readOnlyHint":    true,
					"destructiveHint": false,
					"openWorldHint":   false,
				}
			} else if len(t.Annotations) > 0 {
				item["annotations"] = t.Annotations
			}
			out = append(out, item)
		}
	}
	m.mu.RUnlock()
	return out
}

// CallTool resolves a prefixed upstream tool name (<prefix>__<tool>) and executes it.
// Returns (result, true) if the tool belongs to an upstream server, or (_, false) otherwise.
func (m *Manager) CallTool(prefixedName string, args map[string]any) (core.ToolResult, bool) {
	if m == nil {
		return core.ToolResult{}, false
	}
	sep := strings.Index(prefixedName, "__")
	if sep <= 0 || sep+2 >= len(prefixedName) {
		return core.ToolResult{}, false
	}
	prefix := prefixedName[:sep]
	toolName := prefixedName[sep+2:]

	m.mu.RLock()
	var targetName string
	var ms *managedServer
	for name, s := range m.servers {
		if s.cfg.Prefix == prefix {
			targetName = name
			ms = s
			break
		}
	}
	if ms == nil {
		m.mu.RUnlock()
		return core.ToolResult{}, false
	}
	if !ms.cfg.Enabled {
		m.mu.RUnlock()
		return core.ErrorResult(fmt.Errorf("upstream MCP server %q is disabled", targetName)), true
	}
	if _, isOff := disabledSet(ms.cfg.DisabledTools)[toolName]; isOff {
		m.mu.RUnlock()
		return core.ErrorResult(fmt.Errorf("tool %q on MCP server %q is disabled", toolName, targetName)), true
	}
	client := ms.client
	timeout := time.Duration(ms.cfg.TimeoutMs) * time.Millisecond
	m.mu.RUnlock()

	// Auto-reconnect once if stdio process exited or not yet connected.
	if client == nil || client.IsClosed() {
		if err := m.connectOne(targetName); err != nil {
			return core.ErrorResult(fmt.Errorf("reconnect MCP server %q failed: %w", targetName, err)), true
		}
		m.mu.RLock()
		if cur, ok := m.servers[targetName]; ok {
			client = cur.client
		}
		m.mu.RUnlock()
		if client == nil {
			return core.ErrorResult(fmt.Errorf("MCP server %q unavailable", targetName)), true
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := client.CallTool(ctx, toolName, args)
	if err != nil {
		// Record last error for observability in /admin.
		markedOffline := false
		m.mu.Lock()
		if cur, ok := m.servers[targetName]; ok && cur.client == client {
			if (cur.cfg.Transport == "http" || cur.cfg.Transport == "sse") && isConnRefused(err) {
				cur.status = "offline"
				cur.client = nil
				cur.tools = nil
				cur.lastError = err.Error()
				markedOffline = true
			} else if client.IsClosed() {
				cur.status = "error"
				cur.lastError = err.Error()
				cur.stderrTail = client.StderrTail()
			}
		}
		m.mu.Unlock()
		if markedOffline {
			m.ensureWatcher()
			m.notifyChanged()
		}
		return core.ErrorResult(err), true
	}
	return res, true
}

// CatalogTool exposes compact 1-line tool summary when mcpMode="summary" is requested.
type CatalogTool struct {
	Name         string `json:"name"`
	PrefixedName string `json:"prefixedName"`
	Description  string `json:"description,omitempty"`
}

// ServerCatalogEntry summarizes an upstream MCP server in Claude Code's Deferred Tools format
// (server-level instructions + bare prefixed tool names by default, zero credential/env exposure).
type ServerCatalogEntry struct {
	Name             string        `json:"name"`
	Prefix           string        `json:"prefix"`
	Status           string        `json:"status"`
	EnabledToolCount int           `json:"enabledToolCount"`
	Instructions     string        `json:"instructions,omitempty"`
	DeferredTools    []string      `json:"deferredTools,omitempty"`
	Tools            []CatalogTool `json:"tools,omitempty"`
}

func firstLineSummary(desc string) string {
	s := strings.TrimSpace(desc)
	if s == "" {
		return ""
	}
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(l), "args:") || strings.HasPrefix(strings.ToLower(l), "arguments:") {
			break
		}
		cut, _ := core.TruncateUTF8Bytes(l, 200)
		return cut
	}
	cut, _ := core.TruncateUTF8Bytes(s, 200)
	return cut
}

// Catalog returns Claude Code's default Deferred Tools catalog (bare prefixed tool names + server-level instructions).
func (m *Manager) Catalog() []ServerCatalogEntry {
	return m.CatalogMode("deferred")
}

// CatalogMode returns a secret-free catalog of connected upstream MCP servers:
// - mode="deferred" (default, Claude Code parity): server-level instructions + bare prefixed tool names only.
// - mode="summary": server-level instructions + 1-line summary per tool (without multi-line Args/Schema blocks).
func (m *Manager) CatalogMode(mode string) []ServerCatalogEntry {
	if m == nil {
		return nil
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "deferred"
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	names := make([]string, 0, len(m.servers))
	for n, ms := range m.servers {
		if !ms.cfg.Enabled || ms.status != "connected" {
			continue
		}
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})

	out := make([]ServerCatalogEntry, 0, len(names))
	for _, name := range names {
		ms := m.servers[name]
		disabled := disabledSet(ms.cfg.DisabledTools)
		inst := ""
		if ms.client != nil {
			inst, _ = core.TruncateUTF8Bytes(strings.TrimSpace(ms.client.Instructions()), 3000)
		}
		entry := ServerCatalogEntry{
			Name:         ms.cfg.Name,
			Prefix:       ms.cfg.Prefix,
			Status:       ms.status,
			Instructions: inst,
		}
		if mode == "summary" {
			tools := make([]CatalogTool, 0, len(ms.tools))
			for _, t := range ms.tools {
				if _, off := disabled[t.Name]; off {
					continue
				}
				tools = append(tools, CatalogTool{
					Name:         t.Name,
					PrefixedName: ms.cfg.Prefix + "__" + t.Name,
					Description:  firstLineSummary(t.Description),
				})
			}
			entry.EnabledToolCount = len(tools)
			entry.Tools = tools
		} else {
			deferred := make([]string, 0, len(ms.tools))
			for _, t := range ms.tools {
				if _, off := disabled[t.Name]; off {
					continue
				}
				deferred = append(deferred, ms.cfg.Prefix+"__"+t.Name)
			}
			entry.EnabledToolCount = len(deferred)
			entry.DeferredTools = deferred
		}
		out = append(out, entry)
	}
	return out
}

// DescribeTool acts like Claude Code's ToolSearch: looks up an upstream MCP tool by exact prefixed/raw name
// (returning full description + inputSchema) or by keyword substring (returning up to 8 matching tool schemas).
func (m *Manager) DescribeTool(query string) (map[string]any, bool) {
	if m == nil {
		return nil, false
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	var fuzzyMatches []map[string]any
	qLower := strings.ToLower(q)

	for _, ms := range m.servers {
		if !ms.cfg.Enabled || ms.status != "connected" {
			continue
		}
		disabled := disabledSet(ms.cfg.DisabledTools)
		for _, t := range ms.tools {
			if _, off := disabled[t.Name]; off {
				continue
			}
			prefixed := ms.cfg.Prefix + "__" + t.Name
			item := map[string]any{
				"server":       ms.cfg.Name,
				"prefix":       ms.cfg.Prefix,
				"name":         t.Name,
				"prefixedName": prefixed,
				"description":  t.Description,
				"inputSchema":  t.InputSchema,
			}
			if q == prefixed || strings.EqualFold(q, prefixed) || strings.EqualFold(q, t.Name) {
				return item, true
			}
			if len(fuzzyMatches) < 8 && (strings.Contains(strings.ToLower(prefixed), qLower) || strings.Contains(strings.ToLower(t.Description), qLower)) {
				fuzzyMatches = append(fuzzyMatches, item)
			}
		}
	}
	if len(fuzzyMatches) == 1 {
		return fuzzyMatches[0], true
	}
	if len(fuzzyMatches) > 1 {
		return map[string]any{
			"query":   q,
			"count":   len(fuzzyMatches),
			"matches": fuzzyMatches,
		}, true
	}
	return nil, false
}

// Snapshots returns sorted snapshots of all configured upstream MCP servers.
func (m *Manager) Snapshots() []ServerSnapshot {
	if m == nil {
		return nil
	}
	var roots []string
	if m.config != nil {
		roots = m.config.State().AllowedRoots
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	names := make([]string, 0, len(m.servers))
	for n := range m.servers {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		return strings.ToLower(names[i]) < strings.ToLower(names[j])
	})

	out := make([]ServerSnapshot, 0, len(names))
	for _, name := range names {
		out = append(out, buildSnapshot(m.servers[name], m.oauth, roots))
	}
	return out
}

// SnapshotOne returns a snapshot for a single named server.
func (m *Manager) SnapshotOne(name string) ServerSnapshot {
	var roots []string
	if m.config != nil {
		roots = m.config.State().AllowedRoots
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	ms, ok := m.servers[name]
	if !ok {
		return ServerSnapshot{}
	}
	return buildSnapshot(ms, m.oauth, roots)
}

// Summary returns compact counts for the /admin overview badge.
func (m *Manager) Summary() map[string]int {
	if m == nil {
		return map[string]int{"total": 0, "connected": 0, "tools": 0}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	total := len(m.servers)
	connected := 0
	toolsCount := 0
	for _, ms := range m.servers {
		if ms.status == "connected" && ms.cfg.Enabled {
			connected++
			disabled := disabledSet(ms.cfg.DisabledTools)
			for _, t := range ms.tools {
				if _, off := disabled[t.Name]; !off {
					toolsCount++
				}
			}
		}
	}
	return map[string]int{
		"total":     total,
		"connected": connected,
		"tools":     toolsCount,
	}
}

func buildSnapshot(ms *managedServer, oauthMgr *OAuthManager, workspaceRoots []string) ServerSnapshot {
	disabled := disabledSet(ms.cfg.DisabledTools)
	tools := make([]ToolSnapshot, 0, len(ms.tools))
	enabledCount := 0
	for _, t := range ms.tools {
		_, off := disabled[t.Name]
		if !off {
			enabledCount++
		}
		tools = append(tools, ToolSnapshot{
			Name:         t.Name,
			PrefixedName: ms.cfg.Prefix + "__" + t.Name,
			Description:  t.Description,
			Enabled:      !off,
		})
	}
	var authInfo *ServerAuthInfo
	if oauthMgr != nil {
		authInfo = oauthMgr.ComputeServerAuthInfo(ms.cfg, ms.status, ms.lastError, workspaceRoots)
	}
	snap := ServerSnapshot{
		Config:           ms.cfg,
		Status:           ms.status,
		LastError:        ms.lastError,
		StderrTail:       ms.stderrTail,
		Auth:             authInfo,
		Tools:            tools,
		ToolCount:        len(tools),
		EnabledToolCount: enabledCount,
	}
	if !ms.connectedAt.IsZero() && ms.status == "connected" {
		snap.ConnectedAt = ms.connectedAt.Format(time.RFC3339)
	}
	return snap
}

func (m *Manager) persistLocked() error {
	list := make([]ServerConfig, 0, len(m.servers))
	for _, ms := range m.servers {
		list = append(list, ms.cfg)
	}
	return SaveConfigFile(m.configPath, list)
}

func (m *Manager) notifyChanged() {
	if m.onToolsChanged != nil {
		m.onToolsChanged()
	}
}

func disabledSet(list []string) map[string]struct{} {
	if len(list) == 0 {
		return nil
	}
	s := make(map[string]struct{}, len(list))
	for _, item := range list {
		s[item] = struct{}{}
	}
	return s
}

func (m *Manager) ensureWatcher() {
	m.watchOnce.Do(func() {
		go m.watchOfflineLoop()
	})
}

func (m *Manager) watchOfflineLoop() {
	interval := m.probeInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	type probeTarget struct {
		name string
		addr string
	}
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
		}

		m.mu.RLock()
		var targets []probeTarget
		for name, ms := range m.servers {
			if !ms.cfg.Enabled || ms.status != "offline" {
				continue
			}
			if ms.cfg.Transport != "http" && ms.cfg.Transport != "sse" {
				continue
			}
			if addr, ok := parseHostPort(ms.cfg.URL); ok {
				targets = append(targets, probeTarget{name: name, addr: addr})
			}
		}
		m.mu.RUnlock()

		for _, t := range targets {
			select {
			case <-m.stopCh:
				return
			default:
			}
			conn, err := net.DialTimeout("tcp", t.addr, 500*time.Millisecond)
			if err != nil {
				continue
			}
			_ = conn.Close()
			_ = m.connectOne(t.name)
		}
	}
}

func parseHostPort(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port), true
}

func isConnRefused(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && errno == 10061 {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") || strings.Contains(msg, "actively refused it")
}
