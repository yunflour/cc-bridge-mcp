package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/server"
)

func callToolJSON(t *testing.T, srv *server.Server, authCtx core.AuthContext, tool string, args map[string]any) core.ToolResult {
	t.Helper()
	return srv.Registry.CallTool(tool, args, authCtx)
}

func TestPrivateRuntimePathCaseAndADSProtection(t *testing.T) {
	srv, tmp, _ := setupTestServer(t)
	_ = os.WriteFile(filepath.Join(tmp, ".env"), []byte("SECRET_KEY=topsecret\n"), 0o600)

	blockedNames := []string{
		".env",
		".ENV",
		".Env.local",
		".MCP-ARTIFACTS",
		".mcp-audit",
		".MCP-LOGS",
	}
	if runtime.GOOS == "windows" {
		blockedNames = append(blockedNames, ".env::$DATA", ".env.", ".mcp-artifacts.", "normal.txt:hidden")
	}
	for _, name := range blockedNames {
		p := filepath.Join(tmp, name)
		if _, err := srv.Config.ResolveAllowedPath(p, false, "read"); err == nil {
			t.Fatalf("expected ResolveAllowedPath to reject private/ADS path %q", name)
		}
	}
	// ArtifactDir and AuditDir must also be rejected directly
	st := srv.Config.State()
	for _, dir := range []string{st.ArtifactDir, st.AuditDir, st.EnvFilePath} {
		if dir == "" {
			continue
		}
		if _, err := srv.Config.ResolveAllowedPath(dir, false, "read"); err == nil {
			t.Fatalf("expected ResolveAllowedPath to reject runtime path %q", dir)
		}
	}
}

func TestDanglingSymlinkEscapeBlockedOnWrite(t *testing.T) {
	srv, tmp, _ := setupTestServer(t)
	outsideDir := t.TempDir()
	outsideTarget := filepath.Join(outsideDir, "escaped.txt")
	linkPath := filepath.Join(tmp, "dangling_link.txt")

	defer srv.Close()
	if err := os.Symlink(outsideTarget, linkPath); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		// 非管理员 Windows 账号：先验证联接确实指向外部目录，再移除临时目标使其悬空。
		t.Log("file symlinks unavailable; testing a dangling directory junction")
		target := filepath.Join(outsideDir, "target")
		if err := os.Mkdir(target, 0700); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(tmp, target)
		if err != nil || strings.ContainsAny(rel, `&|<>^%!"`) {
			t.Fatalf("unexpected temp path: %q (%v)", rel, err)
		}
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "dangling", rel)
		cmd.Dir = tmp
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v (%s)", err, out)
		}
		junction := filepath.Join(tmp, "dangling")
		wantTarget, err := core.ResolveExistingPath(target)
		if err != nil {
			t.Fatalf("resolve target %q: %v", target, err)
		}
		if actual, err := core.ResolveExistingPath(junction); err != nil || !strings.EqualFold(actual, wantTarget) {
			t.Fatalf("expected junction to %q, got %q (%v)", wantTarget, actual, err)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
		linkPath = filepath.Join(junction, "escaped.txt")
	}
	if _, err := srv.Config.ResolveAllowedPath(linkPath, false, "write"); err == nil {
		t.Fatalf("expected ResolveAllowedPath to block dangling symlink escaping AllowedRoots")
	}
}

