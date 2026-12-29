package mcpclient_test

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

// TestHelperStdioMCPServer acts as a real stdio MCP server subprocess when GO_WANT_HELPER_STDIO_MCP=1.
func TestHelperStdioMCPServer(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_STDIO_MCP") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(line), &req) != nil {
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mock-stdio-mcp", "version": "1.0.0"},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "echo",
						"description": "Echo back input message",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"msg": map[string]any{"type": "string"},
							},
						},
					},
				},
			}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			result = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("stdio-echo:%v", p.Arguments["msg"])},
				},
			}
		default:
			result = map[string]any{}
		}
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
		fmt.Println(string(resp))
	}
	os.Exit(0)
}

func TestParseImportJSON(t *testing.T) {
	raw := `{
		"mcpServers": {
			"memory": {
				"command": "npx",
				"args": ["-y", "@modelcontextprotocol/server-memory"],
				"env": {"FOO": "bar"}
			},
			"remote-api": {
				"url": "http://127.0.0.1:9999/mcp",
				"headers": {"Authorization": "Bearer test"}
			}
		}
	}`
	list, err := mcpclient.ParseImportJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseImportJSON failed: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 servers, got %d", len(list))
	}
	if list[0].Name != "memory" || list[0].Transport != "stdio" || !list[0].Enabled {
		t.Fatalf("unexpected first server: %+v", list[0])
	}
	if list[1].Name != "remote-api" || list[1].Transport != "http" || list[1].URL != "http://127.0.0.1:9999/mcp" {
		t.Fatalf("unexpected second server: %+v", list[1])
	}
}

func TestStreamableHTTPAggregation(t *testing.T) {
	// Mock upstream Streamable HTTP MCP server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-http-1")
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mock-http", "version": "0.1"},
			}
		case "tools/list":
			res = map[string]any{
				"tools": []map[string]any{
					{"name": "add", "description": "Add two numbers"},
					{"name": "secret_op", "description": "Restricted op"},
				},
			}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			res = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": fmt.Sprintf("http-called:%s:%v", p.Name, p.Arguments["x"])},
				},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  res,
		})
	}))
	defer upstream.Close()

	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	var changed atomic.Int32
	mgr := mcpclient.NewManager(cfg, func() { changed.Add(1) })
	defer mgr.Close()

	snap, err := mgr.UpsertServer(mcpclient.ServerConfig{
		Name:      "calc",
		Transport: "http",
		URL:       upstream.URL,
		Enabled:   true,
	}, "")
	if err != nil {
		t.Fatalf("UpsertServer failed: %v", err)
	}
	if snap.Status != "connected" || snap.ToolCount != 2 {
		t.Fatalf("expected connected with 2 tools, got %+v", snap)
	}
	if changed.Load() == 0 {
		t.Fatalf("expected onToolsChanged callback to fire")
	}

	// Verify descriptors include both tools with prefix
	descs := mgr.Descriptors()
	if len(descs) != 2 || descs[0]["name"] != "calc__add" {
		t.Fatalf("unexpected descriptors: %+v", descs)
	}

	// Call tool via Manager
	res, handled := mgr.CallTool("calc__add", map[string]any{"x": 42})
	if !handled || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "http-called:add:42" {
		t.Fatalf("unexpected CallTool result: handled=%v res=%+v", handled, res)
	}

	// Disable secret_op tool and verify it is hidden and blocked
	disabled := []string{"secret_op"}
	if _, err := mgr.SetServerEnabled("calc", nil, &disabled); err != nil {
		t.Fatalf("SetServerEnabled failed: %v", err)
	}
	if len(mgr.Descriptors()) != 1 {
		t.Fatalf("expected 1 descriptor after disabling tool, got %d", len(mgr.Descriptors()))
	}
	res, handled = mgr.CallTool("calc__secret_op", nil)
	if !handled || !res.IsError {
		t.Fatalf("expected disabled tool error, got handled=%v res=%+v", handled, res)
	}

	// Delete server
	if err := mgr.DeleteServer("calc"); err != nil {
		t.Fatalf("DeleteServer failed: %v", err)
	}
	if len(mgr.Descriptors()) != 0 {
		t.Fatalf("expected 0 descriptors after delete")
	}
}

