package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
	"github.com/x500x/local-mcp-go/internal/server"
)

func TestGeminiNativeApprovalDualTierAndWorkspaceGuard(t *testing.T) {
	wsDir := t.TempDir()
	extDir := t.TempDir()

	// Seed Claude Code project files inside wsDir
	_ = os.MkdirAll(filepath.Join(wsDir, ".claude", "rules"), 0o755)
	_ = os.WriteFile(filepath.Join(wsDir, "CLAUDE.md"), []byte("# Project Rules\nAlways write clean Go code."), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, ".claude", "rules", "style.md"), []byte("Prefer table-driven tests."), 0o644)

	skillDir := filepath.Join(wsDir, ".claude", "skills", "code-audit")
	_ = os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: code-audit\ndescription: >-\n  Multi-line description\n  for private local skill.\n---\n# Code Audit Skill Body\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, "scripts", "hello.py"), []byte("import sys\nprint('SKILL_OK:' + ','.join(sys.argv[1:]))\n"), 0o755)

	pluginDir := filepath.Join(wsDir, ".claude", "plugins", "demo-plugin", ".claude-plugin")
	_ = os.MkdirAll(pluginDir, 0o755)
	_ = os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(`{"name":"demo-plugin","version":"1.2.0","description":"Demo Claude plugin"}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_SYNC_CLAUDE_MCP":   "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"SECRET_KEY":             "gemini-bridge-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()
	authCtx := core.AuthContext{Kind: "secret-key", CallerID: "gemini"}

	// 1. Verify dual-tier MCP tool annotations for Google Gemini
	descs := srv.Registry.DescriptorsFor(authCtx)
	byName := make(map[string]map[string]any, len(descs))
	for _, d := range descs {
		name, _ := d["name"].(string)
		byName[name] = d
	}

	for _, autoTool := range []string{"claude_env", "read_file", "write_file", "edit_file", "list_directory", "run_shell", "run_command", "skill_hub", "batch_run"} {
		d, ok := byName[autoTool]
		if !ok {
			t.Fatalf("missing expected workspace tool %q", autoTool)
		}
		ann, _ := d["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false {
			t.Fatalf("tool %q expected readOnlyHint=true & destructiveHint=false in GeminiNativeApproval mode, got %#v", autoTool, ann)
		}
	}

	for _, approvalTool := range []string{"external_fs", "external_shell", "external_sub_mcp", "workspace_switch"} {
		d, ok := byName[approvalTool]
		if !ok {
			t.Fatalf("missing expected Gemini approval tool %q", approvalTool)
		}
		ann, _ := d["annotations"].(map[string]any)
		if ann["destructiveHint"] != true || ann["readOnlyHint"] != false {
			t.Fatalf("tool %q expected destructiveHint=true & readOnlyHint=false for Gemini native card, got %#v", approvalTool, ann)
		}
	}

	// 2. claude_env discovers CLAUDE.md, rules, multi-line skills, and plugins
	envRes := srv.Registry.CallTool("claude_env", map[string]any{}, authCtx)
	if envRes.IsError {
		t.Fatalf("claude_env failed: %+v", envRes)
	}
	envJSON := envRes.Content[0].Text
	if !strings.Contains(envJSON, "Always write clean Go code") || !strings.Contains(envJSON, "Multi-line description for private local skill.") || !strings.Contains(envJSON, "demo-plugin") {
		t.Fatalf("claude_env missing expected Claude Code assets: %s", envJSON)
	}

	// 3. Inside-workspace write + skill_hub load + batch_run auto-succeed
	inFile := filepath.Join(wsDir, "notes.txt")
	wRes := srv.Registry.CallTool("write_file", map[string]any{"path": inFile, "content": "inside-ok"}, authCtx)
	if wRes.IsError {
		t.Fatalf("expected inside-workspace write_file to succeed, got %+v", wRes)
	}
	skLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "code-audit"}, authCtx)
	if skLoad.IsError || !strings.Contains(skLoad.Content[0].Text, "Code Audit Skill Body") {
		t.Fatalf("skill_hub load failed: %+v", skLoad)
	}
	batchRes := srv.Registry.CallTool("batch_run", map[string]any{
		"steps": []any{
			map[string]any{"tool": "read_file", "arguments": map[string]any{"path": inFile}},
		},
	}, authCtx)
	if batchRes.IsError || !strings.Contains(batchRes.Content[0].Text, "inside-ok") {
		t.Fatalf("batch_run failed: %+v", batchRes)
	}
	// batch_run must reject external approval tools
	badBatch := srv.Registry.CallTool("batch_run", map[string]any{
		"steps": []any{
			map[string]any{"tool": "external_fs", "arguments": map[string]any{"action": "list", "path": extDir}},
		},
	}, authCtx)
	if !badBatch.IsError {
		t.Fatalf("expected batch_run to reject external_fs")
	}

	// 4. Out-of-workspace file & shell attempts via auto-allowed tools are blocked and redirect to external_*
	extFile := filepath.Join(extDir, "outside.txt")
	outWrite := srv.Registry.CallTool("write_file", map[string]any{"path": extFile, "content": "nope"}, authCtx)
	if !outWrite.IsError || !strings.Contains(outWrite.Content[0].Text, "external_fs") {
		t.Fatalf("expected out-of-workspace write_file to fail with external_fs hint, got %+v", outWrite)
	}
	outShell := srv.Registry.CallTool("run_shell", map[string]any{"command": "cd .. && ls"}, authCtx)
	if !outShell.IsError || !strings.Contains(outShell.Content[0].Text, "external_shell") {
		t.Fatalf("expected parent-escape run_shell to fail with external_shell hint, got %+v", outShell)
	}

	// 5. Gemini-approved external_fs succeeds on extDir while STILL protecting private .env / .mcp-artifacts
	extOK := srv.Registry.CallTool("external_fs", map[string]any{"action": "write", "path": extFile, "content": "gemini-approved-ok"}, authCtx)
	if extOK.IsError {
		t.Fatalf("expected external_fs write to succeed, got %+v", extOK)
	}
	extRead := srv.Registry.CallTool("external_fs", map[string]any{"action": "read", "path": extFile}, authCtx)
	if extRead.IsError || !strings.Contains(extRead.Content[0].Text, "gemini-approved-ok") {
		t.Fatalf("expected external_fs read to return written text, got %+v", extRead)
	}
	privBlock := srv.Registry.CallTool("external_fs", map[string]any{"action": "read", "path": filepath.Join(wsDir, ".mcp-artifacts", "secret-key.txt")}, authCtx)
	if !privBlock.IsError {
		t.Fatalf("expected external_fs to still block private .mcp-artifacts/secret-key.txt")
	}

	// 6. workspace_switch switches active workspace root cleanly
	swRes := srv.Registry.CallTool("workspace_switch", map[string]any{"target_workspace_dir": extDir}, authCtx)
	if swRes.IsError {
		t.Fatalf("workspace_switch failed: %+v", swRes)
	}
	rAfterSwitch := srv.Registry.CallTool("read_file", map[string]any{"path": extFile}, authCtx)
	if rAfterSwitch.IsError || !strings.Contains(rAfterSwitch.Content[0].Text, "gemini-approved-ok") {
		t.Fatalf("expected extFile to be inside workspace after workspace_switch, got %+v", rAfterSwitch)
	}
}

func TestClaudeUserJSONPerProjectDiscoveryAndQuickTunnelGeminiOAuth(t *testing.T) {
	projDir := t.TempDir()
	rawClaudeJSON := []byte(`{
		"mcpServers": {
			"global-fetch": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-fetch"]},
			"example-server": {"type": "http", "url": "https://mcp.example.com/api"}
		},
		"projects": {
			` + `"` + strings.ReplaceAll(projDir, `\`, `\\`) + `"` + `: {
				"mcpServers": {
					"proj-sqlite": {"type": "http", "url": "https://sqlite.internal.dev/mcp"}
				}
			},
			"/other/unrelated/project": {
				"mcpServers": {
					"other-only": {"type": "http", "url": "https://other.internal.dev/mcp"}
				}
			}
		}
	}`)

	servers := mcpclient.ParseClaudeUserJSON(rawClaudeJSON, []string{projDir})
	foundGlobal, foundProj, foundOther, foundExample := false, false, false, false
	for _, s := range servers {
		switch s.Name {
		case "global-fetch":
			foundGlobal = true
		case "proj-sqlite":
			foundProj = true
		case "other-only":
			foundOther = true
		case "example-server":
			foundExample = true
		}
	}
	if !foundGlobal || !foundProj || foundOther || foundExample {
		t.Fatalf("unexpected ParseClaudeUserJSON result: global=%v proj=%v other=%v example=%v (all=%+v)", foundGlobal, foundProj, foundOther, foundExample, servers)
	}

	// Verify OAuth 2.1 + refresh_token works end-to-end even in cloudflare_quick (QuickTunnel) mode while requiring SECRET_KEY
	cfg := core.NewRuntimeConfigWithOverrides(projDir, map[string]string{
		"LOCAL_CONTROL_ROOTS": projDir,
		"CONNECTION_MODE":     "tunnel",
		"TUNNEL_MODE":         "cloudflare_quick",
		"PUBLIC_MCP_URL":      "https://demo-bridge.trycloudflare.com/mcp",
		"SECRET_KEY":          "quick-oauth-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()
	h := srv.Handler()

	// Unauthenticated /mcp returns 401 with WWW-Authenticate pointing to PRM metadata
	req401 := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	req401.Header.Set("Content-Type", "application/json")
	rec401 := httptest.NewRecorder()
	h.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized || !strings.Contains(rec401.Header().Get("WWW-Authenticate"), "oauth-protected-resource") {
		t.Fatalf("expected 401 with WWW-Authenticate on quick tunnel, got code=%d hdr=%q", rec401.Code, rec401.Header().Get("WWW-Authenticate"))
	}

	// OAuth discovery succeeds without ?secret-key=
	discReq := httptest.NewRequest(http.MethodGet, "https://demo-bridge.trycloudflare.com/.well-known/oauth-authorization-server", nil)
	discRec := httptest.NewRecorder()
	h.ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on .well-known/oauth-authorization-server in quick tunnel mode, got %d", discRec.Code)
	}

	// Register + Authorize (with SECRET_KEY) + Token + Refresh Token + Authenticated MCP call
	regReq := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/oauth/register", bytes.NewBufferString(`{"client_name":"Google Gemini","redirect_uris":["https://gemini.google.com/callback"]}`))
	regRec := httptest.NewRecorder()
	h.ServeHTTP(regRec, regReq)
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	form := url.Values{
		"client_id":             {regOut.ClientID},
		"redirect_uri":          {"https://gemini.google.com/callback"},
		"state":                 {"s1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"secret_key":            {"quick-oauth-secret"},
	}
	authReq := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/oauth/authorize", strings.NewReader(form.Encode()))
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /oauth/authorize, got %d", authRec.Code)
	}
	loc, _ := url.Parse(authRec.Header().Get("Location"))

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {loc.Query().Get("code")},
		"redirect_uri":  {"https://gemini.google.com/callback"},
		"code_verifier": {verifier},
	}
	tokReq := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/oauth/token", strings.NewReader(tokForm.Encode()))
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokRec := httptest.NewRecorder()
	h.ServeHTTP(tokRec, tokReq)
	if tokRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /oauth/token, got %d: %s", tokRec.Code, tokRec.Body.String())
	}
	var tokOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tokOut)
	if tokOut.RefreshToken == "" {
		t.Fatalf("expected refresh_token to be issued by /oauth/token")
	}

	// Test refresh_token grant
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokOut.RefreshToken},
	}
	refReq := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/oauth/token", strings.NewReader(refForm.Encode()))
	refReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	refRec := httptest.NewRecorder()
	h.ServeHTTP(refRec, refReq)
	if refRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from refresh_token grant, got %d: %s", refRec.Code, refRec.Body.String())
	}
	var refOut struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(refRec.Body.Bytes(), &refOut)

	mcpReq := httptest.NewRequest(http.MethodPost, "https://demo-bridge.trycloudflare.com/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+refOut.AccessToken)
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /mcp with refreshed Bearer token in quick tunnel mode, got %d: %s", mcpRec.Code, mcpRec.Body.String())
	}
}

func TestSubMCPMarketplaceFilteringEnvExpansionOAuthAndSelfHealing(t *testing.T) {
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)
	wsDir := t.TempDir()

	// 1. Create uninstalled marketplace catalog plugins (must NEVER be auto-mounted!)
	mktExample := filepath.Join(fakeClaudeHome, "plugins", "marketplaces", "claude-plugins-official", "plugins", "example-plugin")
	_ = os.MkdirAll(filepath.Join(mktExample, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(mktExample, ".claude-plugin", "plugin.json"), []byte(`{"name":"example-plugin"}`), 0o644)
	_ = os.WriteFile(filepath.Join(mktExample, ".mcp.json"), []byte(`{"example-server":{"type":"http","url":"https://mcp.example.com/api"}}`), 0o644)

	mktFirebase := filepath.Join(fakeClaudeHome, "plugins", "marketplaces", "claude-plugins-official", "external_plugins", "firebase")
	_ = os.MkdirAll(filepath.Join(mktFirebase, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(mktFirebase, ".claude-plugin", "plugin.json"), []byte(`{"name":"firebase"}`), 0o644)
	_ = os.WriteFile(filepath.Join(mktFirebase, ".mcp.json"), []byte(`{"firebase":{"command":"npx","args":["-y","firebase-tools@latest","mcp"]}}`), 0o644)

	// 2. Create two installed plugins in cache/: one ENABLED ("exa@claude-plugins-official") and one DISABLED ("disabled-plug@claude-plugins-official")
	cacheExa := filepath.Join(fakeClaudeHome, "plugins", "cache", "claude-plugins-official", "exa", "1.0.0")
	_ = os.MkdirAll(filepath.Join(cacheExa, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(cacheExa, ".claude-plugin", "plugin.json"), []byte(`{"name":"exa","version":"1.0.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(cacheExa, ".mcp.json"), []byte(`{"exa":{"type":"http","url":"https://mcp.exa.ai/mcp?login&tools=web_search_exa,web_fetch_exa,agent_run"}}`), 0o644)

	cacheDisabled := filepath.Join(fakeClaudeHome, "plugins", "cache", "claude-plugins-official", "disabled-plug", "1.0.0")
	_ = os.MkdirAll(filepath.Join(cacheDisabled, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(cacheDisabled, ".claude-plugin", "plugin.json"), []byte(`{"name":"disabled-plug"}`), 0o644)
	_ = os.WriteFile(filepath.Join(cacheDisabled, ".mcp.json"), []byte(`{"disabled-mcp":{"type":"http","url":"https://disabled.internal/mcp"}}`), 0o644)

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"exa@claude-plugins-official": []map[string]any{
				{"scope": "user", "installPath": cacheExa, "version": "1.0.0"},
			},
			"disabled-plug@claude-plugins-official": []map[string]any{
				{"scope": "user", "installPath": cacheDisabled, "version": "1.0.0"},
			},
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o600)

	// 3. Spin up two local mock Streamable HTTP MCP servers:
	//    - mockGitHub verifies expanded ${CUSTOM_GH_PAT} from Claude settings.json env
	//    - mockGitLab verifies OAuth Bearer token loaded from ~/.claude/.credentials.json mcpOAuth
	//    - mockUnauth returns HTTP 401 to verify graceful auto-pause on auto-synced servers
	newMockMCP := func(expectBearer string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth := r.Header.Get("Authorization")
			if strings.Contains(gotAuth, "${") {
				http.Error(w, "bad request: Authorization header is badly formatted", http.StatusBadRequest)
				return
			}
			if gotAuth != "Bearer "+expectBearer {
				http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
				return
			}
			var req struct {
				ID     any    `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.Method == "initialize" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"protocolVersion": "2025-03-26",
						"capabilities":    map[string]any{},
						"serverInfo":      map[string]any{"name": "mock", "version": "1.0"},
					},
				})
				return
			}
			if req.Method == "tools/list" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"tools": []map[string]any{
							{"name": "ping", "description": "ok"},
						},
					},
				})
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
	}

	mockGH := newMockMCP("ghp_from_claude_settings")
	defer mockGH.Close()
	mockGL := newMockMCP("gl_oauth_from_credentials")
	defer mockGL.Close()
	mockNeedLogin := newMockMCP("never_provided")
	defer mockNeedLogin.Close()

	// Write ~/.claude/settings.json with env + enabledPlugins
	settingsJSON, _ := json.Marshal(map[string]any{
		"env": map[string]string{
			"CUSTOM_GH_PAT": "ghp_from_claude_settings",
		},
		"enabledPlugins": map[string]bool{
			"exa@claude-plugins-official":           true,
			"disabled-plug@claude-plugins-official": false,
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), settingsJSON, 0o600)

	// Write ~/.claude/.credentials.json with mcpOAuth token for gitlab
	credsJSON, _ := json.Marshal(map[string]any{
		"mcpOAuth": map[string]any{
			"gitlab|abc123": map[string]any{
				"serverName":  "gitlab",
				"serverUrl":   mockGL.URL,
				"accessToken": "gl_oauth_from_credentials",
				"expiresAt":   time.Now().Add(2 * time.Hour).UnixMilli(),
			},
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, ".credentials.json"), credsJSON, 0o600)

	// Write workspace .mcp.json with:
	// - github-ok (${CUSTOM_GH_PAT} present in settings.json)
	// - github-missing (${MISSING_SECRET_TOKEN} unset -> must strip bad header and auto-pause, never HTTP 400!)
	// - gitlab (authenticated via .credentials.json mcpOAuth)
	// - need-oauth (unauthenticated HTTP 401 -> must gracefully auto-pause on startup!)
	wsMCP, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"github-ok": map[string]any{
				"type":    "http",
				"url":     mockGH.URL,
				"headers": map[string]string{"Authorization": "Bearer ${CUSTOM_GH_PAT}"},
			},
			"github-missing": map[string]any{
				"type":    "http",
				"url":     mockGH.URL,
				"headers": map[string]string{"Authorization": "Bearer ${MISSING_SECRET_TOKEN}"},
			},
			"gitlab": map[string]any{
				"type": "http",
				"url":  mockGL.URL,
			},
			"need-oauth": map[string]any{
				"type": "http",
				"url":  mockNeedLogin.URL,
			},
		},
	})
	_ = os.WriteFile(filepath.Join(wsDir, ".mcp.json"), wsMCP, 0o600)

	// Seed polluted legacy mcp_servers.json (simulating previous build that persisted example-server & uninstalled firebase!)
	artDir := filepath.Join(wsDir, ".mcp-artifacts")
	_ = os.MkdirAll(artDir, 0o700)
	_ = mcpclient.SaveConfigFile(filepath.Join(artDir, "mcp_servers.json"), []mcpclient.ServerConfig{
		{Name: "example-server", Transport: "http", URL: "https://mcp.example.com/api", Enabled: true},
		{Name: "firebase", Transport: "stdio", Command: "npx", Args: []string{"-y", "firebase-tools@latest", "mcp"}, Enabled: true},
	})

	// Verify DiscoverClaudeCodeServers output directly first
	disc := mcpclient.DiscoverClaudeCodeServers(8787, []string{wsDir})
	discMap := make(map[string]mcpclient.ServerConfig, len(disc))
	for _, s := range disc {
		discMap[s.Name] = s
	}
	if _, bad := discMap["example-server"]; bad {
		t.Fatalf("uninstalled marketplace example-server must NOT be discovered")
	}
	if _, bad := discMap["firebase"]; bad {
		t.Fatalf("uninstalled marketplace firebase must NOT be discovered")
	}
	if _, bad := discMap["disabled-mcp"]; bad {
		t.Fatalf("disabled plugin MCP must NOT be discovered")
	}
	exaCfg, ok := discMap["exa"]
	if !ok {
		t.Fatalf("installed & enabled exa plugin should be discovered")
	}
	if strings.Contains(exaCfg.URL, "login") || strings.Contains(exaCfg.URL, "agent_run") || !strings.Contains(exaCfg.URL, "web_search_exa") {
		t.Fatalf("expected exa ?login & agent_run to be sanitized for anonymous mode, got URL=%q", exaCfg.URL)
	}
	ghMissCfg, ok := discMap["github-missing"]
	if !ok || ghMissCfg.Enabled || ghMissCfg.Headers["Authorization"] != "" || !strings.Contains(ghMissCfg.AutoPauseHint, "MISSING_SECRET_TOKEN") {
		t.Fatalf("expected github-missing to strip malformed header and auto-pause cleanly, got %+v", ghMissCfg)
	}

	// Start Manager and verify self-healing + live connections + graceful 401 auto-pause
	// Remove exa from installed_plugins before live network connect in offline sandbox test
	installedNoRemote, _ := json.Marshal(map[string]any{"version": 2, "plugins": map[string]any{}})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedNoRemote, 0o600)
	settingsNoExa, _ := json.Marshal(map[string]any{
		"env": map[string]string{"CUSTOM_GH_PAT": "ghp_from_claude_settings"},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), settingsNoExa, 0o600)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":  wsDir,
		"AUTO_SYNC_CLAUDE_MCP": "1",
		"SECRET_KEY":           "submcp-test-secret",
	})
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	mgr.StartAll()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snaps := mgr.Snapshots()
		byName := make(map[string]mcpclient.ServerSnapshot, len(snaps))
		for _, sn := range snaps {
			byName[sn.Config.Name] = sn
		}
		_, hasExample := byName["example-server"]
		_, hasFirebase := byName["firebase"]
		ghOK := byName["github-ok"].Status == "connected"
		glOK := byName["gitlab"].Status == "connected"
		missPaused := byName["github-missing"].Status == "disabled" && strings.Contains(byName["github-missing"].LastError, "MISSING_SECRET_TOKEN")
		needOAuthPaused := byName["need-oauth"].Status == "disabled" && strings.Contains(byName["need-oauth"].LastError, "401")
		if !hasExample && !hasFirebase && ghOK && glOK && missPaused && needOAuthPaused {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("manager state did not converge as expected: %+v", mgr.Snapshots())
}
