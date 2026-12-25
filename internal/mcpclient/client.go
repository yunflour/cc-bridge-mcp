package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

// UpstreamTool is one tool schema discovered from an upstream MCP server.
type UpstreamTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

type rpcReply struct {
	Result json.RawMessage
	Error  *core.RPCError
	Err    error
}

// Client is a connected MCP client for a single upstream server (stdio, http, or sse).
type Client struct {
	cfg            ServerConfig
	onToolsChanged func()
	nextID         atomic.Int64

	// stdio / sse shared pending map
	mu      sync.Mutex
	pending map[int64]chan rpcReply
	closed  bool
	onClose func()

	// stdio fields
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	writeMu  sync.Mutex
	pt       *procTree
	stderrMu sync.Mutex
	stderr   bytes.Buffer

	// http / sse fields
	httpClient   *http.Client
	sessionID    string
	sseEndpoint  string
	sseCancel    context.CancelFunc
	instructions string
	oauth        *OAuthManager
	serverName   string
	rawURL       string
}

// isPackageRunnerCommand reports whether command launches a package manager runner (npx, uvx, bunx, pnpm, yarn)
// that may download packages over the network on cold start.
func isPackageRunnerCommand(command string, args []string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	switch base {
	case "npx", "uvx", "bunx", "pipx":
		return true
	case "npm", "pnpm", "yarn", "bun", "uv":
		for _, a := range args {
			al := strings.ToLower(strings.TrimSpace(a))
			if al == "dlx" || al == "exec" || al == "x" || al == "run" {
				return true
			}
		}
	}
	return false
}

// Connect creates and initializes a Client, then fetches its tool list.
func Connect(ctx context.Context, cfg ServerConfig, onToolsChanged func()) (*Client, []UpstreamTool, error) {
	return ConnectWithOAuth(ctx, cfg, nil, nil, onToolsChanged)
}

// ConnectWithOAuth creates and initializes a Client using live OAuthManager tokens (if authorized) and workspaceRoots.
func ConnectWithOAuth(ctx context.Context, cfg ServerConfig, workspaceRoots []string, oauthMgr *OAuthManager, onToolsChanged func()) (*Client, []UpstreamTool, error) {
	rawURL := cfg.EffectiveRawURL()
	cfg, _ = PrepareServerRuntimeConfigWithOAuth(cfg, workspaceRoots, nil, oauthMgr, true)
	if rawURL == "" {
		rawURL = cfg.EffectiveRawURL()
	}
	c := &Client{
		cfg:            cfg,
		onToolsChanged: onToolsChanged,
		pending:        make(map[int64]chan rpcReply),
		httpClient:     &http.Client{},
		oauth:          oauthMgr,
		serverName:     cfg.Name,
		rawURL:         rawURL,
	}

	timeoutMs := cfg.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = DefaultTimeoutMs
	}
	if cfg.Transport == "stdio" && timeoutMs <= DefaultTimeoutMs && isPackageRunnerCommand(cfg.Command, cfg.Args) {
		timeoutMs = 120000 // Allow up to 120s for first-run npx/uvx package downloads (e.g. firebase-tools@latest)
	}
	initCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var err error
	switch cfg.Transport {
	case "stdio":
		err = c.startStdio()
	case "sse":
		err = c.startSSE(initCtx)
		if initCtx.Err() != nil {
			err = fmt.Errorf("SSE connect: %w", initCtx.Err())
		}
	case "http":
		// Stateless/Streamable HTTP requires no persistent open before initialize.
	default:
		err = fmt.Errorf("unsupported transport: %s", cfg.Transport)
	}
	if err != nil {
		c.Close()
		return nil, nil, err
	}

	initParams := map[string]any{
		"protocolVersion": core.DefaultProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "cc-bridge-mcp",
			"version": core.Version,
		},
	}
	initRaw, err := c.callRPC(initCtx, "initialize", initParams)
	if err != nil {
		tail := c.StderrTail()
		c.Close()
		if tail != "" {
			return nil, nil, fmt.Errorf("initialize failed: %w (stderr: %s)", err, tail)
		}
		return nil, nil, fmt.Errorf("initialize failed: %w", err)
	}
	var initResp struct {
		Instructions string `json:"instructions"`
	}
	if len(initRaw) > 0 && json.Unmarshal(initRaw, &initResp) == nil {
		c.instructions = strings.TrimSpace(initResp.Instructions)
	}
	_ = c.notify(initCtx, "notifications/initialized", map[string]any{})

	tools, err := c.ListTools(initCtx)
	if err != nil {
		c.Close()
		return nil, nil, fmt.Errorf("tools/list failed: %w", err)
	}
	return c, tools, nil
}

