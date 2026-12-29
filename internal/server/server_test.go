package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/server"
)

func setupTestServer(t *testing.T) (*server.Server, string, string) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", tmp)
	t.Setenv("ALLOW_WRITES", "1")
	t.Setenv("ALLOW_SHELL", "1")
	t.Setenv("ALLOW_AGENTS", "1")
	t.Setenv("SECRET_KEY", "test-secret-key-12345")
	t.Setenv("CONNECTION_MODE", "tunnel")

	cfg := core.NewRuntimeConfig(tmp)
	srv := server.New(cfg)
	return srv, tmp, "test-secret-key-12345"
}

func TestHealthAndAuthGuards(t *testing.T) {
	srv, _, secret := setupTestServer(t)
	h := srv.Handler()

	// 1. /health should succeed without auth
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", rec.Code)
	}
	var health map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil || health["ok"] != true {
		t.Fatalf("unexpected /health payload: %s", rec.Body.String())
	}

	// 2. /mcp without auth must return 401
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /mcp, got %d", rec.Code)
	}

	// 3. /mcp with secret-key initialize + tools/list
	req = httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on MCP initialize, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Mcp-Session-Id") == "" {
		t.Fatalf("expected Mcp-Session-Id header on initialize")
	}

	req = httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on tools/list, got %d", rec.Code)
	}
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) < 20 {
		t.Fatalf("expected >= 20 tools, got %d", len(listResp.Result.Tools))
	}
}

func TestFilesystemToolsAndPathGuard(t *testing.T) {
	srv, tmp, secret := setupTestServer(t)
	h := srv.Handler()

	callMCP := func(tool string, args map[string]any) map[string]any {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      tool,
				"arguments": args,
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp
	}

	target := filepath.Join(tmp, "hello.txt")
	res := callMCP("write_file", map[string]any{"path": target, "content": "hello world\nline two\n"})
	resultObj := res["result"].(map[string]any)
	if isErr, _ := resultObj["isError"].(bool); isErr {
		t.Fatalf("write_file failed: %v", resultObj)
	}

	res = callMCP("edit_file", map[string]any{"path": target, "old_string": "world", "new_string": "go-mcp"})
	resultObj = res["result"].(map[string]any)
	if isErr, _ := resultObj["isError"].(bool); isErr {
		t.Fatalf("edit_file failed: %v", resultObj)
	}

	got, err := os.ReadFile(target)
	if err != nil || !strings.Contains(string(got), "hello go-mcp") {
		t.Fatalf("unexpected file content: %q (err=%v)", string(got), err)
	}

	// Search files
	res = callMCP("search_files", map[string]any{"path": tmp, "query": "hello"})
	resultObj = res["result"].(map[string]any)
	if isErr, _ := resultObj["isError"].(bool); isErr {
		t.Fatalf("search_files failed: %v", resultObj)
	}

	// Path escape must fail
	res = callMCP("read_file", map[string]any{"path": filepath.Join(tmp, "..", "outside.txt")})
	resultObj = res["result"].(map[string]any)
	if isErr, _ := resultObj["isError"].(bool); !isErr {
		t.Fatalf("expected path escape error, got: %v", resultObj)
	}
}

func TestUIRoutesAndCookieAuth(t *testing.T) {
	srv, _, secret := setupTestServer(t)
	h := srv.Handler()

	// Login via /api/ui/login sets HttpOnly cookie
	req := httptest.NewRequest(http.MethodPost, "/api/ui/login", strings.NewReader(`{"key":"`+secret+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/ui/login, got %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookie on login")
	}

	// /remote/chat is removed and returns 404
	req = httptest.NewRequest(http.MethodGet, "/remote/chat", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on /remote/chat, got %d", rec.Code)
	}

	// /admin with cookie serves browser management console
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "sec-overview") {
		t.Fatalf("expected admin console HTML, got %d", rec.Code)
	}

	// /api/ui/admin/state with cookie
	req = httptest.NewRequest(http.MethodGet, "/api/ui/admin/state", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/ui/admin/state, got %d", rec.Code)
	}

	// /api/ui/qr is removed and returns 404
	req = httptest.NewRequest(http.MethodGet, "/api/ui/qr", nil)
	req.AddCookie(cookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on /api/ui/qr, got %d", rec.Code)
	}
}

