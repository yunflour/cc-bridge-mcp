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

type connectionAttempt struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error // immutable after done closes
}

// Each connection configuration has its own identity, even after delete/re-add.
type managedServer struct {
	cfg         ServerConfig
	attempt     *connectionAttempt
	client      *Client
	tools       []UpstreamTool
	status      string
	lastError   string
	stderrTail  string
	connectedAt time.Time
}

func newManagedServer(sc ServerConfig) *managedServer {
	if sc.Enabled {
		return &managedServer{cfg: sc, status: "connecting"}
	}
	return &managedServer{cfg: sc, status: "disabled", lastError: sc.AutoPauseHint}
}

func (ms *managedServer) finishLocked(err error) {
	a := ms.attempt
	ms.attempt = nil
	a.cancel()
	a.err = err
	close(a.done)
}

// Invalidate waiters under Manager.mu; close detached clients outside it.
func (ms *managedServer) detachLocked() *Client {
	if ms.attempt != nil {
		ms.finishLocked(context.Canceled)
	}
	c := ms.client
	ms.client, ms.tools = nil, nil
	return c
}

func slicesEqualEmptyAsNil(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func mapsEqualEmptyAsNil(a, b map[string]string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return reflect.DeepEqual(a, b)
}

func connectionChanged(a, b ServerConfig) bool {
	return a.Transport != b.Transport || a.Command != b.Command || a.Cwd != b.Cwd ||
		a.URL != b.URL || a.EffectiveRawURL() != b.EffectiveRawURL() || a.TimeoutMs != b.TimeoutMs ||
		!slicesEqualEmptyAsNil(a.Args, b.Args) || !mapsEqualEmptyAsNil(a.Env, b.Env) || !mapsEqualEmptyAsNil(a.Headers, b.Headers)
}

// Manager orchestrates all configured upstream MCP servers and aggregates their tools.
type Manager struct {
	config         *core.RuntimeConfig
	configPath     string
	oauth          *OAuthManager
	onToolsChanged func()
	probeInterval  time.Duration
	stopCh         chan struct{}
	watchOnce      sync.Once

	syncMu  sync.Mutex // serialize discovery and merge, not network calls
	mu      sync.RWMutex
	closed  bool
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
			m.servers[sc.Name] = newManagedServer(sc)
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
		if m.closed {
			m.mu.RUnlock()
			return
		}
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
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.stopCh)
	clients := make([]*Client, 0, len(m.servers))
	for _, ms := range m.servers {
		if c := ms.detachLocked(); c != nil {
			clients = append(clients, c)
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
	if m.closed {
		m.mu.Unlock()
		return context.Canceled
	}
	for name, ms := range m.servers {
		if _, ok := nextByName[name]; !ok {
			if c := ms.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			delete(m.servers, name)
		}
	}
	for name, sc := range nextByName {
		sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, name)
		cur, exists := m.servers[name]
		if !exists {
			m.servers[name] = newManagedServer(sc)
			if sc.Enabled {
				toConnect = append(toConnect, name)
			}
			continue
		}
		connChanged := connectionChanged(cur.cfg, sc)
		if !sc.Enabled {
			if c := cur.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			cur.cfg = sc
			cur.status = "disabled"
			cur.lastError = sc.AutoPauseHint
		} else if connChanged {
			if c := cur.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			m.servers[name] = newManagedServer(sc)
			toConnect = append(toConnect, name)
		} else {
			cur.cfg = sc
			if (cur.client == nil || cur.client.IsClosed()) && cur.attempt == nil {
				cur.status = "connecting"
				cur.lastError = ""
				toConnect = append(toConnect, name)
			}
		}
	}
	m.mu.Unlock()
	m.syncStdioRoots()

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
	var toClose []*Client
	var preservedDisabled []string
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ServerSnapshot{}, context.Canceled
	}
	if previousName != "" && previousName != sc.Name {
		if prev, ok := m.servers[previousName]; ok {
			if c := prev.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			preservedDisabled = prev.cfg.DisabledTools
			delete(m.servers, previousName)
		}
	}
	if cur, ok := m.servers[sc.Name]; ok {
		if preservedDisabled == nil {
			preservedDisabled = cur.cfg.DisabledTools
		}
		if c := cur.detachLocked(); c != nil {
			toClose = append(toClose, c)
		}
	}
	if sc.DisabledTools == nil && len(preservedDisabled) > 0 {
		sc.DisabledTools = append([]string(nil), preservedDisabled...)
	}
	if sc.Transport == "http" || sc.Transport == "sse" {
		sc.RawURL = sc.URL
	}
	sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
	m.servers[sc.Name] = newManagedServer(sc)
	err := m.persistLocked()
	m.mu.Unlock()
	m.syncStdioRoots()

	for _, c := range toClose {
		c.Close()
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
	c := ms.detachLocked()
	delete(m.servers, name)
	err := m.persistLocked()
	m.mu.Unlock()
	m.syncStdioRoots()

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
	if m.closed {
		m.mu.Unlock()
		return ServerSnapshot{}, context.Canceled
	}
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
			toClose = ms.detachLocked()
			ms.status = "disabled"
			ms.lastError = ""
		}
	}
	err := m.persistLocked()
	m.mu.Unlock()
	m.syncStdioRoots()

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
	if m.closed {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	for name, ms := range m.servers {
		if _, ok := targetSet[name]; !ok {
			continue
		}
		if ms.cfg.Enabled == enabled {
			continue
		}
		ms.cfg.Enabled = enabled
		ms.cfg.AutoPauseHint = ""
		if ms.cfg.Source == "claude-sync" {
			ms.cfg.Source = "manual"
		}
		if enabled {
			ms.status = "connecting"
			ms.lastError = ""
			toConnect = append(toConnect, name)
		} else {
			if c := ms.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			ms.status = "disabled"
			ms.lastError = ""
		}
	}
	err := m.persistLocked()
	m.mu.Unlock()
	m.syncStdioRoots()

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
	if m.closed {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	for _, sc := range list {
		if err := sc.Normalize(); err != nil {
			continue
		}
		if cur, exists := m.servers[sc.Name]; exists {
			if !overwrite {
				continue
			}
			if c := cur.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
		}
		if sc.Enabled {
			toConnect = append(toConnect, sc.Name)
		}
		sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
		m.servers[sc.Name] = newManagedServer(sc)
		imported = append(imported, sc.Name)
	}
	err := m.persistLocked()
	m.mu.Unlock()
	m.syncStdioRoots()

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
				_ = m.reconnectOne(target)
			}(n)
		}
		wg.Wait()
		return nil
	}
	return m.reconnectOne(name)
}