// Instructions returns the upstream server's # MCP Server Instructions string from initialize, if any.
func (c *Client) Instructions() string {
	return c.instructions
}

// ListTools fetches all tools from the upstream server (following nextCursor pagination).
func (c *Client) ListTools(ctx context.Context) ([]UpstreamTool, error) {
	var all []UpstreamTool
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.callRPC(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Tools      []UpstreamTool `json:"tools"`
			NextCursor string         `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decode tools/list: %w", err)
		}
		for _, t := range resp.Tools {
			if t.Name == "" {
				continue
			}
			if t.InputSchema == nil {
				t.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			all = append(all, t)
		}
		if resp.NextCursor == "" {
			break
		}
		cursor = resp.NextCursor
	}
	return all, nil
}

// CallTool invokes a tool on the upstream MCP server and maps the response to core.ToolResult.
func (c *Client) CallTool(ctx context.Context, toolName string, args map[string]any) (core.ToolResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.callRPC(ctx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		return core.ErrorResult(err), err
	}
	var res core.ToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return core.TextResult(string(raw)), nil
	}
	if len(res.Content) == 0 && res.StructuredContent == nil {
		res.Content = []core.ContentItem{{Type: "text", Text: string(raw)}}
	}
	return res, nil
}

// IsClosed reports whether the client connection/process has terminated.
func (c *Client) IsClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// StderrTail returns the last captured stderr lines (for stdio diagnostics).
func (c *Client) StderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(c.stderr.String())
}

// TestResult describes the outcome of a one-shot upstream MCP connectivity probe.
type TestResult struct {
	OK         bool           `json:"ok"`
	LatencyMs  int64          `json:"latencyMs"`
	ToolCount  int            `json:"toolCount"`
	Tools      []UpstreamTool `json:"tools,omitempty"`
	Error      string         `json:"error,omitempty"`
	StderrTail string         `json:"stderrTail,omitempty"`
}

// TestConnection performs a one-shot initialize + tools/list probe against cfg without persisting it.
func TestConnection(ctx context.Context, cfg ServerConfig) TestResult {
	start := time.Now()
	if err := cfg.Normalize(); err != nil {
		return TestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), Error: err.Error()}
	}
	client, tools, err := Connect(ctx, cfg, nil)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return TestResult{OK: false, LatencyMs: latency, Error: err.Error()}
	}
	stderr := client.StderrTail()
	client.Close()
	return TestResult{
		OK:         true,
		LatencyMs:  latency,
		ToolCount:  len(tools),
		Tools:      tools,
		StderrTail: stderr,
	}
}

// SetOnClose registers a callback invoked once when the client closes unexpectedly.
func (c *Client) SetOnClose(fn func()) {
	c.mu.Lock()
	alreadyClosed := c.closed
	if !alreadyClosed {
		c.onClose = fn
	}
	c.mu.Unlock()
	if alreadyClosed && fn != nil {
		go fn()
	}
}

// Close terminates the upstream process or SSE stream and fails all pending RPCs.
func (c *Client) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = make(map[int64]chan rpcReply)
	stdin := c.stdin
	pt := c.pt
	cmd := c.cmd
	sseCancel := c.sseCancel
	onClose := c.onClose
	c.onClose = nil
	c.mu.Unlock()

	for _, ch := range pending {
		select {
		case ch <- rpcReply{Err: fmt.Errorf("upstream MCP server %q closed", c.cfg.Name)}:
		default:
		}
	}
	if sseCancel != nil {
		sseCancel()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if pt != nil {
		pt.Kill()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if onClose != nil {
		go onClose()
	}
}

func (c *Client) startStdio() error {
	resolvedCmd := c.cfg.Command
	if p, err := ResolveCommandPath(c.cfg.Command); err == nil {
		resolvedCmd = p
	}
	cmd := exec.Command(resolvedCmd, c.cfg.Args...)
	core.HideWindow(cmd)
	prepareProcTree(cmd)

	env := core.ChildEnvironment()
	if dir := filepath.Dir(resolvedCmd); dir != "" && dir != "." {
		for i, kv := range env {
			if len(kv) > 5 && strings.EqualFold(kv[:5], "PATH=") {
				env[i] = kv[:5] + dir + string(os.PathListSeparator) + kv[5:]
				break
			}
		}
	}
	existingEnvKeys := make(map[string]bool, len(env)+len(c.cfg.Env))
	for _, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			existingEnvKeys[strings.ToUpper(kv[:eq])] = true
		}
	}
	for k := range c.cfg.Env {
		existingEnvKeys[strings.ToUpper(k)] = true
	}
	// Prevent gcp-metadata (firebase-tools) from hanging on metadata.google.internal TCP timeouts on non-GCP hosts,
	// and suppress interactive npm/npx update checks that stall stdio MCP initialization.
	safeDefaults := map[string]string{
		"METADATA_SERVER_DETECTION":  "none",
		"NPM_CONFIG_UPDATE_NOTIFIER": "false",
		"NO_UPDATE_NOTIFIER":         "1",
		"NPM_CONFIG_FUND":            "false",
		"NPM_CONFIG_AUDIT":           "false",
	}
	for k, v := range safeDefaults {
		if !existingEnvKeys[strings.ToUpper(k)] {
			env = append(env, k+"="+v)
			existingEnvKeys[strings.ToUpper(k)] = true
		}
	}
	for k, v := range core.LoadClaudeSettings(nil).Env {
		if !existingEnvKeys[strings.ToUpper(k)] && strings.TrimSpace(v) != "" {
			env = append(env, k+"="+v)
			existingEnvKeys[strings.ToUpper(k)] = true
		}
	}
	for k, v := range c.cfg.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	if c.cfg.Cwd != "" {
		cmd.Dir = core.ExpandHome(c.cfg.Cwd)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %q: %w", c.cfg.Command, err)
	}

	c.cmd = cmd
	c.stdin = stdin
	c.pt = attachProcTree(cmd)

	go c.readStderrLoop(stderr)
	go c.readStdioLoop(stdout)
	go func() {
		_ = cmd.Wait()
		c.Close()
	}()
	return nil
}

func (c *Client) readStderrLoop(r io.Reader) {
	buf := make([]byte, 2048)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			c.stderr.Write(buf[:n])
			if c.stderr.Len() > 4096 {
				b := c.stderr.Bytes()
				trimmed := append([]byte(nil), b[len(b)-4096:]...)
				c.stderr.Reset()
				c.stderr.Write(trimmed)
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func readStreamLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	frag, err := br.ReadSlice('\n')
	if err != bufio.ErrBufferFull {
		if len(frag) == 0 {
			return nil, err
		}
		cp := make([]byte, len(frag))
		copy(cp, frag)
		return cp, err
	}
	buf := make([]byte, 0, len(frag)*2)
	buf = append(buf, frag...)
	for err == bufio.ErrBufferFull {
		frag, err = br.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			for err == bufio.ErrBufferFull {
				_, err = br.ReadSlice('\n')
			}
			return nil, err
		}
		buf = append(buf, frag...)
	}
	return buf, err
}

func (c *Client) readStdioLoop(r io.Reader) {
	br := bufio.NewReaderSize(r, 4096)
	for {
		rawLine, err := readStreamLine(br, 16*1024*1024)
		if len(rawLine) > 0 {
			line := bytes.TrimSpace(rawLine)
			if len(line) > 0 && line[0] == '{' {
				c.handleIncomingJSON(line)
			}
		}
		if err != nil {
			break
		}
	}
	c.Close()
}

func (c *Client) startSSE(ctx context.Context) error {
	sseCtx, cancel := context.WithCancel(context.Background())
	c.sseCancel = cancel
	// Bound the GET (including response headers) but keep a successful stream alive.
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	if c.oauth != nil {
		if bearer, bErr := c.oauth.GetValidBearer(ctx, c.serverName, c.rawURL, false); bErr == nil && bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.oauth != nil {
		_ = resp.Body.Close()
		if bearer, bErr := c.oauth.GetValidBearer(ctx, c.serverName, c.rawURL, true); bErr == nil && bearer != "" {
			req2, rErr := http.NewRequestWithContext(sseCtx, http.MethodGet, c.cfg.URL, nil)
			if rErr == nil {
				req2.Header.Set("Accept", "text/event-stream")
				for k, v := range c.cfg.Headers {
					req2.Header.Set(k, v)
				}
				req2.Header.Set("Authorization", "Bearer "+bearer)
				resp, err = c.httpClient.Do(req2)
				if err != nil {
					return err
				}
			}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return fmt.Errorf("SSE connect HTTP %d", resp.StatusCode)
	}

	endpointCh := make(chan string, 1)
	go c.readSSELoop(resp.Body, endpointCh)

	select {
	case ep, ok := <-endpointCh:
		if !ok || ep == "" {
			return fmt.Errorf("SSE stream closed before endpoint event")
		}
		resolved, err := resolveRelativeURL(c.cfg.URL, ep)
		if err != nil {
			return err
		}
		c.sseEndpoint = resolved
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for SSE endpoint event: %w", ctx.Err())
	}
}

func (c *Client) readSSELoop(body io.ReadCloser, endpointCh chan<- string) {
	defer func() {
		_ = body.Close()
		if endpointCh != nil {
			close(endpointCh)
		}
		c.Close()
	}()
	br := bufio.NewReaderSize(body, 4096)

	eventType := ""
	var dataLines []string
	flush := func() {
		if len(dataLines) == 0 {
			eventType = ""
			return
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		if eventType == "endpoint" && endpointCh != nil {
			endpointCh <- strings.TrimSpace(payload)
			endpointCh = nil
		} else if strings.HasPrefix(strings.TrimSpace(payload), "{") {
			c.handleIncomingJSON([]byte(payload))
		}
		eventType = ""
	}

	for {
		rawLine, err := readStreamLine(br, 16*1024*1024)
		if len(rawLine) > 0 || err == nil {
			line := strings.TrimRight(string(rawLine), "\r\n")
			if line == "" {
				flush()
			} else if !strings.HasPrefix(line, ":") {
				if strings.HasPrefix(line, "event:") {
					eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				} else if strings.HasPrefix(line, "data:") {
					dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				}
			}
		}
		if err != nil {
			break
		}
	}
	flush()
}

func (c *Client) handleIncomingJSON(line []byte) {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  *core.RPCError  `json:"error"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return
	}

	// Server-initiated notification
	if len(envelope.ID) == 0 || string(envelope.ID) == "null" {
		if envelope.Method == "notifications/tools/list_changed" && c.onToolsChanged != nil {
			go c.onToolsChanged()
		}
		return
	}

	id, ok := parseRPCID(envelope.ID)
	if !ok {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- rpcReply{Result: envelope.Result, Error: envelope.Error}
	}
}

