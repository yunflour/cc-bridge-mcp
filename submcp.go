package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SubMCPConfig represents a single MCP server entry discovered from Claude Code configs.
type SubMCPConfig struct {
	Name       string            `json:"name"`
	Source     string            `json:"source"`
	Transport  string            `json:"transport"` // "stdio" or "http"
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	URL        string            `json:"url,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	ConfigHash string            `json:"-"`
}

// SubMCPManager dynamically discovers and proxies calls to MCP servers registered in Claude Code.
type SubMCPManager struct {
	paths      *AppPaths
	cfgMgr     *ConfigManager
	hub        *ClaudeHub
	logger     *Logger
	mu         sync.Mutex
	stdioConns map[string]*stdioSubClient
	httpConns  map[string]*httpSubClient
}

func NewSubMCPManager(paths *AppPaths, cfgMgr *ConfigManager, hub *ClaudeHub, logger *Logger) *SubMCPManager {
	return &SubMCPManager{
		paths:      paths,
		cfgMgr:     cfgMgr,
		hub:        hub,
		logger:     logger,
		stdioConns: make(map[string]*stdioSubClient),
		httpConns:  make(map[string]*httpSubClient),
	}
}

func (m *SubMCPManager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, c := range m.stdioConns {
		c.Close()
		delete(m.stdioConns, k)
	}
}

// DiscoverServers reads .mcp.json, ~/.claude.json, and plugin .mcp.json live on disk.
// Adding a new MCP in Claude Code requires zero changes to this gateway.
func (m *SubMCPManager) DiscoverServers() map[string]SubMCPConfig {
	cfg := m.cfgMgr.Get()
	wsReal := filepath.Clean(cfg.WorkspaceDir)
	if r, err := ResolveRealPath(wsReal); err == nil {
		wsReal = r
	}

	found := make(map[string]SubMCPConfig)

	parseServerMap := func(rawMap map[string]json.RawMessage, sourceLabel string) {
		for name, rawEntry := range rawMap {
			var item struct {
				Type      string            `json:"type"`
				Command   string            `json:"command"`
				Args      []string          `json:"args"`
				Env       map[string]string `json:"env"`
				Cwd       string            `json:"cwd"`
				URL       string            `json:"url"`
				ServerURL string            `json:"serverUrl"`
				HTTPURL   string            `json:"httpUrl"`
				Headers   map[string]string `json:"headers"`
				Disabled  bool              `json:"disabled"`
			}
			if err := json.Unmarshal(rawEntry, &item); err != nil || item.Disabled {
				continue
			}
			endpoint := strings.TrimSpace(item.URL)
			if endpoint == "" {
				endpoint = strings.TrimSpace(item.ServerURL)
			}
			if endpoint == "" {
				endpoint = strings.TrimSpace(item.HTTPURL)
			}

			transport := "stdio"
			if endpoint != "" && item.Command == "" {
				transport = "http"
			} else if strings.EqualFold(item.Type, "http") || strings.EqualFold(item.Type, "streamable-http") || strings.EqualFold(item.Type, "sse") {
				if endpoint != "" {
					transport = "http"
				}
			}
			if transport == "stdio" && strings.TrimSpace(item.Command) == "" {
				continue
			}

			sc := SubMCPConfig{
				Name:       name,
				Source:     sourceLabel,
				Transport:  transport,
				Command:    item.Command,
				Args:       item.Args,
				Env:        item.Env,
				Cwd:        item.Cwd,
				URL:        endpoint,
				Headers:    item.Headers,
				ConfigHash: sha256Hex(string(rawEntry)),
			}
			// Workspace entries take precedence over plugin/global entries
			if _, exists := found[name]; !exists {
				found[name] = sc
			}
		}
	}

	loadMCPJSONFile := func(filePath, sourceLabel string) {
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return
		}
		var wrapper struct {
			MCPServers map[string]json.RawMessage `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &wrapper); err == nil && len(wrapper.MCPServers) > 0 {
			parseServerMap(wrapper.MCPServers, sourceLabel)
			return
		}
		var flat map[string]json.RawMessage
		if err := json.Unmarshal(raw, &flat); err == nil {
			parseServerMap(flat, sourceLabel)
		}
	}

	// 1. Workspace .mcp.json (highest precedence)
	if wsReal != "" {
		loadMCPJSONFile(filepath.Join(wsReal, ".mcp.json"), "workspace/.mcp.json")
	}

	// 2. Installed plugins' .mcp.json
	for _, p := range m.hub.ScanPlugins() {
		for _, mf := range p.MCPFiles {
			loadMCPJSONFile(mf, "plugin/"+p.Name)
		}
	}

	// 3. Global & project-scoped ~/.claude.json
	if cfg.AllowReadonlyClaudeHome {
		if userJSON := m.hub.ResolveClaudeUserJSON(); userJSON != "" {
			if raw, err := os.ReadFile(userJSON); err == nil {
				var doc struct {
					MCPServers map[string]json.RawMessage `json:"mcpServers"`
					Projects   map[string]struct {
						MCPServers map[string]json.RawMessage `json:"mcpServers"`
					} `json:"projects"`
				}
				if json.Unmarshal(raw, &doc) == nil {
					// Match current workspace project entry first
					for projPath, projCfg := range doc.Projects {
						cleanProj := filepath.Clean(projPath)
						if equalPaths(cleanProj, wsReal) {
							parseServerMap(projCfg.MCPServers, "~/.claude.json(project)")
						}
					}
					parseServerMap(doc.MCPServers, "~/.claude.json(user)")
				}
			}
		}
	}

	return found
}