func TestStdioSubprocessAggregation(t *testing.T) {
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()

	snap, err := mgr.UpsertServer(mcpclient.ServerConfig{
		Name:      "local-echo",
		Transport: "stdio",
		Command:   os.Args[0],
		Args:      []string{"-test.run=TestHelperStdioMCPServer"},
		Env:       map[string]string{"GO_WANT_HELPER_STDIO_MCP": "1"},
		Enabled:   true,
	}, "")
	if err != nil {
		t.Fatalf("UpsertServer stdio failed: %v", err)
	}
	if snap.Status != "connected" || snap.ToolCount != 1 {
		t.Fatalf("expected stdio connected with 1 tool, got %+v", snap)
	}

	res, handled := mgr.CallTool("local-echo__echo", map[string]any{"msg": "hello-local"})
	if !handled || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "stdio-echo:hello-local" {
		t.Fatalf("unexpected stdio CallTool result: handled=%v res=%+v", handled, res)
	}
}

func TestStdioRootLifecycle(t *testing.T) {
	cfg, _ := isolatedConfig(t)
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	first, second := t.TempDir(), t.TempDir()
	check := func(dir string, want bool) {
		t.Helper()
		s := cfg.State()
		if core.IsInsideAnyRoot(s.AllowedRoots, dir) != want || core.IsInsideAnyRoot(s.ConfiguredRoots(), dir) {
			t.Fatalf("unexpected automatic permission for %s: want %t, got %v", dir, want, s.AllowedRoots)
		}
	}
	sc := mcpclient.ServerConfig{
		Name: "local-echo", Transport: "stdio", Cwd: first, Command: os.Args[0],
		Args: []string{"-test.run=TestHelperStdioMCPServer"}, Env: map[string]string{"GO_WANT_HELPER_STDIO_MCP": "1"},
	}
	if _, err := mgr.UpsertServer(sc, ""); err != nil {
		t.Fatal(err)
	}
	check(first, false)
	sc.Enabled = true
	if _, err := mgr.UpsertServer(sc, ""); err != nil {
		t.Fatal(err)
	}
	check(first, true)
	// 自动目录不是工作区，不允许该目录中的项目配置递归注册其他服务。
	if err := os.WriteFile(filepath.Join(first, ".mcp.json"), []byte(`{"mcpServers":{"nested":{"command":"node","args":["nested.js"],"disabled":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	mgr.SyncClaudeCodeServers()
	if len(mgr.Snapshots()) != 1 {
		t.Fatal("automatic root was scanned as a workspace")
	}
	sc.Cwd = second
	if _, err := mgr.UpsertServer(sc, ""); err != nil {
		t.Fatal(err)
	}
	check(first, false)
	check(second, true)
	if _, err := mgr.BatchSetEnabled([]string{sc.Name}, false); err != nil {
		t.Fatal(err)
	}
	check(second, false)
	if _, err := mgr.UpsertServer(sc, ""); err != nil {
		t.Fatal(err)
	}
	check(second, true)
	if err := mgr.DeleteServer(sc.Name); err != nil {
		t.Fatal(err)
	}
	check(second, false)
}

func TestParseMagpieAndCCSwitch(t *testing.T) {
	magpieJSON := `{"mcp":[{"name":"autocad","transport":"stdio","command":"autocad-mcp","env":{"A":"1"},"hidden":true,"paused":["claude"]}]}`
	mList := mcpclient.ParseMagpieLibraryJSON([]byte(magpieJSON))
	if len(mList) != 1 || mList[0].Name != "autocad" || mList[0].Command != "autocad-mcp" || !mList[0].Enabled {
		t.Fatalf("unexpected magpie parse result: %+v", mList)
	}

	dbPath := filepath.Join(t.TempDir(), "cc-switch.db")
	const pageSize = 4096
	rawDB := make([]byte, pageSize*2)
	copy(rawDB[0:16], "SQLite format 3\x00")
	binary.BigEndian.PutUint16(rawDB[16:18], pageSize)
	rawDB[18], rawDB[19] = 1, 1
	rawDB[21], rawDB[22], rawDB[23] = 64, 32, 32
	binary.BigEndian.PutUint32(rawDB[28:32], 2)
	binary.BigEndian.PutUint32(rawDB[40:44], 1)
	binary.BigEndian.PutUint32(rawDB[44:48], 4)
	binary.BigEndian.PutUint32(rawDB[56:60], 1)
	putLeaf := func(page []byte, hdrOff int, cols [][]byte, intCol int, intVal byte) {
		var hdr, body []byte
		for i, c := range cols {
			if i == intCol {
				hdr = append(hdr, 1)
				body = append(body, intVal)
			} else {
				v := uint64(len(c)*2 + 13)
				if v <= 0x7f {
					hdr = append(hdr, byte(v))
				} else {
					hdr = append(hdr, byte(0x80|(v>>7)), byte(v&0x7f))
				}
				body = append(body, c...)
			}
		}
		rec := append([]byte{byte(len(hdr) + 1)}, hdr...)
		rec = append(rec, body...)
		var cell []byte
		if len(rec) <= 0x7f {
			cell = append(cell, byte(len(rec)))
		} else {
			cell = append(cell, byte(0x80|(len(rec)>>7)), byte(len(rec)&0x7f))
		}
		cell = append(cell, 1) // rowid = 1
		cell = append(cell, rec...)
		cellOff := pageSize - len(cell)
		copy(page[cellOff:], cell)
		page[hdrOff] = 0x0d
		binary.BigEndian.PutUint16(page[hdrOff+3:hdrOff+5], 1)
		binary.BigEndian.PutUint16(page[hdrOff+5:hdrOff+7], uint16(cellOff))
		binary.BigEndian.PutUint16(page[hdrOff+8:hdrOff+10], uint16(cellOff))
	}
	createSQL := "CREATE TABLE mcp_servers (id TEXT PRIMARY KEY, name TEXT, server_config TEXT, enabled_claude INTEGER)"
	putLeaf(rawDB[0:pageSize], 100, [][]byte{[]byte("table"), []byte("mcp_servers"), []byte("mcp_servers"), nil, []byte(createSQL)}, 3, 2)
	putLeaf(rawDB[pageSize:pageSize*2], 0, [][]byte{[]byte("s1"), []byte("jadx"), []byte(`{"command":"uv","args":["run","jadx.py"]}`), nil}, 3, 0)
	if err := os.WriteFile(dbPath, rawDB, 0o600); err != nil {
		t.Fatalf("write sqlite fixture: %v", err)
	}

	ccList := mcpclient.ParseCCSwitchSQLite(dbPath)
	if len(ccList) != 1 || ccList[0].Name != "jadx" || ccList[0].Command != "uv" || len(ccList[0].Args) != 2 {
		t.Fatalf("unexpected cc-switch parse result: %+v", ccList)
	}
}

func TestParseOpenCodeAndZed(t *testing.T) {
	ocJSON := `{"mcp":{"local_fs":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-filesystem","/tmp"],"environment":{"DEBUG":"1"}},"remote_api":{"type":"remote","url":"https://example.com/mcp"}}}`
	ocList := mcpclient.ParseOpenCodeJSON([]byte(ocJSON))
	if len(ocList) != 2 || ocList[0].Name != "local_fs" || ocList[0].Command != "npx" || ocList[1].Transport != "http" {
		t.Fatalf("unexpected opencode parse result: %+v", ocList)
	}

	zedJSON := `{"context_servers":{"postgres":{"command":{"path":"uvx","args":["mcp-server-postgres"],"env":{"PGHOST":"localhost"}}}}}`
	zedList := mcpclient.ParseZedSettingsJSON([]byte(zedJSON))
	if len(zedList) != 1 || zedList[0].Name != "postgres" || zedList[0].Command != "uvx" || zedList[0].Env["PGHOST"] != "localhost" {
		t.Fatalf("unexpected zed parse result: %+v", zedList)
	}
}

func TestPrefixDisambiguationAndTestConnection(t *testing.T) {
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()

	s1, err := mgr.UpsertServer(mcpclient.ServerConfig{Name: "alpha", Transport: "stdio", Command: "echo", Prefix: "shared", Enabled: false}, "")
	if err != nil {
		t.Fatalf("upsert alpha: %v", err)
	}
	s2, err := mgr.UpsertServer(mcpclient.ServerConfig{Name: "beta", Transport: "stdio", Command: "echo", Prefix: "shared", Enabled: false}, "")
	if err != nil {
		t.Fatalf("upsert beta: %v", err)
	}
	if s1.Config.Prefix != "shared" || s2.Config.Prefix != "shared_2" {
		t.Fatalf("expected disambiguated prefixes shared / shared_2, got %q / %q", s1.Config.Prefix, s2.Config.Prefix)
	}

	// TestConnection against helper stdio subprocess
	res := mcpclient.TestConnection(context.Background(), mcpclient.ServerConfig{
		Name:      "probe",
		Transport: "stdio",
		Command:   os.Args[0],
		Args:      []string{"-test.run=TestHelperStdioMCPServer"},
		Env:       map[string]string{"GO_WANT_HELPER_STDIO_MCP": "1"},
		TimeoutMs: 10000,
	})
	if !res.OK || res.ToolCount != 1 {
		t.Fatalf("expected TestConnection OK with 1 tool, got %+v", res)
	}
}

func TestUpsertServerPreservesDisabledTools(t *testing.T) {
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()

	_, err := mgr.UpsertServer(mcpclient.ServerConfig{
		Name:          "demo",
		Transport:     "stdio",
		Command:       "echo",
		Enabled:       false,
		DisabledTools: []string{"dangerous_tool"},
	}, "")
	if err != nil {
		t.Fatalf("initial upsert: %v", err)
	}

	// Editing server without DisabledTools (nil) must preserve previously disabled tools
	snap, err := mgr.UpsertServer(mcpclient.ServerConfig{
		Name:      "demo-renamed",
		Transport: "stdio",
		Command:   "echo",
		Args:      []string{"v2"},
		Enabled:   false,
	}, "demo")
	if err != nil {
		t.Fatalf("edit upsert: %v", err)
	}
	if len(snap.Config.DisabledTools) != 1 || snap.Config.DisabledTools[0] != "dangerous_tool" {
		t.Fatalf("expected DisabledTools to be preserved on edit, got %v", snap.Config.DisabledTools)
	}
}

func TestStreamableHTTPSessionRecoveryAndReloadFromDisk(t *testing.T) {
	var activeSession atomic.Int32
	activeSession.Store(1)

	makeUpstream := func(tag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			curSID := fmt.Sprintf("sid-%s-%d", tag, activeSession.Load())
			if req.Method != "initialize" {
				if r.Header.Get("Mcp-Session-Id") != curSID {
					http.Error(w, "session expired", http.StatusNotFound)
					return
				}
			}
			if len(req.ID) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", curSID)
			var res any
			switch req.Method {
			case "initialize":
				res = map[string]any{
					"protocolVersion": "2025-03-26",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": tag, "version": "1.0"},
				}
			case "tools/list":
				res = map[string]any{
					"tools": []map[string]any{{"name": "ping", "description": "ping"}},
				}
			case "tools/call":
				res = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "pong-" + tag}},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		}))
	}

	up1 := makeUpstream("v1")
	defer up1.Close()
	up2 := makeUpstream("v2")
	defer up2.Close()

	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)

	// Pre-populate mcp_servers.json with two colliding prefixes ("my.srv" and "my_srv")
	storePath := filepath.Join(cfg.State().ArtifactDir, mcpclient.ConfigFileName)
	_ = os.MkdirAll(filepath.Dir(storePath), 0o700)
	initialDisk := fmt.Sprintf(`{"servers":[
		{"name":"my.srv","transport":"http","url":%q,"enabled":true},
		{"name":"my_srv","transport":"http","url":%q,"enabled":false}
	]}`, up1.URL, up2.URL)
	if err := os.WriteFile(storePath, []byte(initialDisk), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	if err := mgr.ReloadFromDisk(); err != nil {
		t.Fatalf("initial ReloadFromDisk: %v", err)
	}

	s1 := mgr.SnapshotOne("my.srv")
	s2 := mgr.SnapshotOne("my_srv")
	if s1.Config.Prefix == "" || s2.Config.Prefix == "" || s1.Config.Prefix == s2.Config.Prefix {
		t.Fatalf("expected colliding prefixes on disk load to be disambiguated, got %q vs %q", s1.Config.Prefix, s2.Config.Prefix)
	}

	// Simulate upstream restart invalidating Mcp-Session-Id (404) -> CallTool must auto re-initialize
	activeSession.Store(2)
	res, handled := mgr.CallTool(s1.Config.Prefix+"__ping", nil)
	if !handled || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "pong-v1" {
		t.Fatalf("expected automatic 404 session recovery, got handled=%v res=%+v", handled, res)
	}

	// Update URL on disk from up1 -> up2 and verify ReloadFromDisk reconnects to up2
	updatedDisk := fmt.Sprintf(`{"servers":[
		{"name":"my.srv","transport":"http","url":%q,"enabled":true}
	]}`, up2.URL)
	if err := os.WriteFile(storePath, []byte(updatedDisk), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ReloadFromDisk(); err != nil {
		t.Fatalf("ReloadFromDisk failed: %v", err)
	}
	res, handled = mgr.CallTool("my_srv__ping", nil)
	if !handled || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "pong-v2" {
		t.Fatalf("expected ReloadFromDisk to reconnect to updated URL (pong-v2), got handled=%v res=%+v", handled, res)
	}
}

func TestOfflineHTTPAutoReconnect(t *testing.T) {
	// Reserve an ephemeral localhost port and close it so initial connect gets connection refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	var changeCount atomic.Int32
	cfg := core.NewRuntimeConfig(t.TempDir())
	mgr := mcpclient.NewManager(cfg, func() { changeCount.Add(1) })
	mgr.SetProbeInterval(50 * time.Millisecond)
	defer mgr.Close()

	snap, err := mgr.UpsertServer(mcpclient.ServerConfig{
		Name:      "ida-pro-mcp",
		Transport: "http",
		URL:       "http://" + addr + "/mcp",
		Enabled:   true,
	}, "")
	if err != nil {
		t.Fatalf("UpsertServer: %v", err)
	}
	if snap.Status != "offline" {
		t.Fatalf("expected initial status 'offline' when host app port is not listening, got %q (lastError=%q)", snap.Status, snap.LastError)
	}

	// Simulate host app (e.g. IDA Pro) starting and listening on the port.
	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("rebind %s: %v", addr, err)
	}
	srv := &httptest.Server{
		Listener: ln2,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Method == "notifications/initialized" {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			var res any
			switch req.Method {
			case "initialize":
				res = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}}
			case "tools/list":
				res = map[string]any{
					"tools": []map[string]any{{
						"name":        "decompile",
						"description": "mock ida decompile",
						"inputSchema": map[string]any{"type": "object"},
					}},
				}
			case "tools/call":
				res = map[string]any{
					"content": []map[string]any{{"type": "text", "text": "int main() { return 0; }"}},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		})},
	}
	srv.Start()

	// Wait for background watcher to auto-connect.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.SnapshotOne("ida-pro-mcp").Status == "connected" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if got := mgr.SnapshotOne("ida-pro-mcp").Status; got != "connected" {
		srv.Close()
		t.Fatalf("expected auto-reconnect to 'connected' after port opened, got %q", got)
	}

	res, handled := mgr.CallTool("ida-pro-mcp__decompile", nil)
	if !handled || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "int main() { return 0; }" {
		srv.Close()
		t.Fatalf("unexpected CallTool result after auto-reconnect: handled=%v res=%+v", handled, res)
	}

	// Simulate host app closing: next CallTool should transition back to 'offline' rather than 'error'.
	srv.Close()
	res, handled = mgr.CallTool("ida-pro-mcp__decompile", nil)
	if !handled || !res.IsError {
		t.Fatalf("expected CallTool error after host app closed, got handled=%v res=%+v", handled, res)
	}
	if got := mgr.SnapshotOne("ida-pro-mcp").Status; got != "offline" {
		t.Fatalf("expected status to return to 'offline' after host app closed, got %q", got)
	}
}