func TestShellAndUnsafeShellAndDiagnosticsIsolation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", tmp)
	t.Setenv("ALLOW_WRITES", "1")
	t.Setenv("ALLOW_SHELL", "1")
	t.Setenv("ALLOW_UNSAFE_SHELL", "0")
	t.Setenv("ALLOW_AGENTS", "0")
	t.Setenv("SECRET_KEY", "test-secret-key-iso")
	t.Setenv("CONNECTION_MODE", "tunnel")

	srv := server.New(core.NewRuntimeConfig(tmp))
	secretCtx := core.AuthContext{Kind: "secret-key", CallerID: "test"}

	// 1. run_shell must be rejected when ALLOW_UNSAFE_SHELL=0
	res := callToolJSON(t, srv, secretCtx, "run_shell", map[string]any{"command": "echo hi"})
	if !res.IsError {
		t.Fatalf("expected run_shell to fail when ALLOW_UNSAFE_SHELL=0, got %+v", res)
	}

	// 2. run_powershell must be rejected on Windows when ALLOW_UNSAFE_SHELL=0
	if runtime.GOOS == "windows" {
		res = callToolJSON(t, srv, secretCtx, "run_powershell", map[string]any{"script": "Write-Output hi"})
		if !res.IsError {
			t.Fatalf("expected run_powershell to fail when ALLOW_UNSAFE_SHELL=0, got %+v", res)
		}
	}

	// 3. ALLOW_AGENTS=0 must block direct tools/call to agent_* tools
	for _, agentTool := range []string{"agent_list", "agent_dispatch", "agent_project", "agent_register", "agent_result", "agent_notify"} {
		res = callToolJSON(t, srv, secretCtx, agentTool, map[string]any{})
		if !res.IsError {
			t.Fatalf("expected %s to fail when ALLOW_AGENTS=0", agentTool)
		}
	}

	// 4. code_diagnostics must be rejected when ALLOW_SHELL=0
	t.Setenv("ALLOW_SHELL", "0")
	srvNoShell := server.New(core.NewRuntimeConfig(tmp))
	res = callToolJSON(t, srvNoShell, secretCtx, "code_diagnostics", map[string]any{"path": tmp})
	if !res.IsError {
		t.Fatalf("expected code_diagnostics to fail when ALLOW_SHELL=0")
	}
}

func TestAgentDispatchArbitraryEngineAndPinGuards(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", tmp)
	t.Setenv("ALLOW_WRITES", "0")
	t.Setenv("ALLOW_SHELL", "0")
	t.Setenv("ALLOW_AGENTS", "1")
	t.Setenv("SECRET_KEY", "test-secret-key-agent")
	t.Setenv("LOCAL_CONTROL_PIN", "998877")
	t.Setenv("CONNECTION_MODE", "tunnel")

	srv := server.New(core.NewRuntimeConfig(tmp))
	secretCtx := core.AuthContext{Kind: "secret-key", CallerID: "test"}
	oauthCtx := core.AuthContext{Kind: "oauth", CallerID: "oauth-client"}

	// 1. agent_project(action="create") must require ALLOW_WRITES=1
	res := callToolJSON(t, srv, secretCtx, "agent_project", map[string]any{
		"action": "create",
		"path":   filepath.Join(tmp, "newproj"),
	})
	if !res.IsError {
		t.Fatalf("expected agent_project create to fail when ALLOW_WRITES=0")
	}

	// 2. agent_dispatch with arbitrary binary name must be rejected
	res = callToolJSON(t, srv, secretCtx, "agent_dispatch", map[string]any{
		"engine":       "powershell",
		"prompt":       "Write-Output pwned",
		"cwd":          tmp,
		"wait_seconds": 1,
	})
	if !res.IsError {
		// Hub.Dispatch runs async; wait_seconds=1 or inspect task status
		raw := res.Content[0].Text
		if !strings.Contains(strings.ToLower(raw), "unsupported agent engine") {
			t.Fatalf("expected unsupported agent engine error for powershell, got: %s", raw)
		}
	}

	// 3. OAuth caller without control_pin must be blocked on destructive agent tools, expose_port, localmcp_info(apply), transfer_file(upload_url)
	testFile := filepath.Join(tmp, "sample.txt")
	_ = os.WriteFile(testFile, []byte("hello"), 0o644)

	pinGuarded := []struct {
		tool string
		args map[string]any
	}{
		{"agent_register", map[string]any{"agent_id": "a1"}},
		{"agent_dispatch", map[string]any{"engine": "claude", "prompt": "hi"}},
		{"agent_notify", map[string]any{"action": "send", "to_agent": "a1", "message": "hi"}},
		{"expose_port", map[string]any{"action": "open", "mode": "local", "port": 18080}},
		{"localmcp_info", map[string]any{"action": "reload"}},
		{"transfer_file", map[string]any{"action": "upload_url", "path": testFile, "url": "https://example.com/upload"}},
	}
	for _, tc := range pinGuarded {
		r := callToolJSON(t, srv, oauthCtx, tc.tool, tc.args)
		if !r.IsError || !strings.Contains(r.Content[0].Text, "control_pin") {
			t.Fatalf("expected %s under OAuth without control_pin to fail with control_pin error, got: %+v", tc.tool, r)
		}
	}

	// 4. stdio transport should be trusted by VerifyControlPin
	if err := srv.Auth.VerifyControlPin(core.AuthContext{Kind: "stdio", CallerID: "stdio"}, ""); err != nil {
		t.Fatalf("expected stdio transport to pass VerifyControlPin without PIN, got: %v", err)
	}
}