func equalPaths(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func (m *SubMCPManager) ListServersSummary() []map[string]any {
	servers := m.DiscoverServers()
	names := make([]string, 0, len(servers))
	for k := range servers {
		names = append(names, k)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		s := servers[name]
		out = append(out, map[string]any{
			"name":      s.Name,
			"transport": s.Transport,
			"source":    s.Source,
		})
	}
	return out
}

func (m *SubMCPManager) ListTools(ctx context.Context, serverName string) (json.RawMessage, error) {
	servers := m.DiscoverServers()
	sc, ok := servers[serverName]
	if !ok {
		return nil, fmt.Errorf("未找到名为 %q 的子 MCP 服务（请确认已在 .mcp.json 或 Claude Code 中添加）", serverName)
	}
	if sc.Transport == "http" {
		client := m.getHTTPClient(sc)
		return client.CallRPC(ctx, "tools/list", map[string]any{})
	}
	client, err := m.getStdioClient(ctx, sc)
	if err != nil {
		return nil, err
	}
	return client.CallRPC(ctx, "tools/list", map[string]any{})
}

func (m *SubMCPManager) CallTool(ctx context.Context, serverName, toolName string, arguments map[string]any) (json.RawMessage, error) {
	servers := m.DiscoverServers()
	sc, ok := servers[serverName]
	if !ok {
		return nil, fmt.Errorf("未找到名为 %q 的子 MCP 服务", serverName)
	}
	if arguments == nil {
		arguments = map[string]any{}
	}
	params := map[string]any{
		"name":      toolName,
		"arguments": arguments,
	}
	if sc.Transport == "http" {
		client := m.getHTTPClient(sc)
		return client.CallRPC(ctx, "tools/call", params)
	}
	client, err := m.getStdioClient(ctx, sc)
	if err != nil {
		return nil, err
	}
	return client.CallRPC(ctx, "tools/call", params)
}

func (m *SubMCPManager) getHTTPClient(sc SubMCPConfig) *httpSubClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.httpConns[sc.Name]; ok && existing.cfg.ConfigHash == sc.ConfigHash {
		return existing
	}
	c := &httpSubClient{
		cfg:        sc,
		httpClient: &http.Client{Timeout: 90 * time.Second},
	}
	m.httpConns[sc.Name] = c
	return c
}

func (m *SubMCPManager) getStdioClient(ctx context.Context, sc SubMCPConfig) (*stdioSubClient, error) {
	m.mu.Lock()
	existing, ok := m.stdioConns[sc.Name]
	if ok && existing.cfg.ConfigHash == sc.ConfigHash && existing.Alive() {
		m.mu.Unlock()
		return existing, nil
	}
	if ok {
		existing.Close()
		delete(m.stdioConns, sc.Name)
	}
	m.mu.Unlock()

	appCfg := m.cfgMgr.Get()
	cwd := sc.Cwd
	if cwd == "" {
		cwd = appCfg.WorkspaceDir
	}
	client, err := startStdioSubClient(ctx, sc, cwd, m.paths.TempDir, appCfg.IsolateTempDir, m.logger)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.stdioConns[sc.Name] = client
	m.mu.Unlock()
	return client, nil
}

// --- Stdio JSON-RPC 2.0 MCP Client ---

type stdioSubClient struct {
	cfg     SubMCPConfig
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	pendMu  sync.Mutex
	pending map[int64]chan rpcResult
	nextID  atomic.Int64
	closed  atomic.Bool
}

type rpcResult struct {
	result json.RawMessage
	err    error
}

func startStdioSubClient(
	ctx context.Context,
	sc SubMCPConfig,
	defaultCwd string,
	tempDir string,
	isolateTemp bool,
	logger *Logger,
) (*stdioSubClient, error) {
	cmdPath := sc.Command
	if resolved, err := exec.LookPath(cmdPath); err == nil {
		cmdPath = resolved
	}
	cmd := exec.Command(cmdPath, sc.Args...)
	configureHiddenProcess(cmd)
	cmd.Dir = defaultCwd

	env := os.Environ()
	if isolateTemp && tempDir != "" {
		env = append(env, "TMP="+tempDir, "TEMP="+tempDir, "TMPDIR="+tempDir)
	}
	for k, v := range sc.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动子 MCP %q (%s) 失败: %w", sc.Name, sc.Command, err)
	}

	c := &stdioSubClient{
		cfg:     sc,
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResult),
	}

	go c.readLoop(stdout, &stderrBuf, logger)

	// Perform standard MCP initialize handshake
	initCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err = c.CallRPC(initCtx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo": map[string]string{
			"name":    "claude-bridge-mcp",
			"version": "1.0.0",
		},
	})
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("初始化子 MCP %q 失败: %w (stderr: %s)", sc.Name, err, truncateStr(stderrBuf.String(), 300))
	}
	_ = c.SendNotification("notifications/initialized", map[string]any{})
	logger.Info("已按需拉起并连接本地子 MCP 服务: %s (%s)", sc.Name, sc.Source)
	return c, nil
}

