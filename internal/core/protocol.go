package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	MaxRPCBodyBytes        = 16 * 1024 * 1024
	DefaultProtocolVersion = "2025-03-26"
)

// EmbeddedResource represents an MCP embedded resource payload (text or base64 blob).
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// ContentItem represents an MCP content block (text, image, audio, or embedded resource).
type ContentItem struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

// ToolResult is the standard MCP tools/call result payload.
type ToolResult struct {
	ResultType        string         `json:"resultType,omitempty"`
	Content           []ContentItem  `json:"content"`
	StructuredContent map[string]any `json:"structuredContent,omitempty"`
	IsError           bool           `json:"isError,omitempty"`
	// 仅供本地注册表确认提示词交付。nil 表示未携带或不完整，空字符串表示完整空集。
	DeliveredRulesHash *string `json:"-"`
}

func isModernMCPProtocol(proto string) bool {
	p := strings.TrimSpace(proto)
	return p >= "2026-07-28"
}

// TextResult returns a normal text MCP tool result.
func TextResult(text string) ToolResult {
	return ToolResult{
		Content: []ContentItem{{Type: "text", Text: text}},
	}
}

// JSONResult serializes v as compact JSON text inside an MCP ToolResult.
func JSONResult(v any) ToolResult {
	b, err := json.Marshal(v)
	if err != nil {
		return ErrorResult(err)
	}
	return ToolResult{
		Content: []ContentItem{{Type: "text", Text: string(b)}},
	}
}

// ImageResult returns a base64 image MCP tool result with optional caption text.
func ImageResult(mimeType, base64Data, caption string) ToolResult {
	items := []ContentItem{{Type: "image", Data: base64Data, MimeType: mimeType}}
	if caption != "" {
		items = append(items, ContentItem{Type: "text", Text: caption})
	}
	return ToolResult{Content: items}
}

// AudioResult returns a base64 audio MCP tool result with optional caption text.
func AudioResult(mimeType, base64Data, caption string) ToolResult {
	items := []ContentItem{{Type: "audio", Data: base64Data, MimeType: mimeType}}
	if caption != "" {
		items = append(items, ContentItem{Type: "text", Text: caption})
	}
	return ToolResult{Content: items}
}

// FileResult returns a native MCP content block (image, audio, or embedded resource blob) plus optional JSON metadata.
func FileResult(uri, mimeType, base64Data string, meta map[string]any) ToolResult {
	var primary ContentItem
	delivery := "resource"
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		delivery = "image"
		primary = ContentItem{Type: "image", Data: base64Data, MimeType: mimeType}
	case strings.HasPrefix(mimeType, "audio/"):
		delivery = "audio"
		primary = ContentItem{Type: "audio", Data: base64Data, MimeType: mimeType}
	default:
		primary = ContentItem{
			Type: "resource",
			Resource: &EmbeddedResource{
				URI:      uri,
				MimeType: mimeType,
				Blob:     base64Data,
			},
		}
	}
	items := []ContentItem{primary}
	if meta != nil {
		meta["delivery"] = delivery
		if b, err := json.Marshal(meta); err == nil {
			items = append(items, ContentItem{Type: "text", Text: string(b)})
		}
	}
	return ToolResult{Content: items}
}

// ErrorResult formats an error as an MCP ToolResult with isError: true.
func ErrorResult(err error) ToolResult {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return ToolResult{
		Content: []ContentItem{{Type: "text", Text: msg}},
		IsError: true,
	}
}

// CORSHeaders returns permissive CORS headers for MCP / OAuth endpoints.
func CORSHeaders() map[string]string {
	return map[string]string{
		"Access-Control-Allow-Origin":   "*",
		"Access-Control-Allow-Methods":  "GET, POST, DELETE, OPTIONS",
		"Access-Control-Allow-Headers":  "Content-Type, Authorization, Accept, Mcp-Session-Id, MCP-Protocol-Version, X-Local-MCP-Key, X-Secret-Key",
		"Access-Control-Expose-Headers": "Mcp-Session-Id",
	}
}

// SendJSON writes a JSON HTTP response with optional extra headers.
func SendJSON(w http.ResponseWriter, status int, payload any, extraHeaders map[string]string) {
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(`{"error":"marshal_failed"}`)
		status = http.StatusInternalServerError
	}
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// RPCRequest is a single JSON-RPC 2.0 request envelope.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a single JSON-RPC 2.0 response envelope.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// MCPHandler defines the interface implemented by ToolRegistry for JSON-RPC dispatch.
type MCPHandler interface {
	ServerInfo() (name string, version string)
	GetInstructions() string
	DescriptorsFor(authCtx AuthContext) []map[string]any
	CallTool(name string, args map[string]any, authCtx AuthContext) ToolResult
}