func TestAdminConfigPersistence(t *testing.T) {
	srv, tmp, secret := setupTestServer(t)
	h := srv.Handler()

	// Login to get session cookie
	req := httptest.NewRequest(http.MethodPost, "/api/ui/login", strings.NewReader(`{"key":"`+secret+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	cookie := rec.Result().Cookies()[0]

	doPost := func(path string, body map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// admin/config persists to .env
	w := doPost("/api/ui/admin/config", map[string]any{
		"serverName": "Persisted Node",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("admin/config failed: %d %s", w.Code, w.Body.String())
	}
	envBytes, err := os.ReadFile(filepath.Join(tmp, ".env"))
	if err != nil || !strings.Contains(string(envBytes), "Persisted Node") {
		t.Fatalf("expected .env persistence, err=%v content=%q", err, string(envBytes))
	}
}

func TestAdminRuntimeRootsStaySeparate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("DOTENV_CONFIG_PATH", "")
	srv, _, secret := setupTestServer(t)
	defer srv.Close()
	work := t.TempDir()
	dir := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	call := func(method, endpoint string, data any) []byte {
		t.Helper()
		payload, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, "/api/ui/admin/"+endpoint, bytes.NewReader(payload))
		req.Header.Set("X-Secret-Key", secret)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", endpoint, w.Code)
		}
		return w.Body.Bytes()
	}
	call(http.MethodPost, "config", map[string]any{"allowedRoots": []string{work}})
	var data struct{ AllowedRoots, AutoAllowedRoots []string }
	if err := json.Unmarshal(call(http.MethodGet, "state", nil), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.AllowedRoots) != 1 || data.AllowedRoots[0] != work || !core.IsInsideAnyRoot(data.AutoAllowedRoots, dir) {
		t.Fatalf("unexpected manual/automatic roots: %+v", data)
	}
	newWork := t.TempDir()
	res := srv.Registry.CallTool("workspace_switch", map[string]any{"target_workspace_dir": newWork}, core.AuthContext{Kind: "secret-key"})
	if res.IsError {
		t.Fatalf("switch: %+v", res)
	}
	s := srv.Config.State()
	if len(s.ConfiguredRoots()) != 2 || !core.IsInsideAnyRoot(s.ConfiguredRoots()[:1], newWork) || !core.IsInsideAnyRoot(s.AllowedRoots, dir) {
		t.Fatalf("workspace switch changed root types: %v", s.AllowedRoots)
	}
	values, err := core.ParseDotEnv(s.EnvFilePath)
	if err != nil || values["LOCAL_CONTROL_ROOTS"] != strings.Join(s.ConfiguredRoots(), string(os.PathListSeparator)) {
		t.Fatalf("runtime roots were persisted: %v", err)
	}
	call(http.MethodPost, "config", map[string]any{"allowedRoots": []string{}})
	srv.Upstreams.SyncClaudeCodeServers()
	if len(srv.Config.State().AllowedRoots) != 0 {
		t.Fatal("clearing the last workspace must remove automatic grants too")
	}
}

func TestCustomSecretKeyAndRootManagement(t *testing.T) {
	srv, tmp, secret := setupTestServer(t)
	h := srv.Handler()

	// Login
	req := httptest.NewRequest(http.MethodPost, "/api/ui/login", strings.NewReader(`{"key":"`+secret+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	cookie := rec.Result().Cookies()[0]

	doPost := func(path string, body map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if cookies := w.Result().Cookies(); len(cookies) > 0 {
			cookie = cookies[0]
		}
		return w
	}

	// 1. Reject whitespace in custom secret key
	w := doPost("/api/ui/admin/config", map[string]any{"secretKey": "bad key with spaces"})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for whitespace secretKey, got %d", w.Code)
	}

	// 2. Set custom secret key via /api/ui/admin/config
	w = doPost("/api/ui/admin/config", map[string]any{"secretKey": "my-custom-key-2026"})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 setting custom secretKey, got %d: %s", w.Code, w.Body.String())
	}
	if got := srv.Config.State().SecretKey; got != "my-custom-key-2026" {
		t.Fatalf("expected secretKey my-custom-key-2026, got %q", got)
	}

	// 3. Set custom secret key via /api/ui/admin/rotate-key
	w = doPost("/api/ui/admin/rotate-key", map[string]any{"secretKey": "rotated-custom-999"})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on custom rotate-key, got %d: %s", w.Code, w.Body.String())
	}
	if got := srv.Config.State().SecretKey; got != "rotated-custom-999" {
		t.Fatalf("expected secretKey rotated-custom-999, got %q", got)
	}

	// 4. Create missing directory and authorize it
	newDir := filepath.Join(tmp, "brand-new-root")
	w = doPost("/api/ui/admin/config", map[string]any{
		"allowedRoots":      []string{tmp, newDir},
		"createMissingDirs": true,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 adding+creating root, got %d: %s", w.Code, w.Body.String())
	}
	if st, err := os.Stat(newDir); err != nil || !st.IsDir() {
		t.Fatalf("expected %s to be created as dir, err=%v", newDir, err)
	}

	// 5. Delete all roots (allow empty list) and persist across reload
	w = doPost("/api/ui/admin/config", map[string]any{
		"allowedRoots": []string{},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 clearing roots, got %d: %s", w.Code, w.Body.String())
	}
	if len(srv.Config.State().AllowedRoots) != 0 {
		t.Fatalf("expected 0 allowedRoots after clear, got %v", srv.Config.State().AllowedRoots)
	}
	srv.Config.Reload(true)
	if len(srv.Config.State().AllowedRoots) != 0 {
		t.Fatalf("expected 0 allowedRoots after reload, got %v", srv.Config.State().AllowedRoots)
	}

	// 6. Auto-detect local drives when LOCAL_CONTROL_ROOTS is unset
	freshDir := t.TempDir()
	origRoots, hadRoots := os.LookupEnv("LOCAL_CONTROL_ROOTS")
	_ = os.Unsetenv("LOCAL_CONTROL_ROOTS")
	defer func() {
		if hadRoots {
			_ = os.Setenv("LOCAL_CONTROL_ROOTS", origRoots)
		}
	}()
	freshCfg := core.NewRuntimeConfig(freshDir)
	drives := core.DetectLocalDrives()
	if len(drives) == 0 {
		t.Fatalf("expected DetectLocalDrives to return at least 1 drive")
	}
	if len(freshCfg.State().AllowedRoots) != len(drives) {
		t.Fatalf("expected default AllowedRoots to match DetectLocalDrives (%v), got %v", drives, freshCfg.State().AllowedRoots)
	}

	// 7. Opening /admin?secret-key=... issues session cookie & redirects to clean /admin
	req = httptest.NewRequest(http.MethodGet, "/admin?secret-key=rotated-custom-999", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin" {
		t.Fatalf("expected 302 redirect to /admin, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	adminCookies := rec.Result().Cookies()
	if len(adminCookies) == 0 {
		t.Fatalf("expected session cookie to be issued on /admin?secret-key=...")
	}
	// Using issued cookie, /api/ui/admin/browse-dirs should work
	req = httptest.NewRequest(http.MethodGet, "/api/ui/admin/browse-dirs?path="+tmp, nil)
	req.AddCookie(adminCookies[0])
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on browse-dirs, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Save port + autoOpenBrowser + hideWindow, tunnel options, and explicit /api/ui/admin/save
	var hookCalled bool
	var hookHidden bool
	core.SetWindowVisibilityHook(func(hidden bool) {
		hookCalled = true
		hookHidden = hidden
	})
	defer core.SetWindowVisibilityHook(nil)
	w = doPost("/api/ui/admin/config", map[string]any{
		"port":            3901,
		"autoOpenBrowser": false,
		"hideWindow":      true,
		"hideTaskWindows": false,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"savedAt"`) {
		t.Fatalf("expected 200 with savedAt on port/autoOpenBrowser/hideWindow update, got %d: %s", w.Code, w.Body.String())
	}
	if !hookCalled || !hookHidden {
		t.Fatalf("expected window visibility hook to be invoked with hidden=true, got called=%v hidden=%v", hookCalled, hookHidden)
	}
	w = doPost("/api/ui/admin/tunnel/save", map[string]any{
		"mode":       "cloudflare_auth",
		"cfHostname": "mcp.example.com",
		"frpServer":  "1.2.3.4",
		"frpPort":    7000,
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"savedAt"`) || !strings.Contains(w.Body.String(), `"mode":"cloudflare_auth"`) {
		t.Fatalf("expected 200 with savedAt & mode=cloudflare_auth on tunnel/save, got %d: %s", w.Code, w.Body.String())
	}
	w = doPost("/api/ui/admin/save", map[string]any{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"savedAt"`) {
		t.Fatalf("expected 200 with savedAt on admin/save, got %d: %s", w.Code, w.Body.String())
	}
	envBytes, err := os.ReadFile(filepath.Join(tmp, ".env"))
	if err != nil {
		t.Fatalf("failed reading .env: %v", err)
	}
	envText := string(envBytes)
	for _, want := range []string{
		"PORT=3901",
		"AUTO_OPEN_BROWSER=0",
		"HIDE_WINDOW=1",
		"HIDE_TASK_WINDOWS=0",
		"CF_TUNNEL_HOSTNAME=mcp.example.com",
		"FRP_SERVER_ADDR=1.2.3.4",
		"FRP_SERVER_PORT=7000",
	} {
		if !strings.Contains(envText, want) {
			t.Fatalf("expected .env to contain %q, got:\n%s", want, envText)
		}
	}
}

func TestMCPSessionIdEcho(t *testing.T) {
	srv, _, secret := setupTestServer(t)
	h := srv.Handler()

	// 1. initialize issues a fresh authoritative Mcp-Session-Id (ignores client-sent session ID)
	initReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("X-Local-MCP-Key", secret)
	initReq.Header.Set("Mcp-Session-Id", "client-supplied-ignored")
	initRec := httptest.NewRecorder()
	h.ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize failed: %d %s", initRec.Code, initRec.Body.String())
	}
	issuedSID := initRec.Header().Get("Mcp-Session-Id")
	if issuedSID == "" || issuedSID == "client-supplied-ignored" {
		t.Fatalf("expected fresh Mcp-Session-Id on initialize, got %q", issuedSID)
	}

	// 2. Non-initialize RPC (ping) echoes client's Mcp-Session-Id
	pingReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	pingReq.Header.Set("Content-Type", "application/json")
	pingReq.Header.Set("X-Local-MCP-Key", secret)
	pingReq.Header.Set("Mcp-Session-Id", issuedSID)
	pingRec := httptest.NewRecorder()
	h.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK {
		t.Fatalf("ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}
	if got := pingRec.Header().Get("Mcp-Session-Id"); got != issuedSID {
		t.Fatalf("expected echoed Mcp-Session-Id %q, got %q", issuedSID, got)
	}

	// 3. Notification (202 Accepted) echoes client's Mcp-Session-Id
	notifReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	notifReq.Header.Set("Content-Type", "application/json")
	notifReq.Header.Set("X-Local-MCP-Key", secret)
	notifReq.Header.Set("Mcp-Session-Id", issuedSID)
	notifRec := httptest.NewRecorder()
	h.ServeHTTP(notifRec, notifReq)
	if notifRec.Code != http.StatusAccepted {
		t.Fatalf("notification failed: %d %s", notifRec.Code, notifRec.Body.String())
	}
	if got := notifRec.Header().Get("Mcp-Session-Id"); got != issuedSID {
		t.Fatalf("expected echoed Mcp-Session-Id %q on 202 notification, got %q", issuedSID, got)
	}
}

func TestFileShareUploadAndLocalSkills(t *testing.T) {
	tmpSkills := t.TempDir()
	skillDir := filepath.Join(tmpSkills, "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillContent := "---\nname: demo-skill\ndescription: A demo skill for testing\n---\n# Demo Skill\nHello from skill.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PRIMARY_SKILL_DIR", tmpSkills)

	srv, tmp, secret := setupTestServer(t)
	h := srv.Handler()

	// Login for admin APIs
	req := httptest.NewRequest(http.MethodPost, "/api/ui/login", strings.NewReader(`{"key":"`+secret+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	cookie := rec.Result().Cookies()[0]

	// 1. Multipart upload to authorized dir
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("dir", tmp)
	fw, err := mw.CreateFormFile("file", "uploaded.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("uploaded payload 123"))
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/ui/admin/files/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "uploaded.txt") {
		t.Fatalf("upload failed: %d %s", rec.Code, rec.Body.String())
	}

	uploadedPath := filepath.Join(tmp, "uploaded.txt")

	// 2. Direct admin download
	req = httptest.NewRequest(http.MethodGet, "/api/ui/admin/files/download?path="+url.QueryEscape(uploadedPath), nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "uploaded payload 123" {
		t.Fatalf("admin download failed: %d %q", rec.Code, rec.Body.String())
	}

	// 3. MCP must not expose share_file download-link generation; transfer_file handles direct transfer
	callMCP := func(tool string, args map[string]any) map[string]any {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      42,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": args},
		})
		r := httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	shareResp := callMCP("share_file", map[string]any{"action": "create_link", "path": uploadedPath, "ttlMinutes": 10})
	shareResultObj := shareResp["result"].(map[string]any)
	if isErr, _ := shareResultObj["isError"].(bool); !isErr {
		t.Fatalf("expected share_file MCP tool to be removed, got: %v", shareResultObj)
	}

	readResp := callMCP("transfer_file", map[string]any{"action": "read_chunk", "path": uploadedPath, "offset": 0, "length": 1024})
	readResultObj := readResp["result"].(map[string]any)
	if isErr, _ := readResultObj["isError"].(bool); isErr {
		t.Fatalf("transfer_file read_chunk failed: %v", readResultObj)
	}
	readContentArr := readResultObj["content"].([]any)
	var chunkPayload struct {
		BytesRead  int    `json:"bytesRead"`
		EOF        bool   `json:"eof"`
		SHA256     string `json:"sha256"`
		DataBase64 string `json:"dataBase64"`
	}
	if err := json.Unmarshal([]byte(readContentArr[0].(map[string]any)["text"].(string)), &chunkPayload); err != nil {
		t.Fatalf("parse transfer_file read_chunk result: %v", err)
	}
	if !chunkPayload.EOF || chunkPayload.BytesRead != len("uploaded payload 123") {
		t.Fatalf("unexpected chunk payload: %+v", chunkPayload)
	}

	transferredPath := filepath.Join(tmp, "transferred.txt")
	writeResp := callMCP("transfer_file", map[string]any{
		"action":             "write_chunk",
		"path":               transferredPath,
		"offset":             0,
		"truncate":           true,
		"dataBase64":         chunkPayload.DataBase64,
		"expectedFileSha256": chunkPayload.SHA256,
	})
	writeResultObj := writeResp["result"].(map[string]any)
	if isErr, _ := writeResultObj["isError"].(bool); isErr {
		t.Fatalf("transfer_file write_chunk failed: %v", writeResultObj)
	}
	gotTransferred, err := os.ReadFile(transferredPath)
	if err != nil || string(gotTransferred) != "uploaded payload 123" {
		t.Fatalf("transferred file mismatch: %q err=%v", string(gotTransferred), err)
	}

	// Native MCP read for binary PDF (embedded resource blob) and PNG (image block)
	pdfPath := filepath.Join(tmp, "sample.pdf")
	pdfBytes := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF\n")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o644); err != nil {
		t.Fatalf("write sample pdf: %v", err)
	}
	pdfResp := callMCP("transfer_file", map[string]any{"action": "read", "path": pdfPath})
	pdfResult := pdfResp["result"].(map[string]any)
	if isErr, _ := pdfResult["isError"].(bool); isErr {
		t.Fatalf("transfer_file read pdf failed: %v", pdfResult)
	}
	pdfBlocks := pdfResult["content"].([]any)
	if len(pdfBlocks) < 2 {
		t.Fatalf("expected resource + metadata blocks for pdf, got %d", len(pdfBlocks))
	}
	pdfPrimary := pdfBlocks[0].(map[string]any)
	if pdfPrimary["type"] != "resource" {
		t.Fatalf("expected resource block for pdf, got %v", pdfPrimary["type"])
	}
	pdfRes := pdfPrimary["resource"].(map[string]any)
	if pdfRes["mimeType"] != "application/pdf" || !strings.HasPrefix(pdfRes["uri"].(string), "file:///") {
		t.Fatalf("unexpected pdf resource metadata: %v", pdfRes)
	}
	decodedPDF, err := base64.StdEncoding.DecodeString(pdfRes["blob"].(string))
	if err != nil || !bytes.Equal(decodedPDF, pdfBytes) {
		t.Fatalf("decoded pdf blob mismatch: err=%v len=%d", err, len(decodedPDF))
	}

	pngPath := filepath.Join(tmp, "sample.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(pngPath, pngBytes, 0o644); err != nil {
		t.Fatalf("write sample png: %v", err)
	}
	pngResp := callMCP("transfer_file", map[string]any{"action": "read", "path": pngPath})
	pngResult := pngResp["result"].(map[string]any)
	if isErr, _ := pngResult["isError"].(bool); isErr {
		t.Fatalf("transfer_file read png failed: %v", pngResult)
	}
	pngPrimary := pngResult["content"].([]any)[0].(map[string]any)
	if pngPrimary["type"] != "image" || pngPrimary["mimeType"] != "image/png" {
		t.Fatalf("expected image/png block, got %v", pngPrimary)
	}
	decodedPNG, err := base64.StdEncoding.DecodeString(pngPrimary["data"].(string))
	if err != nil || !bytes.Equal(decodedPNG, pngBytes) {
		t.Fatalf("decoded png data mismatch: err=%v len=%d", err, len(decodedPNG))
	}

	// 4. local_skills MCP tool: disabled by default, enabled only after opt-in
	listSkillsDefault := callMCP("local_skills", map[string]any{"action": "list", "query": "demo-skill"})
	listDefaultText := listSkillsDefault["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(listDefaultText, `"name":"demo-skill"`) {
		t.Fatalf("expected demo-skill to be disabled by default, got: %s", listDefaultText)
	}
	// Enable demo-skill via admin API
	req = httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", strings.NewReader(`{"enabledSkills":["demo-skill"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable skill failed: %d %s", rec.Code, rec.Body.String())
	}
	listSkills := callMCP("local_skills", map[string]any{"action": "list", "query": "demo-skill"})
	listEnabledText := listSkills["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(listEnabledText, `"name":"demo-skill"`) {
		t.Fatalf("expected demo-skill after opt-in enable, got: %s", listEnabledText)
	}
	readSkill := callMCP("local_skills", map[string]any{"action": "read", "name": "demo-skill"})
	readText := readSkill["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(readText, "Hello from skill.") {
		t.Fatalf("expected skill content in local_skills read, got: %s", readText)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/ui/admin/skills/read?name=demo-skill", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Hello from skill.") {
		t.Fatalf("admin skills/read failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSelfUpdateCheckAndAtomicSwap(t *testing.T) {
	if core.CompareVersions("0.2.11-go", "0.2.10-go") != 1 {
		t.Fatalf("expected 0.2.11-go > 0.2.10-go")
	}
	if core.CompareVersions("v0.2.10", "0.2.10-go") != 0 {
		t.Fatalf("expected v0.2.10 == 0.2.10-go")
	}

	ext := ""
	magic := []byte{0x7f, 'E', 'L', 'F', ' ', 'N', 'E', 'W', 'B', 'I', 'N'}
	if runtime.GOOS == "windows" {
		ext = ".exe"
		magic = []byte{'M', 'Z', 0x90, 0x00, 'N', 'E', 'W', 'B', 'I', 'N'}
	} else if runtime.GOOS == "darwin" {
		magic = []byte{0xcf, 0xfa, 0xed, 0xfe, 'N', 'E', 'W', 'B', 'I', 'N'}
	}
	assetName := fmt.Sprintf("localmcp-%s-%s%s", runtime.GOOS, runtime.GOARCH, ext)
	sum := sha256.Sum256(magic)
	checksumBody := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName)

	var mockSrv *httptest.Server
	mockSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/test/local-mcp-go/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v9.9.9",
				"html_url":     mockSrv.URL + "/releases/v9.9.9",
				"body":         "Hot update test release",
				"published_at": "2026-12-14T00:00:00Z",
				"assets": []map[string]any{
					{"name": assetName, "size": len(magic), "browser_download_url": mockSrv.URL + "/dl/" + assetName},
					{"name": "checksums.txt", "size": len(checksumBody), "browser_download_url": mockSrv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(magic)
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(checksumBody))
		case "/dl/bad":
			_, _ = w.Write([]byte("NOT_A_BINARY"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()

	t.Setenv("LOCALMCP_UPDATE_REPO", "test/local-mcp-go")
	t.Setenv("LOCALMCP_UPDATE_API_BASE", mockSrv.URL)

	st := core.CheckSelfUpdate(context.Background())
	if !st.OK || !st.HasUpdate || !st.CanSelfUpdate || st.LatestVersion != "9.9.9" || st.AssetName != assetName {
		t.Fatalf("unexpected CheckSelfUpdate result: %+v", st)
	}

	// Test atomic swap on a temp fake executable
	tmpDir := t.TempDir()
	fakeExe := filepath.Join(tmpDir, "localmcp"+ext)
	if err := os.WriteFile(fakeExe, []byte("OLD_BINARY_DATA"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Reject invalid magic header without touching original
	if err := core.DownloadAndSwapBinary(context.Background(), mockSrv.URL+"/dl/bad", "", assetName, fakeExe); err == nil {
		t.Fatalf("expected error for invalid binary magic header")
	}
	got, _ := os.ReadFile(fakeExe)
	if string(got) != "OLD_BINARY_DATA" {
		t.Fatalf("expected original binary untouched after failed verification, got %q", string(got))
	}

	// Valid download + SHA-256 + atomic swap
	if err := core.DownloadAndSwapBinary(context.Background(), st.DownloadURL, st.ChecksumURL, st.AssetName, fakeExe); err != nil {
		t.Fatalf("DownloadAndSwapBinary failed: %v", err)
	}
	got, err := os.ReadFile(fakeExe)
	if err != nil || !bytes.Equal(got, magic) {
		t.Fatalf("expected swapped binary content %x, got %x (err=%v)", magic, got, err)
	}
}

func TestServeStdioEndToEnd(t *testing.T) {
	srv, tmp, _ := setupTestServer(t)
	if err := os.WriteFile(filepath.Join(tmp, "hello.txt"), []byte("stdio-ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_file","arguments":{"path":` + fmt.Sprintf("%q", filepath.Join(tmp, "hello.txt")) + `}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.ServeStdio(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses (notification skipped), got %d: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("unexpected initialize response: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"read_file"`) {
		t.Fatalf("expected read_file in tools/list response: %s", lines[1])
	}
	if !strings.Contains(lines[2], `stdio-ok`) {
		t.Fatalf("expected file content in tools/call response: %s", lines[2])
	}
}

func TestDeleteMCPSessionCleansUp(t *testing.T) {
	srv, _, secret := setupTestServer(t)
	h := srv.Handler()

	// Initialize an MCP session
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, strings.NewReader(initBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	sid := rec.Header().Get("Mcp-Session-Id")
	if rec.Code != http.StatusOK || sid == "" {
		t.Fatalf("expected 200 with Mcp-Session-Id, got %d sid=%q", rec.Code, sid)
	}
	if _, ok := srv.Auth.LookupMCPSession(sid); !ok {
		t.Fatalf("expected session %q to exist before DELETE", sid)
	}

	// DELETE /mcp should clean up the session
	delReq := httptest.NewRequest(http.MethodDelete, "/mcp?secret-key="+secret, nil)
	delReq.Header.Set("Mcp-Session-Id", sid)
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on DELETE /mcp, got %d", delRec.Code)
	}
	if _, ok := srv.Auth.LookupMCPSession(sid); ok {
		t.Fatalf("expected session %q to be deleted after DELETE /mcp", sid)
	}
}

func TestFilesystemEdgeFixesAndPortProxyRawPath(t *testing.T) {
	srv, tmp, secret := setupTestServer(t)
	h := srv.Handler()

	callMCP := func(tool string, args map[string]any) (map[string]any, bool) {
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      99,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": args},
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp?secret-key="+secret, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var resp map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		resObj, _ := resp["result"].(map[string]any)
		isErr, _ := resObj["isError"].(bool)
		return resObj, isErr
	}

	// 1. Empty path and protected root delete must be rejected
	if _, isErr := callMCP("read_file", map[string]any{"path": "   "}); !isErr {
		t.Fatalf("expected read_file with empty path to fail")
	}
	if _, isErr := callMCP("transfer_file", map[string]any{"action": "delete", "path": "", "recursive": true}); !isErr {
		t.Fatalf("expected transfer_file delete with empty path to fail")
	}
	if _, isErr := callMCP("transfer_file", map[string]any{"action": "delete", "path": tmp, "recursive": true}); !isErr {
		t.Fatalf("expected transfer_file delete on AllowedRoot to be refused")
	}
	if st, err := os.Stat(tmp); err != nil || !st.IsDir() {
		t.Fatalf("AllowedRoot was unexpectedly removed: %v", err)
	}

	// 2. Private runtime files (.env, .mcp-artifacts) must stay hidden even with includeHidden=true
	_ = os.WriteFile(filepath.Join(tmp, ".env"), []byte("SECRET_KEY="+secret+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, ".gitignore"), []byte("*.tmp\n"), 0o644)
	listRes, isErr := callMCP("list_directory", map[string]any{"path": tmp, "includeHidden": true})
	if isErr {
		t.Fatalf("list_directory failed: %v", listRes)
	}
	listText := listRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(listText, `".env"`) || strings.Contains(listText, `".mcp-artifacts"`) {
		t.Fatalf("expected .env and .mcp-artifacts to be filtered from list_directory, got: %s", listText)
	}
	if !strings.Contains(listText, `".gitignore"`) {
		t.Fatalf("expected non-private hidden file .gitignore when includeHidden=true, got: %s", listText)
	}

	// 3. edit_file line mode preserves trailing newline and rejects out-of-range startLine
	linesFile := filepath.Join(tmp, "lines.txt")
	if err := os.WriteFile(linesFile, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, isErr := callMCP("edit_file", map[string]any{"path": linesFile, "startLine": 5, "endLine": 5, "content": "bad"}); !isErr {
		t.Fatalf("expected startLine=5 on 3-line file to fail")
	}
	if res, isErr := callMCP("edit_file", map[string]any{"path": linesFile, "startLine": 3, "endLine": 3, "content": "c_updated"}); isErr {
		t.Fatalf("edit_file line 3 failed: %v", res)
	}
	gotLines, _ := os.ReadFile(linesFile)
	if string(gotLines) != "a\nb\nc_updated\n" {
		t.Fatalf("expected trailing newline preserved, got %q", string(gotLines))
	}

	// 4. apply_patch unified diff: tab timestamps, /dev/null add+delete, pure deletion, stripped empty context line, and atomic rollback
	patchTarget := filepath.Join(tmp, "target.txt")
	toDelete := filepath.Join(tmp, "obsolete.txt")
	if err := os.WriteFile(patchTarget, []byte("foobar\n\nb\nkeep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toDelete, []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Failing second file hunk must roll back (not touch first file on disk)
	badMultiPatch := strings.Join([]string{
		"--- a/target.txt\t2026-12-15 10:00:00 +0800",
		"+++ b/target.txt\t2026-12-15 10:01:00 +0800",
		"@@ -1,4 +1,3 @@",
		" foobar",
		"",
		"-b",
		" keep",
		"--- a/target.txt",
		"+++ b/target.txt",
		"@@ -1,1 +1,1 @@",
		"-nonexistent_line",
		"+boom",
	}, "\n")
	if _, isErr := callMCP("apply_patch", map[string]any{"cwd": tmp, "patch": badMultiPatch}); !isErr {
		t.Fatalf("expected bad multi-file patch to fail")
	}
	afterFailed, _ := os.ReadFile(patchTarget)
	if string(afterFailed) != "foobar\n\nb\nkeep\n" {
		t.Fatalf("expected atomic rollback on failed patch, but file changed to %q", string(afterFailed))
	}

	// Valid unified diff with pure-deletion hunk (-b must NOT match inside "foobar" or leave blank line), /dev/null add & delete
	goodDiff := strings.Join([]string{
		"--- a/target.txt\t2026-12-15 10:00:00 +0800",
		"+++ b/target.txt\t2026-12-15 10:01:00 +0800",
		"@@ -3,1 +3,0 @@",
		"-b",
		"--- /dev/null\t2026-12-15 10:00:00 +0800",
		"+++ b/created.txt\t2026-12-15 10:01:00 +0800",
		"@@ -0,0 +1,2 @@",
		"+hello",
		"+patch",
		"--- a/obsolete.txt\t2026-12-15 10:00:00 +0800",
		"+++ /dev/null\t2026-12-15 10:01:00 +0800",
		"@@ -1,1 +0,0 @@",
		"-bye",
	}, "\n") + "\n"
	if res, isErr := callMCP("apply_patch", map[string]any{"cwd": tmp, "patch": goodDiff}); isErr {
		t.Fatalf("good unified diff failed: %v", res)
	}
	gotTarget, _ := os.ReadFile(patchTarget)
	if string(gotTarget) != "foobar\n\nkeep\n" {
		t.Fatalf("unexpected patched target.txt: %q", string(gotTarget))
	}
	gotCreated, err := os.ReadFile(filepath.Join(tmp, "created.txt"))
	if err != nil || string(gotCreated) != "hello\npatch\n" {
		t.Fatalf("unexpected created.txt: %q (err=%v)", string(gotCreated), err)
	}
	if _, err := os.Stat(toDelete); !os.IsNotExist(err) {
		t.Fatalf("expected obsolete.txt to be deleted, stat err=%v", err)
	}

	// 5. PortProxy preserves percent-encoded %2F in RawPath and bypasses outer gzip wrapper
	var gotRequestURI string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRequestURI = r.URL.RequestURI()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(strings.Repeat("proxy-payload-", 40)))
	}))
	defer backend.Close()
	bu, _ := url.Parse(backend.URL)
	var backendPort int
	_, _ = fmt.Sscanf(bu.Port(), "%d", &backendPort)
	exp, err := srv.Proxy.Open("local", backendPort, "test-proxy", 5)
	if err != nil {
		t.Fatalf("Proxy.Open: %v", err)
	}
	proxyReq := httptest.NewRequest(http.MethodGet, "/p/"+exp.Token+"/items/a%2Fb?x=1", nil)
	proxyReq.Header.Set("Accept-Encoding", "gzip")
	proxyRec := httptest.NewRecorder()
	h.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxy request failed: %d", proxyRec.Code)
	}
	if gotRequestURI != "/items/a%2Fb?x=1" {
		t.Fatalf("expected backend RequestURI /items/a%%2Fb?x=1, got %q", gotRequestURI)
	}
	if proxyRec.Header().Get("Content-Encoding") == "gzip" {
		t.Fatalf("expected /p/ proxy route to bypass outer gzip wrapper")
	}
}

func TestAdminShutdownEndpoint(t *testing.T) {
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfigWithOverrides(tmp, map[string]string{
		"SECRET_KEY": "shutdown-test-key",
	})
	srv := server.New(cfg)
	defer srv.Close()
	h := srv.Handler()

	// Unauthenticated request must be rejected.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/shutdown", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated shutdown status = %d, want 401", unauthRec.Code)
	}

	// Without a registered shutdown hook, returns 400.
	core.SetShutdownHook(nil)
	noHookReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/shutdown?secret-key=shutdown-test-key", nil)
	noHookRec := httptest.NewRecorder()
	h.ServeHTTP(noHookRec, noHookReq)
	if noHookRec.Code != http.StatusBadRequest {
		t.Fatalf("no-hook shutdown status = %d, want 400", noHookRec.Code)
	}

	// With a registered hook, returns 200 and invokes hook asynchronously.
	called := make(chan struct{}, 1)
	core.SetShutdownHook(func() {
		select {
		case called <- struct{}{}:
		default:
		}
	})
	defer core.SetShutdownHook(nil)

	okReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/shutdown?secret-key=shutdown-test-key", nil)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("shutdown status = %d, want 200 (body=%s)", okRec.Code, okRec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(okRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode shutdown json: %v", err)
	}
	if payload["ok"] != true || payload["shuttingDown"] != true {
		t.Fatalf("unexpected shutdown payload: %v", payload)
	}
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown hook was not invoked")
	}
}

func TestAdminPresenceTracking(t *testing.T) {
	dir := t.TempDir()
	cfg := core.NewRuntimeConfigWithOverrides(dir, map[string]string{
		"SECRET_KEY":        "presence-test-key",
		"CONNECTION_MODE":   "local",
		"TUNNEL_MODE":       "local",
		"AUTO_OPEN_BROWSER": "0",
	})
	srv := server.New(cfg)
	defer srv.Close()

	if srv.UIRouter.HasActiveAdminClients() {
		t.Fatal("expected no active admin clients initially")
	}

	h := srv.Handler()
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/ui/admin/presence?secret-key=presence-test-key", nil).WithContext(ctx1)
	req1.RemoteAddr = "127.0.0.1:54321"
	rec1 := httptest.NewRecorder()
	done1 := make(chan struct{})
	go func() {
		h.ServeHTTP(rec1, req1)
		close(done1)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !srv.UIRouter.HasActiveAdminClients() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !srv.UIRouter.HasActiveAdminClients() {
		cancel1()
		t.Fatal("expected HasActiveAdminClients=true while presence SSE is connected")
	}

	// Closing the client connection drops active count back to 0.
	cancel1()
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("presence SSE handler did not exit on client cancel")
	}
	if srv.UIRouter.HasActiveAdminClients() {
		t.Fatal("expected HasActiveAdminClients=false after client disconnect")
	}

	// Server.Close() must also terminate active presence streams immediately.
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/ui/admin/presence?secret-key=presence-test-key", nil)
	req2.RemoteAddr = "127.0.0.1:54322"
	rec2 := httptest.NewRecorder()
	done2 := make(chan struct{})
	go func() {
		h.ServeHTTP(rec2, req2)
		close(done2)
	}()
	deadline = time.Now().Add(2 * time.Second)
	for !srv.UIRouter.HasActiveAdminClients() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	srv.Close()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("presence SSE handler did not exit on srv.Close()")
	}
}

func TestSharedDomainPathPrefixRoutingAndOAuthDiscovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", dir)
	t.Setenv("CONNECTION_MODE", "tunnel")
	t.Setenv("TUNNEL_MODE", "frp_custom")
	t.Setenv("FRP_CUSTOM_DOMAIN", "mcp.domain.com/a")
	t.Setenv("PUBLIC_MCP_URL", "https://mcp.domain.com/a/mcp")
	t.Setenv("SECRET_KEY", "shared-path-key")
	cfg := core.NewRuntimeConfig(dir)
	srv := server.New(cfg)
	defer srv.Close()
	h := srv.Handler()

	// 1. Prefixed health check & direct root loopback health check both work
	for _, u := range []string{"https://mcp.domain.com/a/health", "http://127.0.0.1:8787/health"} {
		req := httptest.NewRequest(http.MethodGet, u, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200; body=%s", u, rec.Code, rec.Body.String())
		}
	}

	// 2. Unauthenticated POST /a/mcp advertises RFC 9728 resource_metadata with /a/mcp
	req401 := httptest.NewRequest(http.MethodPost, "https://mcp.domain.com/a/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req401.Header.Set("Content-Type", "application/json")
	rec401 := httptest.NewRecorder()
	h.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST /a/mcp status = %d, want 401", rec401.Code)
	}
	wantWWW := `Bearer resource_metadata="https://mcp.domain.com/.well-known/oauth-protected-resource/a/mcp"`
	if got := rec401.Header().Get("WWW-Authenticate"); got != wantWWW {
		t.Fatalf("WWW-Authenticate = %q, want %q", got, wantWWW)
	}

	// 3. RFC 9728 root-level path-inserted protected resource metadata
	for _, u := range []string{
		"https://mcp.domain.com/.well-known/oauth-protected-resource/a/mcp",
		"https://mcp.domain.com/.well-known/oauth-protected-resource/a",
		"https://mcp.domain.com/a/.well-known/oauth-protected-resource/mcp",
	} {
		req := httptest.NewRequest(http.MethodGet, u, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", u, rec.Code)
		}
		var meta map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", u, err)
		}
		if meta["resource"] != "https://mcp.domain.com/a/mcp" {
			t.Fatalf("GET %s resource = %v, want https://mcp.domain.com/a/mcp", u, meta["resource"])
		}
		asList, _ := meta["authorization_servers"].([]any)
		if len(asList) != 1 || asList[0] != "https://mcp.domain.com/a" {
			t.Fatalf("GET %s authorization_servers = %v, want [https://mcp.domain.com/a]", u, meta["authorization_servers"])
		}
	}

	// 4. RFC 8414 root-level path-inserted & prefixed authorization server metadata
	for _, u := range []string{
		"https://mcp.domain.com/.well-known/oauth-authorization-server/a",
		"https://mcp.domain.com/.well-known/openid-configuration/a",
		"https://mcp.domain.com/a/.well-known/oauth-authorization-server",
	} {
		req := httptest.NewRequest(http.MethodGet, u, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", u, rec.Code)
		}
		var meta map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", u, err)
		}
		if meta["issuer"] != "https://mcp.domain.com/a" {
			t.Fatalf("GET %s issuer = %v, want https://mcp.domain.com/a", u, meta["issuer"])
		}
		if meta["authorization_endpoint"] != "https://mcp.domain.com/a/oauth/authorize" {
			t.Fatalf("GET %s authorization_endpoint = %v", u, meta["authorization_endpoint"])
		}
		if meta["token_endpoint"] != "https://mcp.domain.com/a/oauth/token" {
			t.Fatalf("GET %s token_endpoint = %v", u, meta["token_endpoint"])
		}
		if meta["registration_endpoint"] != "https://mcp.domain.com/a/oauth/register" {
			t.Fatalf("GET %s registration_endpoint = %v", u, meta["registration_endpoint"])
		}
	}

	// 5. Authenticated MCP initialize over /a/mcp succeeds
	reqInit := httptest.NewRequest(http.MethodPost, "https://mcp.domain.com/a/mcp?secret-key=shared-path-key", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`))
	reqInit.Header.Set("Content-Type", "application/json")
	recInit := httptest.NewRecorder()
	h.ServeHTTP(recInit, reqInit)
	if recInit.Code != http.StatusOK {
		t.Fatalf("POST /a/mcp initialize status = %d, want 200; body=%s", recInit.Code, recInit.Body.String())
	}

	// 6. /a/admin login redirect preserves /a prefix and scopes cookie Path to /a
	reqAdmin := httptest.NewRequest(http.MethodGet, "https://mcp.domain.com/a/admin?secret-key=shared-path-key", nil)
	reqAdmin.Header.Set("X-Forwarded-Proto", "https")
	recAdmin := httptest.NewRecorder()
	h.ServeHTTP(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusFound || recAdmin.Header().Get("Location") != "/a/admin" {
		t.Fatalf("GET /a/admin?secret-key=... status=%d location=%q, want 302 /a/admin", recAdmin.Code, recAdmin.Header().Get("Location"))
	}
	cookies := recAdmin.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Path != "/a" {
		t.Fatalf("expected session cookie scoped to Path=/a, got %+v", cookies)
	}

	// 7. FileShare public URL includes /a prefix and downloads through /a/f/...
	tmpFile := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(tmpFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	share, err := srv.Shares.CreateDownloadLink(tmpFile, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(share.URL, "https://mcp.domain.com/a/f/") {
		t.Fatalf("share.URL = %q, want prefix https://mcp.domain.com/a/f/", share.URL)
	}
	reqDL := httptest.NewRequest(http.MethodGet, share.URL, nil)
	recDL := httptest.NewRecorder()
	h.ServeHTTP(recDL, reqDL)
	if recDL.Code != http.StatusOK || recDL.Body.String() != "hi" {
		t.Fatalf("GET %s status=%d body=%q, want 200 \"hi\"", share.URL, recDL.Code, recDL.Body.String())
	}
}

func TestStatelessOAuthTokenSurvivesRestartAndInvalidatesOnSecretRotation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", dir)
	t.Setenv("CONNECTION_MODE", "tunnel")
	t.Setenv("SECRET_KEY", "stateless-oauth-secret-1")

	srv1 := server.New(core.NewRuntimeConfig(dir))
	defer srv1.Close()
	h1 := srv1.Handler()

	// 1. Register OAuth client
	regReq := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"gemini","redirect_uris":["https://gemini.google.com/callback"]}`))
	regRec := httptest.NewRecorder()
	h1.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("register status = %d, body = %s", regRec.Code, regRec.Body.String())
	}
	var regResp struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(regRec.Body.Bytes(), &regResp); err != nil || regResp.ClientID == "" {
		t.Fatalf("invalid register response: %s", regRec.Body.String())
	}

	// 2. Authorize with PKCE S256
	verifier := "test-pkce-verifier-0123456789abcdefghijklmnopqrstuvwxyz"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	form := url.Values{
		"client_id":             {regResp.ClientID},
		"redirect_uri":          {"https://gemini.google.com/callback"},
		"state":                 {"st1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"secret_key":            {"stateless-oauth-secret-1"},
	}
	authReq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authRec := httptest.NewRecorder()
	h1.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusFound {
		t.Fatalf("authorize status = %d, body = %s", authRec.Code, authRec.Body.String())
	}
	loc, err := url.Parse(authRec.Header().Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("missing auth code in Location=%q", authRec.Header().Get("Location"))
	}

	// 3. Exchange code for stateless HMAC access_token
	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {loc.Query().Get("code")},
		"redirect_uri":  {"https://gemini.google.com/callback"},
		"client_id":     {regResp.ClientID},
		"code_verifier": {verifier},
	}
	tokReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	h1.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token status = %d, body = %s", tokRec.Code, tokRec.Body.String())
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(tokRec.Body.Bytes(), &tokResp); err != nil || !strings.HasPrefix(tokResp.AccessToken, "lmcp_tok_v1.") {
		t.Fatalf("unexpected token response: %s", tokRec.Body.String())
	}

	// 4. Simulate process restart with same SECRET_KEY (fresh empty in-memory token store)
	srv2 := server.New(core.NewRuntimeConfig(dir))
	defer srv2.Close()
	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"gemini","version":"1.0"}}}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	mcpRec := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK {
		t.Fatalf("post-restart MCP call with stateless OAuth token failed: status=%d body=%s", mcpRec.Code, mcpRec.Body.String())
	}

	// 5. Rotating SECRET_KEY immediately invalidates the stateless OAuth token
	t.Setenv("SECRET_KEY", "stateless-oauth-secret-2")
	srv3 := server.New(core.NewRuntimeConfig(dir))
	defer srv3.Close()
	mcpReq3 := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	mcpReq3.Header.Set("Content-Type", "application/json")
	mcpReq3.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	mcpRec3 := httptest.NewRecorder()
	srv3.Handler().ServeHTTP(mcpRec3, mcpReq3)
	if mcpRec3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after SECRET_KEY rotation, got %d", mcpRec3.Code)
	}
}