func TestOpenTargetAndExposePortAndTransferURLGuards(t *testing.T) {
	srv, tmp, _ := setupTestServer(t)
	secretCtx := core.AuthContext{Kind: "secret-key", CallerID: "test"}
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("outside"), 0o644)

	// 1. open_target must reject dangerous schemes and paths outside AllowedRoots
	t.Setenv("ALLOW_OPEN", "1")
	srvOpen := server.New(core.NewRuntimeConfig(tmp))
	for _, bad := range []string{
		"javascript:alert(1)",
		"ms-msdt:/id PCWDiagnostic",
		"file:///" + filepath.ToSlash(outsideFile),
		outsideFile,
		filepath.Join(tmp, ".env"),
	} {
		res := callToolJSON(t, srvOpen, secretCtx, "open_target", map[string]any{"target": bad})
		if !res.IsError {
			t.Fatalf("expected open_target to reject %q, got %+v", bad, res)
		}
	}

	// 2. expose_port must block exposing LocalMCP's own port and generate 128-bit (32-hex) token
	selfPort := srv.Config.State().Port
	if _, err := srv.Proxy.Open("local", selfPort, "self", 5); err == nil {
		t.Fatalf("expected PortProxy.Open to reject LocalMCP's own port %d", selfPort)
	}
	otherPort := selfPort + 1
	if otherPort > 65535 {
		otherPort = 18081
	}
	exp, err := srv.Proxy.Open("local", otherPort, "ok", 5)
	if err != nil {
		t.Fatalf("expected PortProxy.Open on non-self port to succeed: %v", err)
	}
	if len(exp.Token) != 32 {
		t.Fatalf("expected 128-bit (32 hex char) proxy token, got len=%d (%q)", len(exp.Token), exp.Token)
	}

	// 3. transfer_file download_url/upload_url must block non-http(s) schemes and LocalMCP's own loopback port
	targetFile := filepath.Join(tmp, "dl.bin")
	_ = os.WriteFile(targetFile, []byte("x"), 0o644)
	for _, badURL := range []string{
		"file:///etc/passwd",
		fmt.Sprintf("http://127.0.0.1:%d/health", selfPort),
		fmt.Sprintf("http://localhost:%d/api/ui/ping", selfPort),
	} {
		res := callToolJSON(t, srv, secretCtx, "transfer_file", map[string]any{"action": "download_url", "path": targetFile, "url": badURL})
		if !res.IsError {
			t.Fatalf("expected transfer_file download_url to reject %q", badURL)
		}
		res = callToolJSON(t, srv, secretCtx, "transfer_file", map[string]any{"action": "upload_url", "path": targetFile, "url": badURL})
		if !res.IsError {
			t.Fatalf("expected transfer_file upload_url to reject %q", badURL)
		}
	}
}