// HandleMCPRPC processes a JSON-RPC 2.0 single or batch POST request on /mcp.
func HandleMCPRPC(w http.ResponseWriter, r *http.Request, handler MCPHandler, auth *AuthService, authCtx AuthContext) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRPCBodyBytes+1))
	if err != nil {
		SendJSON(w, http.StatusBadRequest, RPCResponse{
			JSONRPC: "2.0",
			Error:   &RPCError{Code: -32700, Message: "Failed to read request body"},
		}, CORSHeaders())
		return
	}
	if len(body) > MaxRPCBodyBytes {
		SendJSON(w, http.StatusRequestEntityTooLarge, RPCResponse{
			JSONRPC: "2.0",
			Error:   &RPCError{Code: -32700, Message: "Request body too large"},
		}, CORSHeaders())
		return
	}

	// Trim leading whitespace to detect batch vs single request.
	trimmed := body
	for len(trimmed) > 0 && (trimmed[0] == ' ' || trimmed[0] == '\t' || trimmed[0] == '\r' || trimmed[0] == '\n') {
		trimmed = trimmed[1:]
	}
	if len(trimmed) == 0 {
		SendJSON(w, http.StatusBadRequest, RPCResponse{
			JSONRPC: "2.0",
			Error:   &RPCError{Code: -32700, Message: "Empty request body"},
		}, CORSHeaders())
		return
	}

	headers := CORSHeaders()
	reqSessionID := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if strings.ContainsAny(reqSessionID, "\r\n\x00") {
		reqSessionID = ""
	}
	if reqSessionID != "" && authCtx.SessionID == "" {
		authCtx.SessionID = reqSessionID
	}
	isBatch := trimmed[0] == '['
	var reqs []RPCRequest
	if isBatch {
		if err := json.Unmarshal(trimmed, &reqs); err != nil {
			SendJSON(w, http.StatusBadRequest, RPCResponse{
				JSONRPC: "2.0",
				Error:   &RPCError{Code: -32700, Message: "Invalid JSON batch"},
			}, headers)
			return
		}
	} else {
		var single RPCRequest
		if err := json.Unmarshal(trimmed, &single); err != nil {
			SendJSON(w, http.StatusBadRequest, RPCResponse{
				JSONRPC: "2.0",
				Error:   &RPCError{Code: -32700, Message: "Invalid JSON-RPC payload"},
			}, headers)
			return
		}
		reqs = []RPCRequest{single}
	}

	reqProto := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	reqUA := strings.TrimSpace(r.Header.Get("User-Agent"))
	responses := make([]RPCResponse, 0, len(reqs))
	hasInitialize := false
	for _, req := range reqs {
		if req.Method == "initialize" {
			hasInitialize = true
		}
		resp, isNotification, sessionID := dispatchSingleRPC(req, handler, auth, authCtx, reqProto, reqUA)
		if sessionID != "" {
			headers["Mcp-Session-Id"] = sessionID
			authCtx.SessionID = sessionID
		}
		if !isNotification {
			responses = append(responses, resp)
		}
	}
	if headers["Mcp-Session-Id"] == "" && !hasInitialize && reqSessionID != "" {
		headers["Mcp-Session-Id"] = reqSessionID
	}

	if len(responses) == 0 {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if isBatch {
		SendJSON(w, http.StatusOK, responses, headers)
		return
	}
	SendJSON(w, http.StatusOK, responses[0], headers)
}