func TestGeminiBootstrapDualEditionHint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SECRET_KEY", "bootstrap-hint-secret")
	srv := server.New(core.NewRuntimeConfig(dir))
	defer srv.Close()

	// initialize instructions should remain client-neutral
	initReq := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	initReq.Header.Set("Content-Type", "application/json")
	initRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initialize status = %d, body = %s", initRec.Code, initRec.Body.String())
	}
	if strings.Contains(initRec.Body.String(), "cloudBootstrapHint") {
		t.Fatalf("expected initialize instructions not to contain cloudBootstrapHint, got: %s", initRec.Body.String())
	}

	// computer_status should remain clean for non-Gemini clients
	statusReq := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"computer_status","arguments":{}}}`))
	statusReq.Header.Set("Content-Type", "application/json")
	statusRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("computer_status status = %d, body = %s", statusRec.Code, statusRec.Body.String())
	}
	if strings.Contains(statusRec.Body.String(), "cloudBootstrapHint") {
		t.Fatalf("expected computer_status not to contain cloudBootstrapHint, got: %s", statusRec.Body.String())
	}

	// dedicated gemini_bootstrap tool returns dual-edition bootstrap hint on demand
	req := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gemini_bootstrap","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini_bootstrap status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal gemini_bootstrap response: %v (body=%s)", err, rec.Body.String())
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatalf("expected non-empty content in gemini_bootstrap response, got: %s", rec.Body.String())
	}
	payload := rpcResp.Result.Content[0].Text
	for _, want := range []string{`"cloudBootstrapHint"`, `"localmcp-bootstrap"`, `"selfVerify"`, `schedules:create_one_off`, `"business_and_enterprise"`, `"scheduledAndGmailTriggers"`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("expected gemini_bootstrap payload to contain %s, got: %s", want, payload)
		}
	}
}


func TestGeminiBootstrapToolReturnsCloudBootstrapHintWithoutPollutingDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SECRET_KEY", "bootstrap-hint-secret")
	srv := server.New(core.NewRuntimeConfig(dir))
	defer srv.Close()

	// Non-Gemini and local Gemini CLI clients should not receive Gemini Web/App continuity instructions.
	nonGeminiCases := []struct {
		name      string
		body      string
		userAgent string
	}{
		{
			name: "default",
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		},
		{
			name:      "claude-desktop",
			body:      `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"claude-ai","version":"1.0"}}}`,
			userAgent: "claude-code/2.1.0",
		},
		{
			name:      "gemini-cli",
			body:      `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"gemini-cli-mcp-client","version":"1.0"}}}`,
			userAgent: "gemini-cli/1.0",
		},
	}
	for _, tc := range nonGeminiCases {
		initReq := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(tc.body))
		initReq.Header.Set("Content-Type", "application/json")
		if tc.userAgent != "" {
			initReq.Header.Set("User-Agent", tc.userAgent)
		}
		initRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(initRec, initReq)
		if initRec.Code != http.StatusOK {
			t.Fatalf("%s initialize status = %d, body = %s", tc.name, initRec.Code, initRec.Body.String())
		}
		if strings.Contains(initRec.Body.String(), "gemini_bootstrap") || strings.Contains(initRec.Body.String(), "cloudBootstrapHint") {
			t.Fatalf("%s initialize instructions should remain client-neutral, got: %s", tc.name, initRec.Body.String())
		}
	}

	// Gemini Web/App clients (via clientInfo or User-Agent) automatically receive the concise continuity hint.
	geminiCases := []struct {
		name      string
		body      string
		userAgent string
	}{
		{
			name: "clientInfo-gemini",
			body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"Gemini","version":"1.0"}}}`,
		},
		{
			name:      "ua-google-agent",
			body:      `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
			userAgent: "Mozilla/5.0 (compatible; Google-Agent/1.0)",
		},
	}
	for _, tc := range geminiCases {
		initReq := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(tc.body))
		initReq.Header.Set("Content-Type", "application/json")
		if tc.userAgent != "" {
			initReq.Header.Set("User-Agent", tc.userAgent)
		}
		initRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(initRec, initReq)
		if initRec.Code != http.StatusOK {
			t.Fatalf("%s initialize status = %d, body = %s", tc.name, initRec.Code, initRec.Body.String())
		}
		if !strings.Contains(initRec.Body.String(), "gemini_bootstrap") {
			t.Fatalf("%s initialize instructions should include gemini_bootstrap hint, got: %s", tc.name, initRec.Body.String())
		}
	}

	// computer_status should remain clean for non-Gemini clients
	statusReq := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"computer_status","arguments":{}}}`))
	statusReq.Header.Set("Content-Type", "application/json")
	statusRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("computer_status status = %d, body = %s", statusRec.Code, statusRec.Body.String())
	}
	if strings.Contains(statusRec.Body.String(), "cloudBootstrapHint") {
		t.Fatalf("expected computer_status not to contain cloudBootstrapHint, got: %s", statusRec.Body.String())
	}

	// dedicated gemini_bootstrap tool returns the bootstrap hint on demand
	req := httptest.NewRequest(http.MethodPost, "/mcp?secret-key=bootstrap-hint-secret", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"gemini_bootstrap","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("gemini_bootstrap status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var rpcResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("unmarshal gemini_bootstrap response: %v (body=%s)", err, rec.Body.String())
	}
	if len(rpcResp.Result.Content) == 0 {
		t.Fatalf("expected non-empty content in gemini_bootstrap response, got: %s", rec.Body.String())
	}
	payload := rpcResp.Result.Content[0].Text
	for _, want := range []string{`"cloudBootstrapHint"`, `"localmcp-bootstrap"`, `"selfVerify"`, `schedules:create_one_off`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("expected gemini_bootstrap payload to contain %s, got: %s", want, payload)
		}
	}
}