func (c *Client) callRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, err
	}

	if c.cfg.Transport == "http" {
		return c.callStreamableHTTP(ctx, id, method, payload, true)
	}

	ch := make(chan rpcReply, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("upstream MCP server %q is closed", c.cfg.Name)
	}
	c.pending[id] = ch
	c.mu.Unlock()

	var sendErr error
	if c.cfg.Transport == "stdio" {
		c.writeMu.Lock()
		_, sendErr = c.stdin.Write(append(payload, '\n'))
		c.writeMu.Unlock()
	} else if c.cfg.Transport == "sse" {
		sendErr = c.postSSEMessage(ctx, payload)
	}
	if sendErr != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, sendErr
	}

	select {
	case rep := <-ch:
		if rep.Err != nil {
			return nil, rep.Err
		}
		if rep.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", rep.Error.Code, rep.Error.Message)
		}
		return rep.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	switch c.cfg.Transport {
	case "stdio":
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		if c.stdin == nil {
			return fmt.Errorf("stdin closed")
		}
		_, err = c.stdin.Write(append(payload, '\n'))
		return err
	case "http":
		resp, err := c.postHTTP(ctx, payload)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil
	case "sse":
		return c.postSSEMessage(ctx, payload)
	default:
		return nil
	}
}

func (c *Client) callStreamableHTTP(ctx context.Context, expectedID int64, method string, payload []byte, allowSessionRetry bool) (json.RawMessage, error) {
	resp, err := c.postHTTP(ctx, payload)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, core.MaxRPCBodyBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound && allowSessionRetry && method != "initialize" {
		c.mu.Lock()
		hadSession := c.sessionID != ""
		c.sessionID = ""
		c.mu.Unlock()
		if hadSession {
			initParams := map[string]any{
				"protocolVersion": core.DefaultProtocolVersion,
				"capabilities":    map[string]any{},
				"clientInfo": map[string]any{
					"name":    "cc-bridge-mcp",
					"version": core.Version,
				},
			}
			if _, initErr := c.callRPC(ctx, "initialize", initParams); initErr == nil {
				_ = c.notify(ctx, "notifications/initialized", map[string]any{})
				return c.callStreamableHTTP(ctx, expectedID, method, payload, false)
			}
		}
	}
	if resp.StatusCode == http.StatusUnauthorized && allowSessionRetry {
		if c.oauth != nil {
			if bearer, rErr := c.oauth.GetValidBearer(ctx, c.serverName, c.rawURL, true); rErr == nil && bearer != "" {
				c.mu.Lock()
				if c.cfg.Headers == nil {
					c.cfg.Headers = make(map[string]string)
				}
				c.cfg.Headers["Authorization"] = "Bearer " + bearer
				c.mu.Unlock()
				return c.callStreamableHTTP(ctx, expectedID, method, payload, false)
			}
		}
		if method == "initialize" {
			c.mu.Lock()
			anonURL, changed := SanitizeExaAnonymousURL(c.cfg.URL)
			changed = changed && !hasNonEmptyAuthHeader(c.cfg.Headers)
			if changed {
				c.cfg.URL = anonURL
			}
			c.mu.Unlock()
			if changed {
				return c.callStreamableHTTP(ctx, expectedID, method, payload, false)
			}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := core.TruncateUTF8Bytes(strings.TrimSpace(string(body)), 300)
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return extractRPCReplyFromSSE(body, expectedID)
	}
	return decodeRPCReply(body)
}

func (c *Client) postHTTP(ctx context.Context, payload []byte) (*http.Response, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("upstream MCP server %q is closed", c.cfg.Name)
	}
	targetURL := c.cfg.URL
	if c.cfg.Transport == "sse" {
		targetURL = c.sseEndpoint
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		c.mu.Unlock()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	c.mu.Unlock()
	if c.oauth != nil {
		if bearer, bErr := c.oauth.GetValidBearer(ctx, c.serverName, c.rawURL, false); bErr == nil && bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
	}
	return c.httpClient.Do(req)
}

func (c *Client) postSSEMessage(ctx context.Context, payload []byte) error {
	resp, err := c.postHTTP(ctx, payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("SSE POST HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func decodeRPCReply(body []byte) (json.RawMessage, error) {
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *core.RPCError  `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("invalid JSON-RPC response: %w", err)
	}
	if env.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", env.Error.Code, env.Error.Message)
	}
	return env.Result, nil
}

func extractRPCReplyFromSSE(body []byte, expectedID int64) (json.RawMessage, error) {
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 4*1024), 16*1024*1024)
	var lastResult json.RawMessage
	var lastErr error
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if !strings.HasPrefix(data, "{") {
			continue
		}
		var env struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *core.RPCError  `json:"error"`
		}
		if json.Unmarshal([]byte(data), &env) != nil {
			continue
		}
		if id, ok := parseRPCID(env.ID); ok && id == expectedID {
			if env.Error != nil {
				return nil, fmt.Errorf("MCP error %d: %s", env.Error.Code, env.Error.Message)
			}
			return env.Result, nil
		}
		if env.Error != nil {
			lastErr = fmt.Errorf("MCP error %d: %s", env.Error.Code, env.Error.Message)
		} else if len(env.Result) > 0 {
			lastResult = env.Result
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	if len(lastResult) > 0 {
		return lastResult, nil
	}
	return nil, fmt.Errorf("no JSON-RPC response found in SSE stream")
}

func parseRPCID(raw json.RawMessage) (int64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func resolveRelativeURL(baseRaw, rel string) (string, error) {
	base, err := url.Parse(baseRaw)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(rel)
	if err != nil {
		return "", err
	}
	return base.ResolveReference(ref).String(), nil
}