func (c *stdioSubClient) Alive() bool {
	return !c.closed.Load()
}

func (c *stdioSubClient) Close() {
	if c.closed.Swap(true) {
		return
	}
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		_, _ = c.cmd.Process.Wait()
	}
	c.pendMu.Lock()
	for id, ch := range c.pending {
		ch <- rpcResult{err: fmt.Errorf("sub-MCP process closed")}
		delete(c.pending, id)
	}
	c.pendMu.Unlock()
}

func (c *stdioSubClient) readLoop(r io.Reader, stderrBuf *bytes.Buffer, logger *Logger) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024) // Up to 16MB JSON-RPC lines
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var msg struct {
			ID     *int64          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &msg); err != nil || msg.ID == nil {
			continue
		}
		c.pendMu.Lock()
		ch, ok := c.pending[*msg.ID]
		if ok {
			delete(c.pending, *msg.ID)
		}
		c.pendMu.Unlock()
		if ok {
			if msg.Error != nil {
				ch <- rpcResult{err: fmt.Errorf("RPC error %d: %s", msg.Error.Code, msg.Error.Message)}
			} else {
				ch <- rpcResult{result: msg.Result}
			}
		}
	}
	c.closed.Store(true)
	c.pendMu.Lock()
	errText := strings.TrimSpace(stderrBuf.String())
	for id, ch := range c.pending {
		ch <- rpcResult{err: fmt.Errorf("sub-MCP %q exited unexpectedly (%s)", c.cfg.Name, truncateStr(errText, 200))}
		delete(c.pending, id)
	}
	c.pendMu.Unlock()
}

func (c *stdioSubClient) SendNotification(method string, params any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(append(payload, '\n'))
	return err
}

func (c *stdioSubClient) CallRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.closed.Load() {
		return nil, fmt.Errorf("sub-MCP %q is closed", c.cfg.Name)
	}
	id := c.nextID.Add(1)
	ch := make(chan rpcResult, 1)

	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}

	c.writeMu.Lock()
	_, wErr := c.stdin.Write(append(payload, '\n'))
	c.writeMu.Unlock()
	if wErr != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, wErr
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, ctx.Err()
	}
}

// --- Streamable HTTP JSON-RPC 2.0 MCP Client ---

type httpSubClient struct {
	cfg        SubMCPConfig
	httpClient *http.Client
	mu         sync.Mutex
	inited     bool
	sessionID  string
	nextID     atomic.Int64
}

func (c *httpSubClient) ensureInit(ctx context.Context) error {
	c.mu.Lock()
	if c.inited {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	_, err := c.sendRaw(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "claude-bridge-mcp", "version": "1.0.0"},
	}, false)
	if err != nil {
		return err
	}
	_, _ = c.sendRaw(ctx, "notifications/initialized", map[string]any{}, true)

	c.mu.Lock()
	c.inited = true
	c.mu.Unlock()
	return nil
}

func (c *httpSubClient) CallRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := c.ensureInit(ctx); err != nil {
		return nil, err
	}
	return c.sendRaw(ctx, method, params, false)
}

func (c *httpSubClient) sendRaw(ctx context.Context, method string, params any, isNotification bool) (json.RawMessage, error) {
	reqObj := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	if !isNotification {
		reqObj["id"] = c.nextID.Add(1)
	}
	bodyBytes, err := json.Marshal(reqObj)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if newSID := resp.Header.Get("Mcp-Session-Id"); newSID != "" {
		c.mu.Lock()
		c.sessionID = newSID
		c.mu.Unlock()
	}

	if isNotification || resp.StatusCode == http.StatusAccepted {
		return json.RawMessage(`{}`), nil
	}
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP sub-MCP %q status %d: %s", c.cfg.Name, resp.StatusCode, truncateStr(string(rawResp), 240))
	}

	// Support SSE text/event-stream responses as well as standard application/json
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	jsonPayload := rawResp
	if strings.Contains(ct, "text/event-stream") {
		for _, line := range strings.Split(string(rawResp), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "data:") {
				candidate := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if strings.HasPrefix(candidate, "{") {
					jsonPayload = []byte(candidate)
				}
			}
		}
	}

	var parsed struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(jsonPayload, &parsed); err != nil {
		return nil, fmt.Errorf("decode HTTP sub-MCP %q response: %w", c.cfg.Name, err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("HTTP sub-MCP %q error %d: %s", c.cfg.Name, parsed.Error.Code, parsed.Error.Message)
	}
	return parsed.Result, nil
}