func (m *Manager) reconnectOne(name string) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return context.Canceled
	}
	ms, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("MCP server %q not found", name)
	}
	if !ms.cfg.Enabled {
		m.mu.Unlock()
		return nil
	}
	oldClient := ms.detachLocked()
	ms.status = "connecting"
	ms.lastError = ""
	m.mu.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}
	return m.connectOneWithMode(name, false)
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
	if m.closed {
		m.mu.Unlock()
		return context.Canceled
	}
	ms, ok := m.servers[name]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("MCP server %q not found", name)
	}
	if !ms.cfg.Enabled {
		m.mu.Unlock()
		return nil
	}
	if ms.client != nil && !ms.client.IsClosed() {
		m.mu.Unlock()
		return nil
	}
	if ms.attempt != nil {
		att := ms.attempt
		m.mu.Unlock()
		<-att.done
		return att.err
	}
	attemptCtx, cancel := context.WithCancel(context.Background())
	att := &connectionAttempt{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	ms.attempt = att
	ms.status = "connecting"
	ms.lastError = ""
	cfg := ms.cfg
	autoSync := fromAutoSync || cfg.Source == "claude-sync"
	m.mu.Unlock()

	var roots []string
	if m.config != nil {
		roots = m.config.State().ConfiguredRoots()
	}
	onUpstreamChange := func() {
		m.refreshToolsFor(name, ms)
	}
	client, tools, err := ConnectWithOAuth(attemptCtx, cfg, roots, m.oauth, onUpstreamChange)

	m.mu.Lock()
	cur, exists := m.servers[name]
	if m.closed || !exists || cur != ms || ms.attempt != att || !ms.cfg.Enabled {
		if ms.attempt == att {
			ms.finishLocked(context.Canceled)
		}
		m.mu.Unlock()
		if client != nil {
			client.Close()
		}
		return att.err
	}
	if err != nil {
		isOffline := (cfg.Transport == "http" || cfg.Transport == "sse") && isConnRefused(err)
		if isOffline {
			ms.status = "offline"
			ms.lastError = err.Error()
		} else if autoSync && ms.cfg.Source == "claude-sync" && (cfg.Transport == "http" || cfg.Transport == "sse") && isAuthRequiredError(err) && !hasCustomManualCredentials(ms.cfg) {
			ms.cfg.Enabled = false
			ms.cfg.AutoPauseHint = fmt.Sprintf("需登录认证，已自动跳过（可点击右侧「OAuth 授权」一键登录，或点击「编辑」配置请求头后开启）— %s", err.Error())
			ms.status = "disabled"
			ms.lastError = ms.cfg.AutoPauseHint
			_ = m.persistLocked()
		} else {
			ms.status = "error"
			ms.lastError = err.Error()
		}
		ms.tools = nil
		if client != nil {
			ms.stderrTail = client.StderrTail()
		}
		ms.finishLocked(err)
		m.mu.Unlock()
		if client != nil {
			client.Close()
		}
		if isOffline {
			m.ensureWatcher()
		}
		m.notifyChanged()
		return err
	}
	ms.client = client
	ms.tools = tools
	ms.status = "connected"
	ms.lastError = ""
	ms.stderrTail = client.StderrTail()
	ms.connectedAt = time.Now()
	ms.finishLocked(nil)
	m.mu.Unlock()

	client.SetOnClose(func() {
		m.mu.Lock()
		c2, exists := m.servers[name]
		if !exists || c2 != ms || c2.client != client || !c2.cfg.Enabled {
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

// PendingServerNames returns sorted names of enabled upstream MCP servers currently connecting.
func (m *Manager) PendingServerNames() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil
	}
	var pending []string
	for _, ms := range m.servers {
		if ms.cfg.Enabled && (ms.status == "connecting" || ms.attempt != nil) {
			pending = append(pending, ms.cfg.Name)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		return strings.ToLower(pending[i]) < strings.ToLower(pending[j])
	})
	return pending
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
		_ = m.reconnectOne(resolvedName)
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
		_ = m.reconnectOne(resolvedName)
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

func (m *Manager) refreshToolsFor(name string, target *managedServer) {
	m.mu.RLock()
	ms, ok := m.servers[name]
	if !ok || ms != target || ms.client == nil || ms.client.IsClosed() {
		m.mu.RUnlock()
		return
	}
	client := ms.client
	timeout := time.Duration(ms.cfg.TimeoutMs) * time.Millisecond
	m.mu.RUnlock()

	if timeout <= 0 {
		timeout = DefaultTimeoutMs * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	tools, err := client.ListTools(ctx)
	if err != nil {
		return
	}
	m.mu.Lock()
	if cur, ok := m.servers[name]; ok && cur == target && cur.client == client {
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
	if m == nil || !strings.Contains(prefixedName, "__") {
		return core.ToolResult{}, false
	}

	m.mu.RLock()
	var targetName, toolName string
	// Pass 1: exact published "<prefix>__<tool>" match across connected servers (handles prefixes containing "__").
	names := make([]string, 0, len(m.servers))
	for name := range m.servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := m.servers[name]
		if !s.cfg.Enabled || s.status != "connected" || len(s.tools) == 0 {
			continue
		}
		p := s.cfg.Prefix + "__"
		if !strings.HasPrefix(prefixedName, p) {
			continue
		}
		candTool := prefixedName[len(p):]
		for _, t := range s.tools {
			if t.Name == candTool {
				targetName = name
				toolName = candTool
				break
			}
		}
		if targetName != "" {
			break
		}
	}
	// Pass 2: longest matching "<prefix>__" across all configured servers (handles connecting/offline/auto-reconnect).
	if targetName == "" {
		bestLen := -1
		for _, name := range names {
			s := m.servers[name]
			if s.cfg.Prefix == "" {
				continue
			}
			p := s.cfg.Prefix + "__"
			if len(prefixedName) > len(p) && strings.HasPrefix(prefixedName, p) && len(s.cfg.Prefix) > bestLen {
				bestLen = len(s.cfg.Prefix)
				targetName = name
				toolName = prefixedName[len(p):]
			}
		}
	}
	m.mu.RUnlock()

	if targetName == "" || toolName == "" {
		return core.ToolResult{}, false
	}
	return m.callServerTool(targetName, toolName, args)
}

func (m *Manager) callServerTool(targetName, toolName string, args map[string]any) (core.ToolResult, bool) {
	if m == nil || targetName == "" || toolName == "" {
		return core.ToolResult{}, false
	}
	m.mu.RLock()
	ms, ok := m.servers[targetName]
	if !ok {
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
	owner := ms
	client := ms.client
	timeout := time.Duration(ms.cfg.TimeoutMs) * time.Millisecond
	m.mu.RUnlock()

	// Auto-reconnect once (coalesced) if stdio process exited or connection is still in flight.
	if client == nil || client.IsClosed() {
		if err := m.connectOne(targetName); err != nil {
			return core.ErrorResult(fmt.Errorf("reconnect MCP server %q failed: %w", targetName, err)), true
		}
		m.mu.RLock()
		cur, exists := m.servers[targetName]
		if !exists {
			m.mu.RUnlock()
			return core.ErrorResult(fmt.Errorf("MCP server %q unavailable", targetName)), true
		}
		if !cur.cfg.Enabled {
			m.mu.RUnlock()
			return core.ErrorResult(fmt.Errorf("upstream MCP server %q is disabled", targetName)), true
		}
		if _, isOff := disabledSet(cur.cfg.DisabledTools)[toolName]; isOff {
			m.mu.RUnlock()
			return core.ErrorResult(fmt.Errorf("tool %q on MCP server %q is disabled", toolName, targetName)), true
		}
		owner = cur
		client = cur.client
		timeout = time.Duration(cur.cfg.TimeoutMs) * time.Millisecond
		m.mu.RUnlock()
		if client == nil {
			return core.ErrorResult(fmt.Errorf("MCP server %q unavailable", targetName)), true
		}
	}

	if timeout <= 0 {
		timeout = DefaultTimeoutMs * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := client.CallTool(ctx, toolName, args)
	if err != nil {
		// Record last error for observability in /admin.
		markedOffline := false
		m.mu.Lock()
		if cur, ok := m.servers[targetName]; ok && cur == owner && cur.client == client {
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

// DescribeTool acts like Claude Code's ToolSearch: looks up an upstream MCP tool by exact prefixed name first,
// then exact raw name, or by keyword substring (returning up to 8 matching tool schemas).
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

	names := make([]string, 0, len(m.servers))
	for name, ms := range m.servers {
		if ms.cfg.Enabled && ms.status == "connected" {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var rawMatches []map[string]any
	var fuzzyMatches []map[string]any
	qLower := strings.ToLower(q)

	for _, name := range names {
		ms := m.servers[name]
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
			// Pass 1: exact published prefixedName always wins deterministically over any raw tool name collision.
			if q == prefixed || strings.EqualFold(q, prefixed) {
				return item, true
			}
			if strings.EqualFold(q, t.Name) {
				rawMatches = append(rawMatches, item)
				continue
			}
			if len(fuzzyMatches) < 8 && (strings.Contains(strings.ToLower(prefixed), qLower) || strings.Contains(strings.ToLower(t.Description), qLower)) {
				fuzzyMatches = append(fuzzyMatches, item)
			}
		}
	}
	if len(rawMatches) == 1 {
		return rawMatches[0], true
	}
	if len(rawMatches) > 1 {
		return map[string]any{
			"query":   q,
			"count":   len(rawMatches),
			"matches": rawMatches,
		}, true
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
		roots = m.config.State().ConfiguredRoots()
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
		roots = m.config.State().ConfiguredRoots()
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