func TestDesktopCuaInjectionAndModeValidation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", tmp)
	t.Setenv("ALLOW_GUI", "1")
	t.Setenv("ALLOW_SHELL", "0")
	t.Setenv("SECRET_KEY", "test-secret-cua")
	srv := server.New(core.NewRuntimeConfig(tmp))
	secretCtx := core.AuthContext{Kind: "secret-key", CallerID: "test"}

	// Unknown mode must be rejected before reaching PowerShell
	res := callToolJSON(t, srv, secretCtx, "desktop_inspect", map[string]any{
		"mode": "'; Write-Output PWNED; '",
	})
	if !res.IsError {
		t.Fatalf("expected desktop_inspect to reject invalid mode, got %+v", res)
	}

	// Unknown action must be rejected before reaching PowerShell
	res = callToolJSON(t, srv, secretCtx, "desktop_act", map[string]any{
		"action": "'; Write-Output PWNED; '",
	})
	if !res.IsError {
		t.Fatalf("expected desktop_act to reject invalid action, got %+v", res)
	}
}

func TestAuthClientIPSpoofingOAuthRedirectAndUICSRF(t *testing.T) {
	srv, _, secret := setupTestServer(t)
	h := srv.Handler()

	// 1. ClientIP must ignore spoofed CF-Connecting-IP / X-Forwarded-For from public TCP peer
	pubReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	pubReq.RemoteAddr = "198.51.100.42:54321"
	pubReq.Header.Set("CF-Connecting-IP", "203.0.113.9")
	pubReq.Header.Set("X-Forwarded-For", "203.0.113.8")
	if got := srv.Auth.ClientIP(pubReq); got != "198.51.100.42" {
		t.Fatalf("expected ClientIP to ignore spoofed headers from public peer, got %q", got)
	}

	// Loopback proxy peer should still be trusted
	proxyReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	proxyReq.RemoteAddr = "127.0.0.1:54321"
	proxyReq.Header.Set("CF-Connecting-IP", "203.0.113.9")
	if got := srv.Auth.ClientIP(proxyReq); got != "203.0.113.9" {
		t.Fatalf("expected ClientIP to trust CF-Connecting-IP from loopback proxy, got %q", got)
	}

	// 2. OAuth /oauth/token must reject omitted redirect_uri when bound during /oauth/authorize
	form := url.Values{
		"client_id":     {"test-client"},
		"redirect_uri":  {"https://client.example/cb"},
		"state":         {"st1"},
		"secret_key":    {secret},
		"approve":       {"1"},
	}
	authReq := httptest.NewRequest(http.MethodPost, "/oauth/authorize", strings.NewReader(form.Encode()))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /oauth/authorize, got %d: %s", authRec.Code, authRec.Body.String())
	}
	loc, _ := url.Parse(authRec.Header().Get("Location"))
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("expected authorization code in redirect location %q", authRec.Header().Get("Location"))
	}
	tokForm := url.Values{
		"grant_type": {"authorization_code"},
		"code":       {code},
		// redirect_uri intentionally omitted
	}
	tokReq := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	h.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when redirect_uri is omitted on /oauth/token, got %d: %s", tokRec.Code, tokRec.Body.String())
	}

	// 3. /api/ui/* OPTIONS must not emit wildcard Access-Control-Allow-Origin
	optReq := httptest.NewRequest(http.MethodOptions, "/api/ui/admin/config", nil)
	optRec := httptest.NewRecorder()
	h.ServeHTTP(optRec, optReq)
	if optRec.Header().Get("Access-Control-Allow-Origin") == "*" {
		t.Fatalf("expected /api/ui/* OPTIONS not to return wildcard Access-Control-Allow-Origin")
	}

	// 4. Cross-site cookie-authenticated POST to /api/ui/* must be blocked with 403
	loginBody, _ := json.Marshal(map[string]string{"key": secret})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/ui/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || len(loginRec.Result().Cookies()) == 0 {
		t.Fatalf("UI login failed: %d", loginRec.Code)
	}
	cookie := loginRec.Result().Cookies()[0]

	csrfReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", strings.NewReader(`{"enabledSkills":[]}`))
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfReq.AddCookie(cookie)
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-site cookie POST to /api/ui/*, got %d: %s", csrfRec.Code, csrfRec.Body.String())
	}
}
