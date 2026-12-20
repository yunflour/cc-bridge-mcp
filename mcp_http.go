package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const gatewayInstructions = `You are connected to the user's local Claude Code development environment via Claude-Bridge MCP.
Operating Rules:
1. Session Start: Call env_bootstrap once at the beginning of a coding task to load local CLAUDE.md instructions, rules, private skill summaries, plugins, and available sub-MCP servers.
2. Save Quota: Prefer batch_run whenever performing multiple consecutive reads, searches, git checks, or sub-MCP calls so they complete in 1 turn instead of many separate turns.
3. Private Skills & Plugins: env_bootstrap and skill_hub(action="list") only show skill names and descriptions. Call skill_hub(action="load", skill_name=...) only for the specific skill relevant to the user's request, or call skill_hub(action="run_script") to run helper scripts locally.
4. Nested Sub-MCPs: Use sub_mcp(action="list_tools") and sub_mcp(action="call_tool") to invoke any MCP server installed in the user's Claude Code setup.
5. Workspace Permission Boundary: Operations strictly inside workspace_dir execute immediately without confirmation. Any file, path, or command touching outside workspace_dir triggers a local approval dialog on the user's PC; if status is PENDING_USER_APPROVAL, ask the user to click Approve on their PC and then check approval_status.`

type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type JSONRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *JSONRPCError   `json:"error,omitempty"`
}

type JSONRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type MCPHTTPHandler struct {
	oauth      *OAuthServer
	dispatcher *ToolDispatcher
	hub        *ClaudeHub
	logger     *Logger
}

func NewMCPHTTPHandler(oauth *OAuthServer, dispatcher *ToolDispatcher, hub *ClaudeHub, logger *Logger) *MCPHTTPHandler {
	return &MCPHTTPHandler{
		oauth:      oauth,
		dispatcher: dispatcher,
		hub:        hub,
		logger:     logger,
	}
}

func (h *MCPHTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Accept, Mcp-Session-Id, MCP-Protocol-Version")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if !h.oauth.ValidateBearer(r) {
		h.oauth.WriteUnauthorized(w, r)
		return
	}

	switch r.Method {
	case http.MethodHead:
		w.WriteHeader(http.StatusOK)
		return

	case http.MethodDelete:
		// Stateless session termination acknowledgement
		w.WriteHeader(http.StatusNoContent)
		return

	case http.MethodGet:
		// Streamable HTTP spec: servers that do not push unsolicited server->client SSE events
		// return 405 Method Not Allowed on GET /mcp, which tells Gemini to use standard POST request/response.
		w.Header().Set("Allow", "POST, DELETE, HEAD, OPTIONS")
		http.Error(w, "Stateless Streamable HTTP endpoint: use POST for JSON-RPC", http.StatusMethodNotAllowed)
		return

	case http.MethodPost:
		h.handlePost(w, r)
		return

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *MCPHTTPHandler) handlePost(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   JSONRPCError{Code: -32700, Message: "Failed to read request body"},
		})
		return
	}
	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"jsonrpc": "2.0",
			"id":      nil,
			"error":   JSONRPCError{Code: -32700, Message: "Empty JSON-RPC body"},
		})
		return
	}

	// Echo or assign stateless session ID so client restarts never invalidate sessions
	sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if sid == "" {
		sid = "sess_" + randomTokenHex(12)
	}
	w.Header().Set("Mcp-Session-Id", sid)

	// Support JSON-RPC Batch Array
	if trimmed[0] == '[' {
		var batch []JSONRPCRequest
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			writeJSON(w, http.StatusBadRequest, JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &JSONRPCError{Code: -32700, Message: "Parse error"},
			})
			return
		}
		var responses []JSONRPCResponse
		for _, req := range batch {
			if resp, hasReply := h.processSingle(r.Context(), req); hasReply {
				responses = append(responses, resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeJSON(w, http.StatusOK, responses)
		return
	}

	var single JSONRPCRequest
	if err := json.Unmarshal(trimmed, &single); err != nil {
		writeJSON(w, http.StatusBadRequest, JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &JSONRPCError{Code: -32700, Message: "Parse error"},
		})
		return
	}

	resp, hasReply := h.processSingle(r.Context(), single)
	if !hasReply {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *MCPHTTPHandler) processSingle(ctx context.Context, req JSONRPCRequest) (JSONRPCResponse, bool) {
	isNotification := len(req.ID) == 0 || string(req.ID) == ""

	if isNotification {
		return JSONRPCResponse{}, false
	}

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		negotiated := "2025-06-18"
		switch params.ProtocolVersion {
		case "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05":
			negotiated = params.ProtocolVersion
		}
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": negotiated,
				"capabilities": map[string]any{
					"tools":     map[string]any{"listChanged": false},
					"resources": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]string{
					"name":    "claude-bridge-mcp",
					"version": "1.0.0",
				},
				"instructions": gatewayInstructions,
			},
		}, true

	case "ping":
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, true

	case "tools/list":
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": h.dispatcher.ToolDefinitions(),
			},
		}, true

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &JSONRPCError{Code: -32602, Message: "Invalid tool call params"},
			}, true
		}
		res := h.dispatcher.Dispatch(ctx, params.Name, params.Arguments)
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}, true

	case "resources/list":
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": []map[string]any{
					{
						"uri":         "claude://environment/overview",
						"name":        "Claude Code Environment Overview",
						"description": "Live summary of CLAUDE.md instructions, local skills index, plugins, and sub-MCP servers.",
						"mimeType":    "application/json",
					},
				},
			},
		}, true

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &params)
		env, err := h.hub.LoadEnvironmentPrompts()
		if err != nil {
			return JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &JSONRPCError{Code: -32603, Message: err.Error()},
			}, true
		}
		b, _ := json.MarshalIndent(env, "", "  ")
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{
					{
						"uri":      params.URI,
						"mimeType": "application/json",
						"text":     string(b),
					},
				},
			},
		}, true

	default:
		return JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &JSONRPCError{Code: -32601, Message: "Method not found: " + req.Method},
		}, true
	}
}