// ServeStdio runs a standard MCP JSON-RPC 2.0 server over line-delimited stdin/stdout.
func ServeStdio(ctx context.Context, r io.Reader, w io.Writer, handler MCPHandler, auth *AuthService, authCtx AuthContext, notifyCh <-chan string) error {
	var writeMu sync.Mutex
	writeLine := func(b []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := w.Write(b); err != nil {
			return err
		}
		_, err := w.Write([]byte("\n"))
		return err
	}

	if notifyCh != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case payload, ok := <-notifyCh:
					if !ok {
						return
					}
					_ = writeLine([]byte(payload))
				}
			}
		}()
	}

	stdioProto := ""
	br := bufio.NewReaderSize(r, 4096)
	for {
		if ctx.Err() != nil {
			return nil
		}
		rawLine, err := readBoundedLine(br, MaxRPCBodyBytes)
		if len(rawLine) == 0 && err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			if err == io.EOF {
				return nil
			}
			continue
		}
		isBatch := line[0] == '['
		var reqs []RPCRequest
		if isBatch {
			if uerr := json.Unmarshal(line, &reqs); uerr != nil {
				b, _ := json.Marshal(RPCResponse{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "Invalid JSON batch"}})
				_ = writeLine(b)
				if err == io.EOF {
					return nil
				}
				continue
			}
		} else {
			var single RPCRequest
			if uerr := json.Unmarshal(line, &single); uerr != nil {
				b, _ := json.Marshal(RPCResponse{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "Invalid JSON-RPC payload"}})
				_ = writeLine(b)
				if err == io.EOF {
					return nil
				}
				continue
			}
			reqs = []RPCRequest{single}
		}

		responses := make([]RPCResponse, 0, len(reqs))
		for _, req := range reqs {
			if req.Method == "initialize" {
				var p struct {
					ProtocolVersion string `json:"protocolVersion"`
				}
				if json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
					stdioProto = strings.TrimSpace(p.ProtocolVersion)
				}
			}
			resp, isNotification, _ := dispatchSingleRPC(req, handler, auth, authCtx, stdioProto, "")
			if !isNotification {
				responses = append(responses, resp)
			}
		}
		if len(responses) > 0 {
			var out []byte
			if isBatch {
				out, _ = json.Marshal(responses)
			} else {
				out, _ = json.Marshal(responses[0])
			}
			if werr := writeLine(out); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
	}
}

func readBoundedLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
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
			return nil, fmt.Errorf("line exceeds max size (%d bytes)", maxBytes)
		}
		buf = append(buf, frag...)
	}
	return buf, err
}

func isGeminiCloudClient(clientName, userAgent string) bool {
	cn := strings.ToLower(strings.TrimSpace(clientName))
	ua := strings.ToLower(strings.TrimSpace(userAgent))
	// Exclude local Gemini CLI (which does not use Gemini Web/App cloud skills).
	if strings.Contains(cn, "gemini-cli") || strings.Contains(cn, "gemini cli") ||
		strings.Contains(ua, "gemini-cli") || strings.Contains(ua, "gemini cli") {
		return false
	}
	if strings.Contains(cn, "gemini") || strings.Contains(cn, "google") || strings.Contains(cn, "bard") {
		return true
	}
	return strings.Contains(ua, "gemini") || strings.Contains(ua, "google")
}

func dispatchSingleRPC(req RPCRequest, handler MCPHandler, auth *AuthService, authCtx AuthContext, protocolVersion, userAgent string) (RPCResponse, bool, string) {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	modern := isModernMCPProtocol(protocolVersion)
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &params)
		proto := params.ProtocolVersion
		if proto == "" {
			proto = DefaultProtocolVersion
		}
		name, version := handler.ServerInfo()
		sess := auth.CreateMCPSession(authCtx.Kind)
		res := map[string]any{
			"protocolVersion": proto,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": true},
			},
			"serverInfo": map[string]any{
				"name":    name,
				"version": version,
			},
		}
		instr := handler.GetInstructions()
		if isGeminiCloudClient(params.ClientInfo.Name, userAgent) {
			if instr != "" && !strings.HasSuffix(instr, "\n") {
				instr += "\n"
			}
			instr += "\n" + GeminiContinuityInstruction + "\n"
		}
		if instr != "" {
			res["instructions"] = instr
		}
		if isModernMCPProtocol(proto) {
			res["resultType"] = "complete"
		}
		return RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: res}, false, sess.ID

	case "notifications/initialized", "notifications/cancelled":
		return RPCResponse{}, true, ""

	case "ping":
		res := map[string]any{}
		if modern {
			res["resultType"] = "complete"
		}
		return RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: res}, isNotification, ""

	case "tools/list":
		res := map[string]any{
			"tools":      handler.DescriptorsFor(authCtx),
			"ttlMs":      0,
			"cacheScope": "private",
		}
		if modern {
			res["resultType"] = "complete"
		}
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}, isNotification, ""

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &RPCError{Code: -32602, Message: "Invalid tools/call params"},
			}, isNotification, ""
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		result := handler.CallTool(params.Name, params.Arguments, authCtx)
		if modern && result.ResultType == "" {
			result.ResultType = "complete"
		}
		return RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result}, isNotification, ""

	case "resources/list":
		return RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"resources": []any{}}}, isNotification, ""

	case "prompts/list":
		return RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"prompts": []any{}}}, isNotification, ""

	default:
		if isNotification {
			return RPCResponse{}, true, ""
		}
		return RPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &RPCError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", req.Method)},
		}, false, ""
	}
}
