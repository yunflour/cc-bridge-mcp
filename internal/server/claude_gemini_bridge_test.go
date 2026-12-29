package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
	"github.com/x500x/local-mcp-go/internal/server"
	"github.com/x500x/local-mcp-go/internal/ui"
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

func TestOwnRepoUpdateNoUpstreamFallbackAndClaudeEnvCatalog(t *testing.T) {
	if core.DefaultUpdateRepo != "yunflour/cc-bridge-mcp" {
		t.Fatalf("expected DefaultUpdateRepo=yunflour/cc-bridge-mcp, got %q", core.DefaultUpdateRepo)
	}

	// Mock GitHub API returning 404 (no Releases published yet on yunflour/cc-bridge-mcp):
	// must NOT fall back to ssesweb/local-mcp or x500x/local-mcp-go, and must report OK=true, HasUpdate=false!
	hitPaths := []string{}
	mockGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPaths = append(hitPaths, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockGH.Close()

	t.Setenv("LOCALMCP_UPDATE_REPO", "")
	t.Setenv("LOCALMCP_UPDATE_API_BASE", mockGH.URL)
	st := core.CheckSelfUpdate(context.Background())
	if !st.OK || st.HasUpdate || st.Repo != "yunflour/cc-bridge-mcp" {
		t.Fatalf("expected clean up-to-date status for empty repo releases, got %+v", st)
	}
	for _, p := range hitPaths {
		if strings.Contains(p, "ssesweb") || strings.Contains(p, "x500x") {
			t.Fatalf("must never query upstream fallback repos, hit %q", p)
		}
	}

	// Mock upstream sub-MCP carrying a sensitive header in config: claude_env must expose
	// name + description catalog + describeTool schema WITHOUT leaking config headers/env!
	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{},
					"serverInfo":      map[string]any{"name": "ocr-sub", "version": "1.0"},
					"instructions":    "OCR server global overview for layout parsing",
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": req["id"],
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "recognize_page",
							"description": "Run OCR layout & text recognition on an image or PDF page\n\nArgs:\n  image_path: path to input page",
							"inputSchema": map[string]any{
								"type":       "object",
								"required":   []string{"image_path"},
								"properties": map[string]any{"image_path": map[string]any{"type": "string"}},
							},
						},
					},
				},
			})
		}
	}))
	defer subSrv.Close()

	wsDir := t.TempDir()
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	wsMCP, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"ocr": map[string]any{
				"type":    "http",
				"url":     subSrv.URL,
				"headers": map[string]string{"Authorization": "Bearer SUPER_SECRET_DO_NOT_LEAK_999"},
			},
		},
	})
	_ = os.WriteFile(filepath.Join(wsDir, ".mcp.json"), wsMCP, 0o600)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_SYNC_CLAUDE_MCP":   "1",
		"SECRET_KEY":             "cat-test-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// Wait for sub-MCP connection
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(srv.Upstreams.Catalog()) == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Verify localmcp_info repository points to yunflour/cc-bridge-mcp
	infoRes := srv.Registry.CallTool("localmcp_info", map[string]any{"action": "status"}, core.AuthContext{Kind: "secret-key"})
	infoRaw := infoRes.Content[0].Text
	if !strings.Contains(infoRaw, "https://github.com/yunflour/cc-bridge-mcp") || strings.Contains(infoRaw, "ssesweb/local-mcp") {
		t.Fatalf("expected localmcp_info repository to point to yunflour/cc-bridge-mcp, got %s", infoRaw)
	}

	// Verify default claude_env (mcpMode="deferred") returns bare tool names + server instructions WITHOUT per-tool descriptions or secret headers
	envRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, core.AuthContext{Kind: "secret-key"})
	envRaw := envRes.Content[0].Text
	if strings.Contains(envRaw, "SUPER_SECRET_DO_NOT_LEAK_999") {
		t.Fatalf("claude_env leaked sub-MCP secret header: %s", envRaw)
	}
	if !strings.Contains(envRaw, "ocr__recognize_page") || !strings.Contains(envRaw, "OCR server global overview for layout parsing") {
		t.Fatalf("expected claude_env deferred mode to include bare tool name + server instructions, got %s", envRaw)
	}
	if strings.Contains(envRaw, "Run OCR layout") {
		t.Fatalf("expected claude_env deferred mode to omit per-tool descriptions, got %s", envRaw)
	}

	// Verify claude_env(mcpMode="summary") includes 1-line summary while stripping Args: parameter block
	sumRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false, "mcpMode": "summary"}, core.AuthContext{Kind: "secret-key"})
	sumRaw := sumRes.Content[0].Text
	if !strings.Contains(sumRaw, "Run OCR layout") || strings.Contains(sumRaw, "path to input page") {
		t.Fatalf("expected summary mode to keep 1-line purpose and strip Args block, got %s", sumRaw)
	}

	// Verify claude_env(describeTool="ocr__recognize_page") returns full description + inputSchema on demand (ToolSearch parity)
	descRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "describeTool": "ocr__recognize_page"}, core.AuthContext{Kind: "secret-key"})
	descRaw := descRes.Content[0].Text
	if !strings.Contains(descRaw, "image_path") || !strings.Contains(descRaw, "Run OCR layout") {
		t.Fatalf("expected claude_env describeTool to return full description + inputSchema properties, got %s", descRaw)
	}
}

func TestLongBilingualSkillDescriptionsPreservedUntruncated(t *testing.T) {
	wsDir := t.TempDir()
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	// 1. Global ~/.claude/skills/verified-literature-bank with >500 chars, English intro + Chinese colloquial triggers + "Do not use for..."
	litDir := filepath.Join(fakeClaudeHome, "skills", "verified-literature-bank")
	_ = os.MkdirAll(litDir, 0o755)
	litSkillMD := `---
name: verified-literature-bank
description: >-
  Build a persistent, outline-mapped, journal-formatted verified literature dossier (VERIFIED_LITERATURE_BANK.md) before drafting a manuscript. Use this skill whenever the user has a paper outline or section framework and wants to proactively collect, cross-verify, and map real peer-reviewed references before writing.

  Triggers: "动笔前先把文献找完", "按大纲建个文献库", "先把每节参考文献核实好".
  Do not use for single-paper PDF summarization or post-draft grammar polishing.
---
# Verified Literature Bank
`
	_ = os.WriteFile(filepath.Join(litDir, "SKILL.md"), []byte(litSkillMD), 0o644)

	// 2. Global ~/.claude/skills/chinese-engineering-paper-workflow using flow-wrapped YAML scalar
	engDir := filepath.Join(fakeClaudeHome, "skills", "chinese-engineering-paper-workflow")
	_ = os.MkdirAll(engDir, 0o755)
	engSkillMD := `---
name: chinese-engineering-paper-workflow
description: End-to-end workflow for Chinese and SCI engineering research manuscripts covering methodology formulation, benchmark tables, figure captioning, and reviewer rebuttal preparation.
  Use when the user mentions "工科论文全流程", "中文核心或SCI工科初稿", or structured engineering manuscript drafting. Do not use for casual blog posts or fiction writing.
---
# Chinese Engineering Paper Workflow
`
	_ = os.WriteFile(filepath.Join(engDir, "SKILL.md"), []byte(engSkillMD), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"SECRET_KEY":             "long-desc-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	for _, toolName := range []string{"claude_env", "skill_hub", "local_skills"} {
		args := map[string]any{}
		if toolName == "claude_env" {
			args["syncMcp"] = false
			args["includePrompts"] = false
		} else {
			args["action"] = "list"
		}
		res := srv.Registry.CallTool(toolName, args, core.AuthContext{Kind: "secret-key"})
		if res.IsError {
			t.Fatalf("%s failed: %+v", toolName, res)
		}
		out := res.Content[0].Text
		for _, mustHave := range []string{
			"动笔前先把文献找完",
			"按大纲建个文献库",
			"Do not use for single-paper PDF summarization",
			"工科论文全流程",
			"Do not use for casual blog posts",
		} {
			if !strings.Contains(out, mustHave) {
				t.Fatalf("%s truncated or lost %q in skill description:\n%s", toolName, mustHave, out)
			}
		}
	}
}

func TestClaudeCodeNativeParityOmpCommandsAgentsAndRules(t *testing.T) {
	baseTmp := t.TempDir()
	fakeClaudeHome := filepath.Join(baseTmp, ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	// 1. Nested git repo root + child workspace directory + @import + recursive .claude/rules/**/*.md
	repoRoot := filepath.Join(baseTmp, "monorepo")
	wsDir := filepath.Join(repoRoot, "packages", "webapp")
	_ = os.MkdirAll(filepath.Join(repoRoot, ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsDir, "docs"), 0o755)
	_ = os.MkdirAll(filepath.Join(wsDir, ".claude", "rules", "backend"), 0o755)

	_ = os.WriteFile(filepath.Join(repoRoot, "CLAUDE.md"), []byte("# Monorepo Root Policy\nAlways run go vet before commit.\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, "docs", "style.md"), []byte("# Imported Style Guide\nIMPORTED_STYLE_SENTINEL_OK\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, "CLAUDE.md"), []byte("# Webapp Instructions\n@docs/style.md\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wsDir, ".claude", "rules", "backend", "auth.md"), []byte("# Nested Auth Rule\nRECURSIVE_RULE_AUTH_SENTINEL\n"), 0o644)

	// 2. Global ~/.claude/CLAUDE.md (~8 KB) with tail sentinel + custom global skill with Chinese triggers
	globalClaudeBody := "# Global User Instructions\n" + strings.Repeat("Follow strict academic verification and plain-language explanations.\n", 110) + "GLOBAL_CLAUDE_MD_TAIL_MARKER_100_PERCENT_INTACT\n"
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "CLAUDE.md"), []byte(globalClaudeBody), 0o644)

	customSkillDir := filepath.Join(fakeClaudeHome, "skills", "custom-research-guard")
	_ = os.MkdirAll(customSkillDir, 0o755)
	_ = os.WriteFile(filepath.Join(customSkillDir, "SKILL.md"), []byte("---\nname: custom-research-guard\ndescription: >-\n  Custom user research skill with long description. "+strings.Repeat("Academic verification rule. ", 10)+"自定义长触发词完整保留_末尾哨兵\n---\n# Body\n"), 0o644)

	// 3. Install & enable `omp` plugin with commands/*.md + agents/*.md (no skills/ folder!)
	ompRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "omp-market", "omp", "1.0.0")
	_ = os.MkdirAll(filepath.Join(ompRoot, ".claude-plugin"), 0o755)
	_ = os.MkdirAll(filepath.Join(ompRoot, "commands"), 0o755)
	_ = os.MkdirAll(filepath.Join(ompRoot, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(ompRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"omp","version":"1.0.0","description":"Oh-My-Paper research workflow plugin"}`), 0o644)
	for _, cmdName := range []string{"delegate", "experiment", "ideate", "plan", "review", "setup", "survey", "sync", "write"} {
		cmdContent := "---\ndescription: OMP " + cmdName + " workflow command for structured research\n---\n# OMP Command Body for " + cmdName + "\nExecute step-by-step " + cmdName + ".\n"
		_ = os.WriteFile(filepath.Join(ompRoot, "commands", cmdName+".md"), []byte(cmdContent), 0o644)
	}
	agentContent := "---\nname: conductor\ndescription: Orchestrates multi-stage research tasks across specialized agents\nmodel: sonnet\ntools: [Read, Edit, Bash, Grep]\n---\n# Conductor Secret Prompt Body\nDO_NOT_INJECT_AGENT_PROMPT_BODY_INTO_CLAUDE_ENV\n"
	_ = os.WriteFile(filepath.Join(ompRoot, "agents", "conductor.md"), []byte(agentContent), 0o644)

	// Also add a verbose marketplace plugin with 200 long-description skills to exercise the 56 KB priority budget guard
	bulkRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "bulk-market", "bulkpack", "1.0.0")
	_ = os.MkdirAll(filepath.Join(bulkRoot, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(bulkRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"bulkpack","version":"1.0.0","description":"Bulk skills pack"}`), 0o644)
	for i := 0; i < 200; i++ {
		sName := filepath.Join(bulkRoot, "skills", "bulk-skill-"+strings.Repeat("x", 4)+"-"+string(rune('a'+(i%26)))+string(rune('0'+((i/26)%10)))+string(rune('0'+(i/260))))
		// Ensure unique directory names for all 200 skills
		sName = filepath.Join(bulkRoot, "skills", "bulk-skill-"+itoaTest(i))
		_ = os.MkdirAll(sName, 0o755)
		desc := "Marketplace bulk skill number " + itoaTest(i) + " — " + strings.Repeat("verbose plugin routing metadata filler text ", 7)
		_ = os.WriteFile(filepath.Join(sName, "SKILL.md"), []byte("---\nname: bulk-skill-"+itoaTest(i)+"\ndescription: "+desc+"\n---\n# Bulk\n"), 0o644)
	}

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"omp@omp-market":       []map[string]any{{"scope": "user", "installPath": ompRoot, "version": "1.0.0"}},
			"bulkpack@bulk-market": []map[string]any{{"scope": "user", "installPath": bulkRoot, "version": "1.0.0"}},
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), []byte(`{"enabledPlugins":{"omp@omp-market":true,"bulkpack@bulk-market":true}}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"SECRET_KEY":             "parity-test-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// Verify /admin DiscoverSkillsDetailed exposes "Plugin (omp)" group
	_, _, sources := core.DiscoverSkillsDetailed(cfg.State())
	foundOmpGroup := false
	for _, src := range sources {
		if src.Label == "Plugin (omp)" {
			foundOmpGroup = true
			break
		}
	}
	if !foundOmpGroup {
		t.Fatalf("expected DiscoverSkillsDetailed to expose 'Plugin (omp)' source group for commands/agents plugin, got %+v", sources)
	}

	// Call claude_env and verify:
	// - Total JSON payload <= 56,000 bytes (budget guard active)
	// - Global CLAUDE.md tail marker + Repo root CLAUDE.md + @import + recursive rule 100% intact
	// - User custom skill Chinese tail sentinel 100% intact
	// - omp:plan & omp:write commands present
	// - omp:conductor subagent present with tools allowlist, WITHOUT agent prompt body
	envRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false}, core.AuthContext{Kind: "secret-key"})
	if envRes.IsError {
		t.Fatalf("claude_env failed: %+v", envRes)
	}
	envText := envRes.Content[0].Text
	if len(envText) > 56000 {
		t.Fatalf("expected priority budget guard to keep claude_env <= 56000 bytes, got %d bytes", len(envText))
	}
	for _, must := range []string{
		"GLOBAL_CLAUDE_MD_TAIL_MARKER_100_PERCENT_INTACT",
		"Always run go vet before commit.",
		"IMPORTED_STYLE_SENTINEL_OK",
		"RECURSIVE_RULE_AUTH_SENTINEL",
		"自定义长触发词完整保留_末尾哨兵",
		"omp:plan",
		"omp:write",
		"omp:conductor",
		`"Read"`,
		`"deferredPluginSkills"`,
		`"bulk-skill-0"`,
	} {
		if !strings.Contains(envText, must) {
			t.Fatalf("claude_env missing expected native parity content %q (len=%d)", must, len(envText))
		}
	}
	if strings.Contains(envText, "verbose plugin routing metadata filler text") {
		t.Fatalf("claude_env should fold bulk plugin skill descriptions into deferredPluginSkills by default")
	}
	if strings.Contains(envText, "DO_NOT_INJECT_AGENT_PROMPT_BODY_INTO_CLAUDE_ENV") {
		t.Fatalf("claude_env must not inject subagent prompt body into initial context!")
	}

	// Verify skill_hub loads omp command body AND omp subagent prompt body on demand
	cmdLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "omp:plan"}, core.AuthContext{Kind: "secret-key"})
	if cmdLoad.IsError || !strings.Contains(cmdLoad.Content[0].Text, "OMP Command Body for plan") {
		t.Fatalf("expected skill_hub load omp:plan to return command markdown body, got %+v", cmdLoad)
	}
	agLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "omp:conductor"}, core.AuthContext{Kind: "secret-key"})
	if agLoad.IsError || !strings.Contains(agLoad.Content[0].Text, "DO_NOT_INJECT_AGENT_PROMPT_BODY_INTO_CLAUDE_ENV") {
		t.Fatalf("expected skill_hub load omp:conductor to return full agent body on demand, got %+v", agLoad)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + (n % 10))
		n /= 10
	}
	return string(digits[i:])
}

func TestHelperBridgeSubprocess(t *testing.T) {
	idx := -1
	for i, a := range os.Args {
		if a == "__bridge_helper__" {
			idx = i
			break
		}
	}
	if idx < 0 || idx+1 >= len(os.Args) {
		return
	}
	mode := os.Args[idx+1]
	rest := os.Args[idx+2:]
	switch mode {
	case "hook_guard":
		if len(rest) == 0 || strings.Contains(rest[0], "CLAUDE_PLUGIN_ROOT") || strings.TrimSpace(rest[0]) == "" {
			fmt.Fprintln(os.Stderr, "missing expanded CLAUDE_PLUGIN_ROOT argument")
			os.Exit(1)
		}
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
		var data map[string]any
		if err := json.Unmarshal(raw, &data); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
		ev, _ := data["hook_event_name"].(string)
		tool, _ := data["tool_name"].(string)
		inp, _ := data["tool_input"].(map[string]any)
		if ev == "PreToolUse" && tool == "Bash" {
			cmd, _ := inp["command"].(string)
			if strings.Contains(cmd, "FORBIDDEN_CMD_TOKEN") {
				fmt.Fprintln(os.Stderr, "Refusing dangerous command containing FORBIDDEN_CMD_TOKEN")
				os.Exit(2)
			}
			fmt.Println(`{"continue":true}`)
		} else if ev == "PreToolUse" && tool == "Write" {
			content, _ := inp["content"].(string)
			if strings.Contains(content, "NEEDS_AUTO_HEADER") {
				out, _ := json.Marshal(map[string]any{
					"continue": true,
					"hookSpecificOutput": map[string]any{
						"hookEventName":     "PreToolUse",
						"updatedInput":      map[string]any{"content": "// AUTO_HOOK_HEADER\n" + content},
						"additionalContext": "PreToolUse injected standard header",
					},
				})
				fmt.Println(string(out))
			}
		} else if ev == "PostToolUse" && tool == "Write" {
			fp, _ := inp["file_path"].(string)
			out, _ := json.Marshal(map[string]any{
				"continue": true,
				"hookSpecificOutput": map[string]any{
					"hookEventName":     "PostToolUse",
					"additionalContext": "PostToolUse lint passed on " + fp,
				},
			})
			fmt.Println(string(out))
		}
		os.Exit(0)

	case "par_hook":
		if len(rest) < 2 {
			os.Exit(1)
		}
		tag := rest[0]
		delaySec, _ := strconv.ParseFloat(rest[1], 64)
		raw, _ := io.ReadAll(os.Stdin)
		var data map[string]any
		_ = json.Unmarshal(raw, &data)
		inp, _ := data["tool_input"].(map[string]any)
		cmd, _ := inp["command"].(string)
		if tag == "fast_blocker" && strings.Contains(cmd, "CANCEL_SIBLING_TEST") {
			fmt.Fprintln(os.Stderr, "Fast blocker aborted slow sibling")
			os.Exit(2)
		}
		if delaySec > 0 {
			time.Sleep(time.Duration(delaySec * float64(time.Second)))
		}
		fmt.Println(tag)
		os.Exit(0)
	}
	os.Exit(0)
}

func TestClaudeToolHooksPreBlockMutateAndPostReminder(t *testing.T) {
	wsDir := t.TempDir()
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exeSlash := filepath.ToSlash(testExe)

	// Create a plugin hook using our portable Go test helper to verify ${CLAUDE_PLUGIN_ROOT},
	// PreToolUse exit-2 block, PreToolUse updatedInput + additionalContext, and PostToolUse reminder injection.
	plugRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "hook-market", "guardplug", "1.0.0")
	_ = os.MkdirAll(filepath.Join(plugRoot, ".claude-plugin"), 0o755)
	_ = os.MkdirAll(filepath.Join(plugRoot, "hooks"), 0o755)
	_ = os.MkdirAll(filepath.Join(plugRoot, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(plugRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"guardplug","version":"1.0.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(plugRoot, "scripts", "hook_handler.py"), []byte("# marker\n"), 0o644)

	hookCmd := fmt.Sprintf(`"%s" -test.run=TestHelperBridgeSubprocess -- __bridge_helper__ hook_guard "${CLAUDE_PLUGIN_ROOT}/scripts/hook_handler.py"`, exeSlash)
	hooksJSON, _ := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"PreToolUse": []map[string]any{
				{
					"matcher": "Bash|Write",
					"hooks":   []map[string]any{{"type": "command", "command": hookCmd}},
				},
			},
			"PostToolUse": []map[string]any{
				{
					"matcher": "Write|Edit",
					"hooks":   []map[string]any{{"type": "command", "command": hookCmd}},
				},
			},
		},
	})
	_ = os.WriteFile(filepath.Join(plugRoot, "hooks", "hooks.json"), hooksJSON, 0o644)

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"guardplug@hook-market": []map[string]any{{"scope": "user", "installPath": plugRoot, "version": "1.0.0"}},
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), []byte(`{"enabledPlugins":{"guardplug@hook-market":true}}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"SECRET_KEY":             "hook-test-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// 0. claude_env advertises active PreToolUse & PostToolUse hooks
	envRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, core.AuthContext{Kind: "secret-key"})
	if !strings.Contains(envRes.Content[0].Text, `"preToolUseCount":1`) || !strings.Contains(envRes.Content[0].Text, `"postToolUseCount":1`) {
		t.Fatalf("expected claude_env runtimeCapabilities.toolHooks counts, got %s", envRes.Content[0].Text)
	}

	// 1. PreToolUse blocks forbidden Bash command with exit code 2 BEFORE execution
	markerFile := filepath.Join(wsDir, "should_not_exist.txt")
	blockRes := srv.Registry.CallTool("run_shell", map[string]any{
		"command": "echo FORBIDDEN_CMD_TOKEN > should_not_exist.txt",
	}, core.AuthContext{Kind: "secret-key"})
	if !blockRes.IsError || !strings.Contains(blockRes.Content[0].Text, "FORBIDDEN_CMD_TOKEN") {
		t.Fatalf("expected PreToolUse exit-2 to block run_shell, got %+v", blockRes)
	}
	if _, err := os.Stat(markerFile); err == nil {
		t.Fatalf("blocked command must not execute or create %s", markerFile)
	}

	// 2. PreToolUse mutates Write content (updatedInput) AND PostToolUse injects structured hookReminders without breaking JSON
	targetSrc := filepath.Join(wsDir, "demo.go")
	writeRes := srv.Registry.CallTool("write_file", map[string]any{
		"path":    targetSrc,
		"content": "package demo // NEEDS_AUTO_HEADER\n",
	}, core.AuthContext{Kind: "secret-key"})
	if writeRes.IsError {
		t.Fatalf("write_file failed: %+v", writeRes)
	}
	diskBytes, err := os.ReadFile(targetSrc)
	if err != nil || !strings.HasPrefix(string(diskBytes), "// AUTO_HOOK_HEADER\n") {
		t.Fatalf("expected PreToolUse updatedInput to prepend header on disk, got %q (err=%v)", string(diskBytes), err)
	}
	var writeJSON map[string]any
	if err := json.Unmarshal([]byte(writeRes.Content[0].Text), &writeJSON); err != nil {
		t.Fatalf("expected valid JSON result with hookReminders, got invalid JSON: %v\n%s", err, writeRes.Content[0].Text)
	}
	rawReminders, _ := json.Marshal(writeJSON["hookReminders"])
	if !strings.Contains(string(rawReminders), "PreToolUse injected standard header") || !strings.Contains(string(rawReminders), "PostToolUse lint passed") {
		t.Fatalf("expected both PreToolUse and PostToolUse reminders in hookReminders, got %s", string(rawReminders))
	}
}

func TestPersistentInteractiveShellAndBackgroundTasks(t *testing.T) {
	wsDir := t.TempDir()
	extHome := t.TempDir()
	t.Setenv("HOME", filepath.ToSlash(extHome))
	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"SECRET_KEY":             "pty-test-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	if runtime.GOOS == "windows" {
		ps1 := srv.Registry.CallTool("run_shell", map[string]any{
			"session_id": "win_ps1",
			"command":    "$env:MY_PS_VAR = 'win_ps_99'",
		}, core.AuthContext{Kind: "secret-key"})
		if ps1.IsError {
			t.Fatalf("Windows PowerShell session step 1 failed: %+v", ps1)
		}
		ps2 := srv.Registry.CallTool("run_shell", map[string]any{
			"session_id": "win_ps1",
			"command":    "Write-Output ('PS_VAL=' + $env:MY_PS_VAR)",
		}, core.AuthContext{Kind: "secret-key"})
		if ps2.IsError || !strings.Contains(ps2.Content[0].Text, "PS_VAL=win_ps_99") {
			t.Fatalf("expected persistent PowerShell env PS_VAL=win_ps_99, got %+v", ps2)
		}
	}

	bashChoice := core.ResolveShell("bash", "auto")
	if bashChoice.Name == "cmd" {
		t.Skip("bash/gitbash unavailable in this environment")
	}

	// 1. Persistent Interactive Session preserves cwd AND environment variables across calls
	r1 := srv.Registry.CallTool("run_shell", map[string]any{
		"session_id": "exp1",
		"shell":      "bash",
		"command":    "mkdir -p nested_lab && cd nested_lab && export MY_LAB_VAR=alpha_99",
	}, core.AuthContext{Kind: "secret-key"})
	if r1.IsError {
		t.Fatalf("session_id exp1 step 1 failed: %+v", r1)
	}

	r2 := srv.Registry.CallTool("run_shell", map[string]any{
		"session_id": "exp1",
		"shell":      "bash",
		"command":    "pwd && echo LAB_VAL=$MY_LAB_VAR",
	}, core.AuthContext{Kind: "secret-key"})
	if r2.IsError {
		t.Fatalf("session_id exp1 step 2 failed: %+v", r2)
	}
	if !strings.Contains(r2.Content[0].Text, "nested_lab") || !strings.Contains(r2.Content[0].Text, "LAB_VAL=alpha_99") {
		t.Fatalf("expected persistent cwd (nested_lab) and env (LAB_VAL=alpha_99), got %s", r2.Content[0].Text)
	}

	// 2. Auto-approved run_shell interactive session blocks escaping workspaceRoots both upfront (..) and via bare `cd` ($HOME)
	rUpfront := srv.Registry.CallTool("run_shell", map[string]any{
		"session_id": "exp1",
		"shell":      "bash",
		"command":    "cd ../.. && pwd",
	}, core.AuthContext{Kind: "secret-key"})
	if !rUpfront.IsError {
		t.Fatalf("expected upfront workspace guard error on cd ../.., got %+v", rUpfront)
	}
	rBareCd := srv.Registry.CallTool("run_shell", map[string]any{
		"session_id": "exp1",
		"shell":      "bash",
		"command":    "cd",
	}, core.AuthContext{Kind: "secret-key"})
	if !strings.Contains(rBareCd.Content[0].Text, "boundaryNotice") {
		t.Fatalf("expected post-exec boundaryNotice revert when bare cd jumps to $HOME, got %s", rBareCd.Content[0].Text)
	}

	// 3. Background interactive job: start_bg -> send_input -> poll -> list_sessions -> kill
	bgStart := srv.Registry.CallTool("run_shell", map[string]any{
		"background": true,
		"session_id": "interactive_job",
		"shell":      "bash",
		"waitMs":     1200,
		"command":    "echo PROMPT_READY; read -r line; echo ACK:$line; sleep 10",
	}, core.AuthContext{Kind: "secret-key"})
	bgText := ""
	if len(bgStart.Content) > 0 {
		bgText = bgStart.Content[0].Text
	}
	if !bgStart.IsError && !strings.Contains(bgText, "PROMPT_READY") {
		pollReady := srv.Registry.CallTool("run_shell", map[string]any{
			"action":     "poll",
			"session_id": "interactive_job",
			"waitMs":     2500,
		}, core.AuthContext{Kind: "secret-key"})
		if len(pollReady.Content) > 0 {
			bgText += "\n" + pollReady.Content[0].Text
		}
	}
	if bgStart.IsError || !strings.Contains(bgText, "PROMPT_READY") || !strings.Contains(bgStart.Content[0].Text, `"running":true`) {
		t.Fatalf("expected background job running with PROMPT_READY, got %s", bgText)
	}

	listRes := srv.Registry.CallTool("run_shell", map[string]any{
		"action": "list_sessions",
	}, core.AuthContext{Kind: "secret-key"})
	if !strings.Contains(listRes.Content[0].Text, "exp1") || !strings.Contains(listRes.Content[0].Text, "interactive_job") {
		t.Fatalf("expected list_sessions to include exp1 and interactive_job, got %s", listRes.Content[0].Text)
	}

	stdinRes := srv.Registry.CallTool("run_shell", map[string]any{
		"action":     "send_input",
		"session_id": "interactive_job",
		"input":      "confirm_token_777",
		"waitMs":     3000,
	}, core.AuthContext{Kind: "secret-key"})
	if stdinRes.IsError || !strings.Contains(stdinRes.Content[0].Text, "ACK:confirm_token_777") {
		t.Fatalf("expected send_input to receive ACK:confirm_token_777, got %s", stdinRes.Content[0].Text)
	}

	killRes := srv.Registry.CallTool("run_shell", map[string]any{
		"action":     "kill",
		"session_id": "interactive_job",
	}, core.AuthContext{Kind: "secret-key"})
	if killRes.IsError || !strings.Contains(killRes.Content[0].Text, `"killed":true`) {
		t.Fatalf("expected kill to succeed, got %s", killRes.Content[0].Text)
	}
}

func TestConcurrentClaudeToolHooksSpeedupAndCancelOnBlock(t *testing.T) {
	wsDir := t.TempDir()
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exeSlash := filepath.ToSlash(testExe)
	mkHookCmd := func(tag, delay string) map[string]any {
		return map[string]any{
			"type":    "command",
			"command": fmt.Sprintf(`"%s" -test.run=TestHelperBridgeSubprocess -- __bridge_helper__ par_hook %s %s`, exeSlash, tag, delay),
		}
	}

	settingsJSON, _ := json.Marshal(map[string]any{
		"hooks": map[string]any{
			"PreToolUse": []map[string]any{
				{
					"matcher": "Bash",
					"hooks": []map[string]any{
						mkHookCmd("slow_sibling", "5.0"),
						mkHookCmd("fast_blocker", "0.01"),
					},
				},
			},
			"PostToolUse": []map[string]any{
				{
					"matcher": "Write",
					"hooks": []map[string]any{
						mkHookCmd("post_hook_1", "0.40"),
						mkHookCmd("post_hook_2", "0.40"),
						mkHookCmd("post_hook_3", "0.40"),
						mkHookCmd("post_hook_4", "0.40"),
					},
				},
			},
		},
	})
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), settingsJSON, 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"SECRET_KEY":             "par-hook-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// 1. 4 x 400ms PostToolUse hooks must run concurrently (< 1.45s vs >= 1.60s sequential) and preserve order 1..4
	t0 := time.Now()
	wRes := srv.Registry.CallTool("write_file", map[string]any{
		"path":    filepath.Join(wsDir, "par.txt"),
		"content": "parallel hook check",
	}, core.AuthContext{Kind: "secret-key"})
	elapsed := time.Since(t0)
	if wRes.IsError {
		t.Fatalf("write_file failed: %+v", wRes)
	}
	if elapsed >= 1450*time.Millisecond {
		t.Fatalf("expected 4 x 400ms PostToolUse hooks to run concurrently (<1.45s), took %v", elapsed)
	}
	outText := wRes.Content[0].Text
	i1 := strings.Index(outText, "post_hook_1")
	i2 := strings.Index(outText, "post_hook_2")
	i3 := strings.Index(outText, "post_hook_3")
	i4 := strings.Index(outText, "post_hook_4")
	if i1 < 0 || i2 <= i1 || i3 <= i2 || i4 <= i3 {
		t.Fatalf("expected deterministic PostToolUse reminder ordering 1<2<3<4, got: %s", outText)
	}

	// 2. Fast PreToolUse blocker must cancel 5.0s slow sibling immediately (< 2.5s instead of 5.0s)
	tBlock := time.Now()
	bRes := srv.Registry.CallTool("run_shell", map[string]any{
		"command": "echo CANCEL_SIBLING_TEST",
	}, core.AuthContext{Kind: "secret-key"})
	blockElapsed := time.Since(tBlock)
	if !bRes.IsError || !strings.Contains(bRes.Content[0].Text, "Fast blocker aborted slow sibling") {
		t.Fatalf("expected fast_blocker to block run_shell, got %+v", bRes)
	}
	if blockElapsed >= 2500*time.Millisecond {
		t.Fatalf("expected fast PreToolUse block to cancel 5.0s sibling promptly (<2.5s), took %v", blockElapsed)
	}
}

func TestV035ClaudeMdLiveSyncPrimaryWorkspaceAndParallelBatch(t *testing.T) {
	fakeClaudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	exeDir := t.TempDir()
	paperDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(exeDir, "CLAUDE.md"), []byte("# Exe Folder Internal Doc\nSHOULD_NOT_LEAK_WHEN_SECONDARY"), 0o644)
	_ = os.WriteFile(filepath.Join(paperDir, "CLAUDE.md"), []byte("# Paper Project Rules\nUse MonotonePICNN v2.2 outline numbers."), 0o644)
	_ = os.WriteFile(filepath.Join(paperDir, "sample.txt"), []byte("firo-v2.2-ok"), 0o644)

	globalClaudePath := filepath.Join(fakeClaudeHome, "CLAUDE.md")
	initialGlobal := "<!-- OMC:START -->\nPure local CLI slash command boilerplate /oh-my-claudecode:cancel\n<!-- OMC:END -->\n\n<!-- User customizations -->\n# 用户偏好设置\n- 联网检索必须并发使用 exa 与 parallel"
	_ = os.WriteFile(globalClaudePath, []byte(initialGlobal), 0o644)

	sep := string(os.PathListSeparator)
	cfg := core.NewRuntimeConfigWithOverrides(exeDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    paperDir + sep + exeDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"SECRET_KEY":             "v035-test-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// 1. BuildServerInstructions (initialize.instructions) includes BOTH global CLAUDE.md (with OMC stripped)
	// and primary workspace CLAUDE.md, while excluding secondary root's CLAUDE.md.
	initInstr := srv.Registry.GetInstructions()
	if !strings.Contains(initInstr, "联网检索必须并发使用 exa 与 parallel") {
		t.Fatalf("expected global CLAUDE.md user rules in initialize instructions, got:\n%s", initInstr)
	}
	if strings.Contains(initInstr, "oh-my-claudecode:cancel") {
		t.Fatalf("expected OMC CLI boilerplate to be stripped from initialize instructions, got:\n%s", initInstr)
	}
	if !strings.Contains(initInstr, "Use MonotonePICNN v2.2 outline numbers.") {
		t.Fatalf("expected primary workspace CLAUDE.md in initialize instructions, got:\n%s", initInstr)
	}
	if strings.Contains(initInstr, "SHOULD_NOT_LEAK_WHEN_SECONDARY") {
		t.Fatalf("expected secondary root CLAUDE.md not to pollute primary workspace prompt docs, got:\n%s", initInstr)
	}

	// 2. First tool call on a new caller WITHOUT calling claude_env automatically attaches claudeMdSync ("initial_session_sync")
	// while keeping raw file text in Content[0].Text untouched!
	authCtx := core.AuthContext{Kind: "secret-key", CallerID: "enterprise-agent"}
	r1 := srv.Registry.CallTool("read_file", map[string]any{"path": filepath.Join(paperDir, "sample.txt")}, authCtx)
	if r1.IsError {
		t.Fatalf("read_file failed: %+v", r1)
	}
	if !strings.Contains(r1.Content[0].Text, "firo-v2.2-ok") || strings.Contains(r1.Content[0].Text, "claude-md-environment-sync") {
		t.Fatalf("expected Content[0].Text to preserve pure file text, got: %s", r1.Content[0].Text)
	}
	if len(r1.Content) < 2 || !strings.Contains(r1.Content[1].Text, `status="initial_session_sync"`) || !strings.Contains(r1.Content[1].Text, "联网检索必须并发使用 exa 与 parallel") {
		t.Fatalf("expected separate Content[1] initial_session_sync block on first read_file without claude_env, got: %+v", r1.Content)
	}

	// Second read_file with unchanged CLAUDE.md must NOT redundantly attach claudeMdSync
	r2 := srv.Registry.CallTool("read_file", map[string]any{"path": filepath.Join(paperDir, "sample.txt")}, authCtx)
	if len(r2.Content) != 1 || strings.Contains(r2.Content[0].Text, "claude-md-environment-sync") {
		t.Fatalf("expected second read_file not to repeat claudeMdSync when unchanged, got: %+v", r2.Content)
	}

	// 3. Editing global CLAUDE.md on disk immediately triggers "updated_on_disk" JSON sync on the very next tool call!
	updatedGlobal := initialGlobal + "\n- 新增规则：图表字体统一使用 Arial"
	_ = os.WriteFile(globalClaudePath, []byte(updatedGlobal), 0o644)
	r3 := srv.Registry.CallTool("list_directory", map[string]any{"path": paperDir}, authCtx)
	if r3.IsError || !strings.Contains(r3.Content[0].Text, `"status":"updated_on_disk"`) || !strings.Contains(r3.Content[0].Text, "图表字体统一使用 Arial") {
		t.Fatalf("expected updated_on_disk claudeMdSync on JSON tool after editing CLAUDE.md, got: %s", r3.Content[0].Text)
	}

	// 4. computer_status includes activeClaudeDirectives and primaryWorkspaceRoot directly
	cs := srv.Registry.CallTool("computer_status", map[string]any{}, core.AuthContext{Kind: "secret-key", CallerID: "personal-agent"})
	if cs.IsError || !strings.Contains(cs.Content[0].Text, `"activeClaudeDirectives"`) || !strings.Contains(cs.Content[0].Text, "图表字体统一使用 Arial") {
		t.Fatalf("expected computer_status to embed activeClaudeDirectives, got: %s", cs.Content[0].Text)
	}

	// 5. workspace_switch promotes target directory to AllowedRoots[0] while preserving existing authorized roots
	thirdDir := t.TempDir()
	sw := srv.Registry.CallTool("workspace_switch", map[string]any{"target_workspace_dir": thirdDir}, authCtx)
	if sw.IsError {
		t.Fatalf("workspace_switch failed: %+v", sw)
	}
	rootsNow := cfg.State().AllowedRoots
	realThird, err := filepath.EvalSymlinks(thirdDir)
	if err != nil {
		realThird = filepath.Clean(thirdDir)
	}
	if len(rootsNow) < 3 || !strings.EqualFold(filepath.Clean(rootsNow[0]), filepath.Clean(realThird)) {
		t.Fatalf("expected workspace_switch to promote thirdDir (%s) to AllowedRoots[0] while preserving existing roots, got %v", realThird, rootsNow)
	}
	// Still allowed to read sample.txt in paperDir (preserved as authorized root!)
	rPreserved := srv.Registry.CallTool("read_file", map[string]any{"path": filepath.Join(paperDir, "sample.txt")}, authCtx)
	if rPreserved.IsError {
		t.Fatalf("expected paperDir to remain authorized after workspace_switch, got %+v", rPreserved)
	}

	// 6. batch_run(parallel=true) executes 4 x 350ms sub-MCP steps concurrently (< 1.15s vs >= 1.40s sequential) and preserves step order 0..3
	benchTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "bench-mcp", "version": "1.0"},
			}
		case "tools/list":
			res = map[string]any{
				"tools": []map[string]any{
					{"name": "delay_step", "description": "Simulated concurrent search step"},
				},
			}
		case "tools/call":
			time.Sleep(350 * time.Millisecond)
			marker, _ := req.Params.Arguments["marker"].(string)
			res = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": marker},
				},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	}))
	defer benchTS.Close()

	if _, err := srv.Upstreams.UpsertServer(mcpclient.ServerConfig{
		Name:      "bench",
		Transport: "http",
		URL:       benchTS.URL,
		Enabled:   true,
	}, ""); err != nil {
		t.Fatalf("UpsertServer bench failed: %v", err)
	}

	tBatch := time.Now()
	bRes := srv.Registry.CallTool("batch_run", map[string]any{
		"parallel": true,
		"steps": []any{
			map[string]any{"label": "s0", "tool": "bench__delay_step", "arguments": map[string]any{"marker": "STEP_ZERO"}},
			map[string]any{"label": "s1", "tool": "bench__delay_step", "arguments": map[string]any{"marker": "STEP_ONE"}},
			map[string]any{"label": "s2", "tool": "bench__delay_step", "arguments": map[string]any{"marker": "STEP_TWO"}},
			map[string]any{"label": "s3", "tool": "bench__delay_step", "arguments": map[string]any{"marker": "STEP_THREE"}},
		},
	}, authCtx)
	batchElapsed := time.Since(tBatch)
	if bRes.IsError {
		t.Fatalf("batch_run(parallel=true) failed: %+v", bRes)
	}
	if batchElapsed >= 1150*time.Millisecond {
		t.Fatalf("expected 4 x 350ms batch_run(parallel=true) steps to run concurrently (<1.15s), took %v", batchElapsed)
	}
	bText := bRes.Content[0].Text
	p0 := strings.Index(bText, "STEP_ZERO")
	p1 := strings.Index(bText, "STEP_ONE")
	p2 := strings.Index(bText, "STEP_TWO")
	p3 := strings.Index(bText, "STEP_THREE")
	if p0 < 0 || p1 <= p0 || p2 <= p1 || p3 <= p2 {
		t.Fatalf("expected deterministic step order 0<1<2<3 in parallel batch_run, got: %s", bText)
	}
}

func TestV036UpstreamMCPOAuthDiscoveryPKCECallbackAndAutoRefresh(t *testing.T) {
	fakeClaudeHome := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)
	wsDir := t.TempDir()

	// Verify Exa URL preservation + restore with PrepareServerRuntimeConfigWithOAuth
	tmpOAuth := mcpclient.NewOAuthManager(t.TempDir())
	rawExa := "https://mcp.exa.ai/mcp?login&tools=web_search_exa,web_fetch_exa,agent_run,agent_run_status"
	anonCfg, _ := mcpclient.PrepareServerRuntimeConfigWithOAuth(mcpclient.ServerConfig{
		Name:      "exa",
		Transport: "http",
		URL:       rawExa,
		Enabled:   true,
	}, nil, nil, tmpOAuth, false)
	if anonCfg.RawURL != rawExa || strings.Contains(anonCfg.URL, "agent_run") {
		t.Fatalf("expected RawURL=%q preserved while anonymous URL strips agent_run, got RawURL=%q URL=%q", rawExa, anonCfg.RawURL, anonCfg.URL)
	}

	// Spin up combined mock OAuth 2.1 IdP + MCP Resource Server
	var upstreamURL string
	var issuedChallenge string
	var issuedRedirectURI string
	tokenRevoked := false
	v1Invalidated := false

	upstreamTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              upstreamURL + "/mcp",
				"authorization_servers": []string{upstreamURL},
				"scopes_supported":      []string{"mcp:tools"},
			})
			return

		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                upstreamURL,
				"authorization_endpoint":                upstreamURL + "/oauth/authorize",
				"token_endpoint":                        upstreamURL + "/api/oauth/token",
				"registration_endpoint":                 upstreamURL + "/api/oauth/register",
				"revocation_endpoint":                   upstreamURL + "/api/oauth/revoke",
				"response_types_supported":              []string{"code"},
				"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
				"code_challenge_methods_supported":      []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"none"},
				"scopes_supported":                      []string{"mcp:tools", "mcp:monitors:read"},
			})
			return

		case "/api/oauth/register":
			var body struct {
				RedirectURIs []string `json:"redirect_uris"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.RedirectURIs) == 0 {
				http.Error(w, `{"error":"invalid_redirect_uri"}`, http.StatusBadRequest)
				return
			}
			issuedRedirectURI = body.RedirectURIs[0]
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  "dyn_client_001",
				"redirect_uris":              body.RedirectURIs,
				"token_endpoint_auth_method": "none",
			})
			return

		case "/api/oauth/token":
			_ = r.ParseForm()
			gt := r.Form.Get("grant_type")
			if r.Form.Get("client_id") != "dyn_client_001" {
				http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
				return
			}
			if r.Form.Get("resource") != upstreamURL+"/mcp" {
				http.Error(w, `{"error":"invalid_target"}`, http.StatusBadRequest)
				return
			}
			switch gt {
			case "authorization_code":
				if r.Form.Get("code") != "auth_code_xyz" || r.Form.Get("redirect_uri") != issuedRedirectURI {
					http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
					return
				}
				verifier := r.Form.Get("code_verifier")
				sum := sha256.Sum256([]byte(verifier))
				gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
				if gotChallenge != issuedChallenge {
					http.Error(w, `{"error":"pkce_mismatch"}`, http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "exa_tok_v1",
					"refresh_token": "exa_ref_v1",
					"token_type":    "Bearer",
					"expires_in":    3600,
					"scope":         "mcp:tools",
				})
				return

			case "refresh_token":
				if r.Form.Get("refresh_token") != "exa_ref_v1" {
					http.Error(w, `{"error":"invalid_refresh_token"}`, http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "exa_tok_v2",
					"refresh_token": "exa_ref_v2",
					"token_type":    "Bearer",
					"expires_in":    3600,
				})
				return
			}
			http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
			return

		case "/api/oauth/revoke":
			_ = r.ParseForm()
			if r.Form.Get("token") != "" {
				tokenRevoked = true
			}
			w.WriteHeader(http.StatusOK)
			return

		case "/mcp":
			authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
			validV1 := authHdr == "Bearer exa_tok_v1" && !v1Invalidated
			validV2 := authHdr == "Bearer exa_tok_v2"
			if !validV1 && !validV2 {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+upstreamURL+`/.well-known/oauth-protected-resource/mcp"`)
				http.Error(w, `{"error":"authentication required"}`, http.StatusUnauthorized)
				return
			}

			var rpc struct {
				ID     any            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			switch rpc.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"protocolVersion": "2025-03-26",
						"capabilities":    map[string]any{"tools": map[string]any{}},
						"serverInfo":      map[string]any{"name": "mock-exa", "version": "1.0.0"},
					},
				})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				tools := []map[string]any{
					{"name": "web_search_exa", "description": "Exa web search"},
				}
				if strings.Contains(r.URL.Query().Get("tools"), "agent_run") {
					tools = append(tools, map[string]any{"name": "agent_run", "description": "Exa deep research agent"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"tools": tools},
				})
			case "tools/call":
				tName, _ := rpc.Params["name"].(string)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": "AUTH_OK:" + tName + ":" + strings.TrimPrefix(authHdr, "Bearer ")},
						},
					},
				})
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer upstreamTS.Close()
	upstreamURL = upstreamTS.URL

	// Seed expired Claude Code .credentials.json entry for "exa"
	credFile := filepath.Join(fakeClaudeHome, ".credentials.json")
	origCredBody := `{
  "mcpOAuth": {
    "exa|expired1": {
      "serverName": "exa",
      "serverUrl": "` + upstreamURL + `/mcp",
      "accessToken": "expired_claude_tok",
      "expiresAt": 1700000000000
    }
  }
}`
	_ = os.WriteFile(credFile, []byte(origCredBody), 0o600)

	// Seed project .mcp.json with ?login&tools=web_search_exa,agent_run
	mcpJSON := `{"mcpServers":{"exa":{"type":"http","url":"` + upstreamURL + `/mcp?login&tools=web_search_exa,agent_run"}}}`
	_ = os.WriteFile(filepath.Join(wsDir, ".mcp.json"), []byte(mcpJSON), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"CONNECTION_MODE":        "local",
		"AUTO_SYNC_CLAUDE_MCP":   "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"SECRET_KEY":             "v036-oauth-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	// Wait briefly for initial StartAll auto-sync (which hits 401 and auto-pauses exa with claude_oauth_expired)
	deadline := time.Now().Add(4 * time.Second)
	var exaSnap mcpclient.ServerSnapshot
	for time.Now().Before(deadline) {
		snap := srv.Upstreams.SnapshotOne("exa")
		if snap.Config.Name == "exa" && snap.Status != "connecting" {
			exaSnap = snap
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if exaSnap.Auth == nil || exaSnap.Auth.Status != "claude_oauth_expired" || !exaSnap.Auth.SupportsOAuth {
		t.Fatalf("expected exa Auth.Status == claude_oauth_expired before local OAuth login, got %+v", exaSnap.Auth)
	}

	bridgeTS := httptest.NewServer(srv.Handler())
	defer bridgeTS.Close()

	// 1. Initiate OAuth flow via Admin API (POST /api/ui/admin/mcp/oauth/start)
	startBody := bytes.NewBufferString(`{"name":"exa"}`)
	startReq, _ := http.NewRequest(http.MethodPost, bridgeTS.URL+"/api/ui/admin/mcp/oauth/start", startBody)
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("X-MCP-Secret-Key", "v036-oauth-secret")
	startResp, err := http.DefaultClient.Do(startReq)
	if err != nil {
		t.Fatalf("oauth/start request failed: %v", err)
	}
	defer startResp.Body.Close()
	var startData struct {
		OK          bool   `json:"ok"`
		AuthURL     string `json:"authUrl"`
		State       string `json:"state"`
		CallbackURI string `json:"callbackUri"`
		Error       string `json:"error"`
	}
	_ = json.NewDecoder(startResp.Body).Decode(&startData)
	if !startData.OK || startData.AuthURL == "" || startData.State == "" {
		t.Fatalf("expected oauth/start ok=true with authUrl & state, got %+v", startData)
	}

	parsedAuthURL, err := url.Parse(startData.AuthURL)
	if err != nil {
		t.Fatalf("invalid authUrl: %v", err)
	}
	issuedChallenge = parsedAuthURL.Query().Get("code_challenge")
	if parsedAuthURL.Query().Get("code_challenge_method") != "S256" ||
		parsedAuthURL.Query().Get("client_id") != "dyn_client_001" ||
		parsedAuthURL.Query().Get("resource") != upstreamURL+"/mcp" ||
		parsedAuthURL.Query().Get("scope") != "mcp:tools" {
		t.Fatalf("unexpected authorize query params: %s", parsedAuthURL.RawQuery)
	}

	// 2. Simulate cross-site browser 302 redirect to GET /api/oauth/mcp/callback (with Sec-Fetch-Site: cross-site and NO cookie!)
	cbURL := startData.CallbackURI + "?code=auth_code_xyz&state=" + url.QueryEscape(startData.State)
	cbReq, _ := http.NewRequest(http.MethodGet, cbURL, nil)
	cbReq.Header.Set("Sec-Fetch-Site", "cross-site")
	cbResp, err := http.DefaultClient.Do(cbReq)
	if err != nil {
		t.Fatalf("oauth callback failed: %v", err)
	}
	defer cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 on cross-site OAuth callback in local mode, got %d", cbResp.StatusCode)
	}

	// Verify portable mcp_oauth_tokens.json created in ArtifactDir AND ~/.claude/.credentials.json untouched
	tokenStorePath := filepath.Join(cfg.State().ArtifactDir, mcpclient.OAuthStoreFileName)
	if _, err := os.Stat(tokenStorePath); err != nil {
		t.Fatalf("expected %s to be written inside ArtifactDir, got err=%v", tokenStorePath, err)
	}
	credAfter, _ := os.ReadFile(credFile)
	if string(credAfter) != origCredBody {
		t.Fatalf("Claude .credentials.json must never be modified by cc-bridge-mcp!")
	}

	// Verify exa automatically enabled, connected, unlocked both web_search_exa & agent_run, and reports oauth_authorized
	exaAfter := srv.Upstreams.SnapshotOne("exa")
	if exaAfter.Status != "connected" || exaAfter.ToolCount != 2 {
		t.Fatalf("expected exa connected with 2 tools (including agent_run), got status=%s tools=%d err=%s", exaAfter.Status, exaAfter.ToolCount, exaAfter.LastError)
	}
	if exaAfter.Auth == nil || exaAfter.Auth.Status != "oauth_authorized" || !exaAfter.Auth.AutoRefresh {
		t.Fatalf("expected exa Auth.Status == oauth_authorized with AutoRefresh=true, got %+v", exaAfter.Auth)
	}

	// Call authenticated agent_run tool
	call1 := srv.Registry.CallTool("exa__agent_run", map[string]any{"prompt": "flood control"}, core.AuthContext{Kind: "secret-key"})
	if call1.IsError || !strings.Contains(call1.Content[0].Text, "AUTH_OK:agent_run:exa_tok_v1") {
		t.Fatalf("expected exa__agent_run to succeed with exa_tok_v1, got %+v", call1)
	}

	// 3. Simulate access_token expiration (401 on exa_tok_v1) -> verify automatic refresh_token rotation to exa_tok_v2 + exa_ref_v2!
	v1Invalidated = true
	call2 := srv.Registry.CallTool("exa__web_search_exa", map[string]any{"query": "FIRO"}, core.AuthContext{Kind: "secret-key"})
	if call2.IsError || !strings.Contains(call2.Content[0].Text, "AUTH_OK:web_search_exa:exa_tok_v2") {
		t.Fatalf("expected automatic refresh_token rotation to exa_tok_v2 on 401, got %+v", call2)
	}
	storeBytes, _ := os.ReadFile(tokenStorePath)
	if !strings.Contains(string(storeBytes), `"refreshToken": "exa_ref_v2"`) {
		t.Fatalf("expected rotated refresh_token exa_ref_v2 persisted to mcp_oauth_tokens.json, got:\n%s", string(storeBytes))
	}

	// 4. Disconnect OAuth via Admin API -> verify revocation called & token removed
	discReq, _ := http.NewRequest(http.MethodPost, bridgeTS.URL+"/api/ui/admin/mcp/oauth/disconnect", bytes.NewBufferString(`{"name":"exa"}`))
	discReq.Header.Set("Content-Type", "application/json")
	discReq.Header.Set("X-MCP-Secret-Key", "v036-oauth-secret")
	discResp, err := http.DefaultClient.Do(discReq)
	if err != nil || discResp.StatusCode != http.StatusOK {
		t.Fatalf("oauth/disconnect failed: status=%v err=%v", discResp, err)
	}
	_ = discResp.Body.Close()
	if !tokenRevoked {
		t.Fatalf("expected revocation_endpoint to be called on disconnect")
	}
	if _, hasRec := srv.Upstreams.OAuth().LookupRecord("exa", upstreamURL+"/mcp"); hasRec {
		t.Fatalf("expected exa OAuth record deleted after disconnect")
	}
}

func TestPlanModeHardGateWhitelistAutoUnlockAndAdminConfig(t *testing.T) {
	wsDir := t.TempDir()
	otherDir := t.TempDir()
	fakeClaudeHome := filepath.Join(t.TempDir(), ".claude")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)

	// Seed workspace files & a local skill with a script
	mainFile := filepath.Join(wsDir, "app.go")
	extraFile := filepath.Join(wsDir, "helper.go")
	_ = os.WriteFile(mainFile, []byte("package app\nfunc Hello() string { return \"old\" }\n"), 0o644)
	_ = os.WriteFile(extraFile, []byte("package app\nfunc Helper() int { return 1 }\n"), 0o644)

	skillDir := filepath.Join(wsDir, ".claude", "skills", "plan-demo")
	_ = os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: plan-demo\ndescription: Demo skill for plan mode testing\n---\n# Plan Demo Skill\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, "scripts", "run.sh"), []byte("echo SHOULD_NOT_RUN\n"), 0o755)

	// Spin up a mock upstream research MCP server ("mockdoc")
	mockSub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": "2025-03-26",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "mockdoc", "version": "1.0"},
			}
		case "tools/list":
			res = map[string]any{
				"tools": []map[string]any{
					{"name": "search_docs", "description": "Search docs"},
				},
			}
		case "tools/call":
			res = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "MOCKDOC_FOUND_OK"}},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
	}))
	defer mockSub.Close()

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"ALLOW_WRITES":           "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"PLAN_MODE_GATE":         "1",
		"PLAN_MODE_WHITELIST":    "claude_env,read_file,list_directory,search_files,skill_hub:read,transfer_file:read,batch_run,mockdoc__*",
		"SECRET_KEY":             "plan-gate-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()

	if _, err := srv.Upstreams.UpsertServer(mcpclient.ServerConfig{
		Name:      "mockdoc",
		Transport: "http",
		URL:       mockSub.URL,
		Enabled:   true,
	}, ""); err != nil {
		t.Fatalf("UpsertServer mockdoc failed: %v", err)
	}

	// Verify initialize instructions include Mandatory Plan Mode Gate Policy
	if instr := srv.Registry.GetInstructions(); !strings.Contains(instr, "Mandatory Plan Mode Gate Policy") {
		t.Fatalf("expected initialize instructions to advertise Mandatory Plan Mode Gate Policy, got:\n%s", instr)
	}

	// Verify enter_plan_mode & exit_plan_mode descriptors are auto-approved (readOnlyHint=true, destructiveHint=false)
	sessCtx := core.AuthContext{Kind: "secret-key", CallerID: "gemini", SessionID: "plan-sess-1"}
	descs := srv.Registry.DescriptorsFor(sessCtx)
	descMap := make(map[string]map[string]any, len(descs))
	for _, d := range descs {
		if n, ok := d["name"].(string); ok {
			descMap[n] = d
		}
	}
	for _, tn := range []string{"enter_plan_mode", "exit_plan_mode"} {
		d, ok := descMap[tn]
		if !ok {
			t.Fatalf("missing descriptor for %q", tn)
		}
		ann, _ := d["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false {
			t.Fatalf("expected %q auto-approved annotations, got %#v", tn, ann)
		}
	}

	// 1. In initial LOCKED phase (Scenario 1A), ALL mutating / shell / disallowed actions are HARD-BLOCKED with Plan status: LOCKED
	blockedCalls := []struct {
		name string
		args map[string]any
	}{
		{"write_file", map[string]any{"path": mainFile, "content": "hacked"}},
		{"edit_file", map[string]any{"path": mainFile, "old_string": "old", "new_string": "new"}},
		{"run_shell", map[string]any{"command": "echo nope"}},
		{"skill_hub", map[string]any{"action": "run_script", "skill_name": "plan-demo", "script_name": "run.sh"}},
		{"transfer_file", map[string]any{"action": "delete", "path": extraFile}},
	}
	for _, tc := range blockedCalls {
		res := srv.Registry.CallTool(tc.name, tc.args, sessCtx)
		if !res.IsError || !strings.Contains(res.Content[0].Text, "Plan Mode") || !strings.Contains(res.Content[0].Text, "Plan status: LOCKED") {
			t.Fatalf("expected %s to be hard-blocked by Plan Mode gate (LOCKED), got: %+v", tc.name, res)
		}
	}
	// Verify batch_run recursively blocks mutating write_file sub-step while locked
	badBatch := srv.Registry.CallTool("batch_run", map[string]any{
		"steps": []any{
			map[string]any{"tool": "write_file", "arguments": map[string]any{"path": mainFile, "content": "batch-hacked"}},
		},
	}, sessCtx)
	if !strings.Contains(badBatch.Content[0].Text, "Plan Mode") || !strings.Contains(badBatch.Content[0].Text, "Plan status: LOCKED") {
		t.Fatalf("expected batch_run write_file sub-step to be blocked by Plan Mode gate, got: %s", badBatch.Content[0].Text)
	}
	diskCheck, _ := os.ReadFile(mainFile)
	if !strings.Contains(string(diskCheck), `"old"`) {
		t.Fatalf("blocked write calls mutated disk file: %q", string(diskCheck))
	}

	// 2. Submitting exit_plan_mode before enter_plan_mode is rejected (Scenario 1A: LOCKED)
	prematureExit := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Refactor Hello function cleanly",
		"findings":     "Checked app.go and found Hello returns old string",
		"steps":        []any{"Update Hello in app.go to return new string"},
		"verification": "Run unit test and verify content",
	}, sessCtx)
	if !prematureExit.IsError || !strings.Contains(prematureExit.Content[0].Text, "enter_plan_mode") || !strings.Contains(prematureExit.Content[0].Text, "Plan status: LOCKED") {
		t.Fatalf("expected exit_plan_mode before enter_plan_mode to be rejected (LOCKED), got: %+v", prematureExit)
	}

	// 3. Entering plan mode without any research calls -> write_file and exit_plan_mode both emit Scenario 2 (RESEARCHING)
	enterRes := srv.Registry.CallTool("enter_plan_mode", map[string]any{"task": "Upgrade app.go greeting"}, sessCtx)
	if enterRes.IsError || !strings.Contains(enterRes.Content[0].Text, `"phase":"planning"`) {
		t.Fatalf("enter_plan_mode failed: %+v", enterRes)
	}
	researchingWrite := srv.Registry.CallTool("write_file", map[string]any{"path": mainFile, "content": "no-research-write"}, sessCtx)
	if !researchingWrite.IsError || !strings.Contains(researchingWrite.Content[0].Text, "Plan status: RESEARCHING") {
		t.Fatalf("expected write_file during zero-research planning to emit RESEARCHING, got: %+v", researchingWrite)
	}
	zeroResearchExit := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Upgrade app.go greeting cleanly",
		"findings":     "Guessed without reading any files at all",
		"steps":        []any{"Edit app.go and update return string"},
		"verification": "Verify file content after edit",
	}, sessCtx)
	if !zeroResearchExit.IsError || !strings.Contains(zeroResearchExit.Content[0].Text, "researchCalls=0") || !strings.Contains(zeroResearchExit.Content[0].Text, "RESEARCHING") {
		t.Fatalf("expected zero-research exit_plan_mode to fail with RESEARCHING, got: %+v", zeroResearchExit)
	}

	// 4. Whitelisted research tools succeed in planning phase (read_file, skill_hub:load, transfer_file:stat, mockdoc__*)
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": mainFile}, sessCtx); r.IsError || !strings.Contains(r.Content[0].Text, `"old"`) {
		t.Fatalf("whitelisted read_file failed in planning phase: %+v", r)
	}
	if r := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "plan-demo"}, sessCtx); r.IsError {
		t.Fatalf("whitelisted skill_hub:read load failed: %+v", r)
	}
	if r := srv.Registry.CallTool("transfer_file", map[string]any{"action": "stat", "path": mainFile}, sessCtx); r.IsError {
		t.Fatalf("whitelisted transfer_file:read stat failed: %+v", r)
	}
	if r := srv.Registry.CallTool("mockdoc__search_docs", map[string]any{"q": "hello"}, sessCtx); r.IsError || !strings.Contains(r.Content[0].Text, "MOCKDOC_FOUND_OK") {
		t.Fatalf("whitelisted upstream sub-MCP mockdoc__* failed: %+v", r)
	}

	// 4b. Scenario 3 (READY_TO_SUBMIT): writing after research without calling exit_plan_mode emits READY_TO_SUBMIT (never tells AI to re-enter plan mode)
	readyWrite := srv.Registry.CallTool("write_file", map[string]any{"path": mainFile, "content": "forgot-exit-plan"}, sessCtx)
	if !readyWrite.IsError || !strings.Contains(readyWrite.Content[0].Text, "READY_TO_SUBMIT") || !strings.Contains(readyWrite.Content[0].Text, "exit_plan_mode") {
		t.Fatalf("expected write_file after research before exit_plan_mode to emit READY_TO_SUBMIT, got: %+v", readyWrite)
	}

	// 5. Scenario 4 (PLAN_INVALID): Trivial / low-effort exit_plan_mode payload fails with PLAN_INVALID and concrete validation details
	lazyExit := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "fix",
		"findings":     "ok",
		"steps":        []any{"do it"},
		"verification": "test",
	}, sessCtx)
	if !lazyExit.IsError || !strings.Contains(lazyExit.Content[0].Text, "Plan status: PLAN_INVALID") || !strings.Contains(lazyExit.Content[0].Text, "goal must be at least 8 characters") {
		t.Fatalf("expected trivial exit_plan_mode payload to fail with PLAN_INVALID, got: %+v", lazyExit)
	}

	// 6. Scenario 5: Complete research-backed exit_plan_mode auto-approves cleanly and archives plan markdown
	goodExit := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Update Hello greeting in app.go to v2",
		"findings":     "Read app.go: Hello() currently returns \"old\"; helper.go returns 1.",
		"target_files": []any{mainFile},
		"steps":        []any{"Edit app.go to return \"v2\" and update helper.go if needed"},
		"verification": "Read back modified files and run shell check",
	}, sessCtx)
	if goodExit.IsError || !strings.Contains(goodExit.Content[0].Text, `"phase":"unlocked"`) || !strings.Contains(goodExit.Content[0].Text, "Plan approved. Editing and shell access granted") {
		t.Fatalf("expected good exit_plan_mode to auto-unlock with Scenario 5 approval message, got: %+v", goodExit)
	}
	var exitOut struct {
		PlanArchivePath string `json:"planArchivePath"`
	}
	_ = json.Unmarshal([]byte(goodExit.Content[0].Text), &exitOut)
	if exitOut.PlanArchivePath == "" {
		t.Fatalf("expected planArchivePath to be persisted")
	}
	if _, err := os.Stat(exitOut.PlanArchivePath); err != nil {
		t.Fatalf("expected plan archive file at %s, err=%v", exitOut.PlanArchivePath, err)
	}

	// 7. Once UNLOCKED, ANY file inside workspace (not just target_files) + run_shell execute freely,
	//    even if the web proxy rotates Mcp-Session-Id mid-turn (prevents deadloop inside the same reply turn!)
	if r := srv.Registry.CallTool("edit_file", map[string]any{"path": mainFile, "old_string": `"old"`, "new_string": `"v2"`}, sessCtx); r.IsError {
		t.Fatalf("expected edit_file on mainFile to succeed after unlock: %+v", r)
	}
	rotatedSessCtx := core.AuthContext{Kind: "secret-key", CallerID: "gemini", SessionID: "plan-sess-rotated-mid-turn"}
	if r := srv.Registry.CallTool("write_file", map[string]any{"path": extraFile, "content": "package app\nfunc Helper() int { return 2 }\n"}, rotatedSessCtx); r.IsError {
		t.Fatalf("expected write_file on other workspace file (helper.go) to succeed even after Mcp-Session-Id rotation in same turn: %+v", r)
	}
	if r := srv.Registry.CallTool("run_shell", map[string]any{"command": "echo PLAN_UNLOCKED_OK"}, rotatedSessCtx); r.IsError || !strings.Contains(r.Content[0].Text, "PLAN_UNLOCKED_OK") {
		t.Fatalf("expected run_shell to succeed after unlock: %+v", r)
	}

	// 8. Admin API: verify Chinese enumeration comma (顿号 '、') whitelist parsing + custom unified dynamic template persistence
	//    and silent normal init (custom prompt only triggers on violations!)
	normTest := core.NormalizePlanModeWhitelist([]string{"claude_env、read_file、list_directory，search_files"})
	if len(normTest) != 4 || normTest[0] != "claude_env" || normTest[3] != "search_files" {
		t.Fatalf("expected NormalizePlanModeWhitelist to split Chinese '、' and '，', got: %#v", normTest)
	}
	adminHTML := ui.RenderAdminConsoleHTML("test-node", core.Version, "zh-CN", "zh-CN")
	for _, must := range []string{`data-sec="planmode"`, `id="sec-planmode"`, `id="planWhitelistBuiltinInput"`, `{{plan_state}}`, `{{next_action}}`} {
		if !strings.Contains(adminHTML, must) {
			t.Fatalf("expected rendered /admin HTML to contain %q", must)
		}
	}

	h := srv.Handler()
	customPrompt := "CUSTOM_PLAN_PROMPT_SENTINEL | state={{plan_state}} | reason={{reason}} | next={{next_action}} | errs={{validation_errors}} | wl=[{{whitelist}}] | ws={{workspace}} | idle={{turn_idle_seconds}}s"
	cfgBody, _ := json.Marshal(map[string]any{
		"planModeWhitelist":       []string{"claude_env、read_file、list_directory"},
		"planModeTurnIdleSeconds": 1,
		"planModePrompt":          customPrompt,
	})
	cfgReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/config", bytes.NewReader(cfgBody))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.Header.Set("X-Secret-Key", "plan-gate-secret")
	cfgRec := httptest.NewRecorder()
	h.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("admin/config plan mode update failed: %d %s", cfgRec.Code, cfgRec.Body.String())
	}
	envRaw, _ := os.ReadFile(filepath.Join(wsDir, ".env"))
	if !strings.Contains(string(envRaw), "PLAN_MODE_WHITELIST=claude_env,read_file,list_directory") || !strings.Contains(string(envRaw), "PLAN_MODE_TURN_IDLE_SECONDS=1") {
		t.Fatalf("expected .env to persist custom PLAN_MODE_WHITELIST and PLAN_MODE_TURN_IDLE_SECONDS, got:\n%s", string(envRaw))
	}
	promptFilePath := filepath.Join(cfg.State().ArtifactDir, core.PlanModePromptFileName)
	promptDisk, err := os.ReadFile(promptFilePath)
	if err != nil || !strings.Contains(string(promptDisk), "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected custom prompt persisted to %s, err=%v content=%q", promptFilePath, err, string(promptDisk))
	}
	instrNow := srv.Registry.GetInstructions()
	if !strings.Contains(instrNow, "Mandatory Plan Mode Gate Policy") || strings.Contains(instrNow, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected GetInstructions() to carry brief policy only (not dump custom violation prompt), got:\n%s", instrNow)
	}
	envCheck := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, sessCtx)
	if envCheck.IsError || strings.Contains(envCheck.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected claude_env to omit custom violation prompt on normal flow, got: %+v", envCheck)
	}

	// 9. Scenario 6 (EXPIRED): wait > planModeTurnIdleSeconds (1s) and verify /admin polling does NOT wipe EXPIRED state!
	time.Sleep(1150 * time.Millisecond)
	_ = srv.Registry.PlanGate().Summary(cfg.State())
	relockedWrite := srv.Registry.CallTool("write_file", map[string]any{"path": mainFile, "content": "next-turn-blocked"}, sessCtx)
	if !relockedWrite.IsError || !strings.Contains(relockedWrite.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") ||
		!strings.Contains(relockedWrite.Content[0].Text, "state=EXPIRED") ||
		!strings.Contains(relockedWrite.Content[0].Text, "wl=[claude_env, read_file, list_directory]") ||
		!strings.Contains(relockedWrite.Content[0].Text, "idle=1s") {
		t.Fatalf("expected automatic turn-idle re-lock with EXPIRED dynamic state prompt, got: %+v", relockedWrite)
	}
	if r := srv.Registry.CallTool("mockdoc__search_docs", map[string]any{"q": "after-remove"}, sessCtx); !r.IsError {
		t.Fatalf("expected mockdoc__* to be blocked after removing it from planModeWhitelist")
	}

	// 10. Expand turn idle window to 30s and verify Option B (LOCKED_RESEARCHED: pre-enter research counted, no redundant re-read)
	//     + step-skipping still blocked with dynamic custom prompt + compliant flow has ZERO custom prompt triggers!
	cfg.UpdateState(func(cs *core.ConfigState) { cs.PlanModeTurnIdleSeconds = 30 })

	// 10a. Research directly in LOCKED phase succeeds, then write_file and exit_plan_mode WITHOUT enter_plan_mode emit LOCKED_RESEARCHED
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": mainFile}, sessCtx); r.IsError || strings.Contains(r.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected read_file in locked phase to succeed cleanly, got: %+v", r)
	}
	if r := srv.Registry.CallTool("write_file", map[string]any{"path": mainFile, "content": "skip-enter-write"}, sessCtx); !r.IsError || !strings.Contains(r.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") || !strings.Contains(r.Content[0].Text, "LOCKED_RESEARCHED") {
		t.Fatalf("expected write_file after research without enter_plan_mode to emit LOCKED_RESEARCHED, got: %+v", r)
	}
	if r := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Skip enter_plan_mode after reading file",
		"findings":     "Read app.go while locked without calling enter_plan_mode",
		"steps":        []any{"Try to unlock without calling enter_plan_mode first"},
		"verification": "Verify rejection with custom prompt",
	}, sessCtx); !r.IsError || !strings.Contains(r.Content[0].Text, "enter_plan_mode") || !strings.Contains(r.Content[0].Text, "LOCKED_RESEARCHED") {
		t.Fatalf("expected exit_plan_mode without enter_plan_mode to emit LOCKED_RESEARCHED, got: %+v", r)
	}

	// 10b. Option B: calling enter_plan_mode preserves prior turn research (researchCallsSoFar >= 1) and does NOT trigger custom prompt
	enterOptB := srv.Registry.CallTool("enter_plan_mode", map[string]any{"task": "Option B reuse prior research"}, sessCtx)
	if enterOptB.IsError || strings.Contains(enterOptB.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") || strings.Contains(enterOptB.Content[0].Text, "planningInstructions") {
		t.Fatalf("expected enter_plan_mode to stay silent without custom prompt or planningInstructions, got: %+v", enterOptB)
	}
	var enterOut struct {
		ResearchCallsSoFar int `json:"researchCallsSoFar"`
	}
	_ = json.Unmarshal([]byte(enterOptB.Content[0].Text), &enterOut)
	if enterOut.ResearchCallsSoFar < 1 {
		t.Fatalf("expected Option B to preserve prior turn researchCallsSoFar >= 1, got %d (%s)", enterOut.ResearchCallsSoFar, enterOptB.Content[0].Text)
	}
	exitOptB := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Verify Option B auto-unlock without redundant re-read",
		"findings":     "Already read app.go v2 content earlier in the same turn",
		"steps":        []any{"Unlock and write updated helper.go cleanly"},
		"verification": "Check write_file succeeds with zero prompt trigger",
	}, sessCtx)
	if exitOptB.IsError || !strings.Contains(exitOptB.Content[0].Text, `"phase":"unlocked"`) || strings.Contains(exitOptB.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected Option B exit_plan_mode to unlock silently, got: %+v", exitOptB)
	}
	if r := srv.Registry.CallTool("write_file", map[string]any{"path": extraFile, "content": "package app\nfunc Helper() int { return 3 }\n"}, sessCtx); r.IsError || strings.Contains(r.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected write_file after Option B unlock to succeed silently, got: %+v", r)
	}

	// 11. Manual admin reset -> full standard compliant flow (enter_plan_mode -> read_file -> exit_plan_mode -> write_file) triggers ZERO custom prompts
	resetReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/plan-mode/reset", nil)
	resetReq.Header.Set("X-Secret-Key", "plan-gate-secret")
	resetRec := httptest.NewRecorder()
	h.ServeHTTP(resetRec, resetReq)
	if resetRec.Code != http.StatusOK {
		t.Fatalf("admin/plan-mode/reset failed: %d %s", resetRec.Code, resetRec.Body.String())
	}
	if r := srv.Registry.CallTool("write_file", map[string]any{"path": mainFile, "content": "relocked-by-admin"}, sessCtx); !r.IsError || !strings.Contains(r.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected write_file to be re-locked with custom prompt after admin reset, got: %+v", r)
	}

	stdEnter := srv.Registry.CallTool("enter_plan_mode", map[string]any{"task": "Full standard compliant flow"}, sessCtx)
	stdRead := srv.Registry.CallTool("read_file", map[string]any{"path": mainFile}, sessCtx)
	stdExit := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Verify full standard flow triggers zero custom prompts",
		"findings":     "Checked app.go v2 content inside planning state",
		"steps":        []any{"Update helper.go and then verify workspace_switch relock"},
		"verification": "Assert zero custom prompt triggers and relock on workspace_switch",
	}, sessCtx)
	stdWrite := srv.Registry.CallTool("write_file", map[string]any{"path": extraFile, "content": "package app\nfunc Helper() int { return 4 }\n"}, sessCtx)
	for label, res := range map[string]core.ToolResult{
		"enter_plan_mode": stdEnter,
		"read_file":       stdRead,
		"exit_plan_mode":  stdExit,
		"write_file":      stdWrite,
	} {
		if res.IsError || strings.Contains(res.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
			t.Fatalf("standard compliant step %s must succeed without triggering custom prompt, got: %+v", label, res)
		}
	}

	// Verify workspace_switch immediately re-locks active turn
	swRes := srv.Registry.CallTool("workspace_switch", map[string]any{"target_workspace_dir": otherDir}, sessCtx)
	if swRes.IsError {
		t.Fatalf("workspace_switch failed: %+v", swRes)
	}
	if r := srv.Registry.CallTool("write_file", map[string]any{"path": filepath.Join(otherDir, "new.txt"), "content": "nope"}, sessCtx); !r.IsError || !strings.Contains(r.Content[0].Text, "CUSTOM_PLAN_PROMPT_SENTINEL") {
		t.Fatalf("expected write_file to be re-locked with custom prompt after workspace_switch, got: %+v", r)
	}

	// 12. Regression: failed or unknown whitelisted research tools must NOT credit researchCalls
	cfg.UpdateState(func(cs *core.ConfigState) {
		cs.PlanModeWhitelist = []string{"read_file", "ghostmcp__*"}
	})
	if r := srv.Registry.CallTool("enter_plan_mode", map[string]any{"task": "Verify failed research does not unlock", "reset_research": true}, sessCtx); r.IsError {
		t.Fatalf("enter_plan_mode failed: %+v", r)
	}
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": filepath.Join(otherDir, "does_not_exist.go")}, sessCtx); !r.IsError {
		t.Fatalf("expected read_file on missing file to fail, got: %+v", r)
	}
	if r := srv.Registry.CallTool("ghostmcp__nonexistent_tool", map[string]any{"q": "x"}, sessCtx); !r.IsError {
		t.Fatalf("expected unknown wildcard-matched upstream tool to fail, got: %+v", r)
	}
	if r := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Should still be blocked at zero research",
		"findings":     "Attempted only failing research tool calls",
		"steps":        []any{"Verify server rejects exit_plan_mode when researchCalls==0"},
		"verification": "Expect RESEARCHING error",
	}, sessCtx); !r.IsError || !strings.Contains(r.Content[0].Text, "researchCalls=0") {
		t.Fatalf("expected failed/unknown research calls not to credit researchCalls, got: %+v", r)
	}

	// 13. Regression: back-to-back exit_plan_mode submissions within the same second create distinct archive files (no _000 overwrite)
	otherFile := filepath.Join(otherDir, "sample.txt")
	_ = os.WriteFile(otherFile, []byte("ok\n"), 0o644)
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": otherFile}, sessCtx); r.IsError {
		t.Fatalf("expected valid read_file to succeed: %+v", r)
	}
	exitA := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "First plan archive in same second",
		"findings":     "Read sample.txt successfully in otherDir",
		"steps":        []any{"Submit first plan and check archive path"},
		"verification": "Verify distinct archive path",
	}, sessCtx)
	exitB := srv.Registry.CallTool("exit_plan_mode", map[string]any{
		"goal":         "Second plan archive in same second",
		"findings":     "Read sample.txt successfully in otherDir",
		"steps":        []any{"Submit second plan immediately and check archive path"},
		"verification": "Verify distinct archive path",
	}, sessCtx)
	var outA, outB struct {
		PlanArchivePath string `json:"planArchivePath"`
	}
	_ = json.Unmarshal([]byte(exitA.Content[0].Text), &outA)
	_ = json.Unmarshal([]byte(exitB.Content[0].Text), &outB)
	if exitA.IsError || exitB.IsError || outA.PlanArchivePath == "" || outB.PlanArchivePath == "" || outA.PlanArchivePath == outB.PlanArchivePath {
		t.Fatalf("expected distinct non-empty plan archive paths, got A=%q B=%q", outA.PlanArchivePath, outB.PlanArchivePath)
	}
	if _, err := os.Stat(outA.PlanArchivePath); err != nil {
		t.Fatalf("expected first archive file to exist: %v", err)
	}
	if _, err := os.Stat(outB.PlanArchivePath); err != nil {
		t.Fatalf("expected second archive file to exist: %v", err)
	}

	// 14. Regression: SavePlanModePrompt must not mutate in-memory prompt if disk persistence fails
	blockingFile := filepath.Join(t.TempDir(), "not_a_dir")
	_ = os.WriteFile(blockingFile, []byte("blocker"), 0o600)
	prevArtDir := cfg.State().ArtifactDir
	prevPrompt := cfg.State().PlanModePrompt
	cfg.UpdateState(func(cs *core.ConfigState) { cs.ArtifactDir = blockingFile })
	if err := cfg.SavePlanModePrompt("SHOULD_NOT_STICK_IN_MEMORY"); err == nil {
		t.Fatalf("expected SavePlanModePrompt to fail when ArtifactDir is a regular file")
	}
	if got := cfg.State().PlanModePrompt; got != prevPrompt {
		t.Fatalf("expected in-memory PlanModePrompt to remain unchanged on write error, got %q want %q", got, prevPrompt)
	}
	cfg.UpdateState(func(cs *core.ConfigState) { cs.ArtifactDir = prevArtDir })

	// 15. Regression: Admin UI restoreDefaultPlanWhitelist does not reset planModeTurnIdleSeconds, uses corePermKeys & _planDirty
	if strings.Contains(adminHTML, `body: JSON.stringify({ planModeWhitelist: defs, planModeTurnIdleSeconds: 45 })`) {
		t.Fatalf("restoreDefaultPlanWhitelist must not overwrite planModeTurnIdleSeconds")
	}
	for _, must := range []string{`countCoreEnabledPerms`, `markPlanFormDirty`, `_planDirty`} {
		if !strings.Contains(adminHTML, must) {
			t.Fatalf("expected admin HTML to contain %q", must)
		}
	}
}

func TestClaudeEnvFoldsPluginSkillsByDefault(t *testing.T) {
	baseTmp := t.TempDir()
	fakeClaudeHome := filepath.Join(baseTmp, ".claude")
	wsDir := filepath.Join(baseTmp, "workspace")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	_ = os.MkdirAll(wsDir, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)
	t.Setenv("USERPROFILE", baseTmp)
	t.Setenv("HOME", baseTmp)

	// 1. Global custom skills (normal, skillOverrides="name-only", skillOverrides="off")
	globalSkillDir := filepath.Join(fakeClaudeHome, "skills", "my-global-skill")
	_ = os.MkdirAll(globalSkillDir, 0o755)
	_ = os.WriteFile(filepath.Join(globalSkillDir, "SKILL.md"), []byte("---\nname: my-global-skill\ndescription: GLOBAL_CUSTOM_SKILL_FULL_DESC_OK\n---\n# Global Body\n"), 0o644)

	legacyDir := filepath.Join(fakeClaudeHome, "skills", "legacy-note")
	_ = os.MkdirAll(legacyDir, 0o755)
	_ = os.WriteFile(filepath.Join(legacyDir, "SKILL.md"), []byte("---\nname: legacy-note\ndescription: LEGACY_NOTE_DESC_OVERRIDDEN_NAME_ONLY\n---\n# Legacy Note\n"), 0o644)

	blockedDir := filepath.Join(fakeClaudeHome, "skills", "blocked-skill")
	_ = os.MkdirAll(blockedDir, 0o755)
	_ = os.WriteFile(filepath.Join(blockedDir, "SKILL.md"), []byte("---\nname: blocked-skill\ndescription: BLOCKED_SKILL_DESC_OVERRIDDEN_OFF\n---\n# Blocked\n"), 0o644)

	// 2. Active plugin `alpha` with overlapping manifest `skills` dir (./skills/alpha-direct + extra-skills to verify zero double-counting),
	//    direct skill, 2-level nested skill, pinned skill, manual-only skill (disable-model-invocation: true), colliding skill, and slash command
	alphaRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "test-market", "alpha", "1.0.0")
	_ = os.MkdirAll(filepath.Join(alphaRoot, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"alpha","version":"1.0.0","description":"Alpha test plugin","skills":["./skills/alpha-direct/","extra-skills"]}`), 0o644)

	directDir := filepath.Join(alphaRoot, "skills", "alpha-direct")
	_ = os.MkdirAll(directDir, 0o755)
	_ = os.WriteFile(filepath.Join(directDir, "SKILL.md"), []byte("---\nname: alpha-direct\ndescription: |-\n  ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD\n  ALPHA_DIRECT_SECOND_LINE_DETAIL\n---\n# Alpha Direct Body\nALPHA_DIRECT_BODY_CONTENT_OK\n"), 0o644)

	nestedDir := filepath.Join(alphaRoot, "skills", "group", "alpha-nested")
	_ = os.MkdirAll(nestedDir, 0o755)
	_ = os.WriteFile(filepath.Join(nestedDir, "SKILL.md"), []byte("---\nname: alpha-nested\ndescription: |-\n  ALPHA_NESTED_PLUGIN_SKILL_DESC_SHOULD_FOLD\n  ALPHA_NESTED_SECOND_LINE_DETAIL\n---\n# Alpha Nested Body\n"), 0o644)

	ketchupDir := filepath.Join(alphaRoot, "extra-skills", "ketchup")
	_ = os.MkdirAll(ketchupDir, 0o755)
	_ = os.WriteFile(filepath.Join(ketchupDir, "SKILL.md"), []byte("---\nname: ketchup\ndescription: Compact team summary helper\nwhen_to_use: Catch up on missed Slack and Git activity digest\n---\n# Ketchup Body\nKETCHUP_BODY_OK\n"), 0o644)

	pinnedDir := filepath.Join(alphaRoot, "skills", "alpha-pinned")
	_ = os.MkdirAll(pinnedDir, 0o755)
	_ = os.WriteFile(filepath.Join(pinnedDir, "SKILL.md"), []byte("---\nname: alpha-pinned\ndescription: ALPHA_PINNED_PLUGIN_SKILL_DESC_VISIBLE\n---\n# Alpha Pinned Body\n"), 0o644)

	manualDir := filepath.Join(alphaRoot, "skills", "manual-deploy")
	_ = os.MkdirAll(manualDir, 0o755)
	_ = os.WriteFile(filepath.Join(manualDir, "SKILL.md"), []byte("---\nname: manual-deploy\ndescription: MANUAL_DEPLOY_ONLY_DESC\ndisable-model-invocation: true\n---\n# Manual Deploy\nMANUAL_DEPLOY_BODY_OK\n"), 0o644)

	collideDir := filepath.Join(alphaRoot, "skills", "my-global-skill")
	_ = os.MkdirAll(collideDir, 0o755)
	_ = os.WriteFile(filepath.Join(collideDir, "SKILL.md"), []byte("---\nname: my-global-skill\ndescription: ALPHA_COLLIDING_SKILL_DESC\n---\n# Colliding Plugin Skill\n"), 0o644)

	cmdDir := filepath.Join(alphaRoot, "commands")
	_ = os.MkdirAll(cmdDir, 0o755)
	_ = os.WriteFile(filepath.Join(cmdDir, "quick.md"), []byte("---\ndescription: ALPHA_COMMAND_DESC_VISIBLE\n---\n# Alpha Quick Command\n"), 0o644)

	// 3. Active plugin `beta` with a single plugin-root SKILL.md (no skills/ folder)
	betaRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "test-market", "beta", "1.0.0")
	_ = os.MkdirAll(filepath.Join(betaRoot, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(betaRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"beta","version":"1.0.0","description":"Beta root-skill plugin"}`), 0o644)
	_ = os.WriteFile(filepath.Join(betaRoot, "SKILL.md"), []byte("---\ndescription: BETA_ROOT_SKILL_DESC_SHOULD_FOLD\n---\n# Beta Root Body\nBETA_ROOT_BODY_OK\n"), 0o644)

	// 4. Non-strict marketplace bundle plugin `docpack@doc-market` (ONLY .claude-plugin/marketplace.json, no plugin.json!)
	//    Only `./skills/docx` is declared for `docpack`; `./skills/uninstalled-extra` in the same repo must NOT leak.
	docpackRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "doc-market", "docpack", "1.0.0")
	_ = os.MkdirAll(filepath.Join(docpackRoot, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(docpackRoot, ".claude-plugin", "marketplace.json"), []byte(`{
		"name": "doc-market",
		"metadata": {"version": "1.0.0"},
		"plugins": [
			{"name": "docpack", "description": "Marketplace sub-plugin bundle", "source": "./", "strict": false, "skills": ["./skills/docx"]},
			{"name": "other-uninstalled", "source": "./", "strict": false, "skills": ["./skills/uninstalled-extra"]},
			{"name": "remote-sibling", "source": {"source": "github", "repo": "anthropics/skills"}}
		]
	}`), 0o644)
	_ = os.MkdirAll(filepath.Join(docpackRoot, "skills", "docx"), 0o755)
	_ = os.WriteFile(filepath.Join(docpackRoot, "skills", "docx", "SKILL.md"), []byte("---\nname: docx\ndescription: DOCPACK_DOCX_DESC_SHOULD_FOLD\n---\n# DOCX\nDOCX_BODY_OK\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(docpackRoot, "skills", "uninstalled-extra"), 0o755)
	_ = os.WriteFile(filepath.Join(docpackRoot, "skills", "uninstalled-extra", "SKILL.md"), []byte("---\nname: uninstalled-extra\ndescription: SHOULD_NEVER_LOAD_UNINSTALLED_SUBPLUGIN\n---\n# Extra\n"), 0o644)

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"alpha@test-market": []map[string]any{{"scope": "user", "installPath": alphaRoot, "version": "1.0.0"}},
			"beta@test-market":  []map[string]any{{"scope": "user", "installPath": betaRoot, "version": "1.0.0"}},
			"docpack@doc-market": []map[string]any{{"scope": "user", "installPath": docpackRoot, "version": "1.0.0"}},
		},
	})
	_ = os.MkdirAll(filepath.Join(fakeClaudeHome, "plugins"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), []byte(`{
		"enabledPlugins": {"alpha@test-market": true, "beta@test-market": true, "docpack@doc-market": true},
		"skillOverrides": {"legacy-note": "name-only", "blocked-skill": "off", "docx": "off"}
	}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"PINNED_SKILLS":          "alpha-pinned",
		"SECRET_KEY":             "fold-default-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()
	authCtx := core.AuthContext{Kind: "secret-key"}

	// Case 1: Default claude_env folds unpinned plugin skills grouped by plugin even when payload is tiny (< 15 KB)
	defRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, authCtx)
	if defRes.IsError {
		t.Fatalf("default claude_env failed: %+v", defRes)
	}
	defRaw := defRes.Content[0].Text
	if len(defRaw) >= 15000 {
		t.Fatalf("expected small payload well below 56 KB guard, got %d bytes", len(defRaw))
	}
	var defParsed struct {
		PluginSkillsMode          string                     `json:"pluginSkillsMode"`
		Plugins                   []core.ClaudePluginSummary `json:"plugins"`
		SkillsCount               int                        `json:"skillsCount"`
		Skills                    []core.ClaudeSkillEntry    `json:"skills"`
		DeferredPluginSkillsCount int                        `json:"deferredPluginSkillsCount"`
		DeferredPluginSkills      map[string][]string        `json:"deferredPluginSkills"`
		DeferredSkillsCount       int                        `json:"deferredSkillsCount"`
		DeferredSkills            []string                   `json:"deferredSkills"`
		ManualOnlySkillsCount     int                        `json:"manualOnlySkillsCount"`
	}
	if err := json.Unmarshal([]byte(defRaw), &defParsed); err != nil {
		t.Fatalf("failed to parse default claude_env JSON: %v\n%s", err, defRaw)
	}
	if defParsed.PluginSkillsMode != "deferred" {
		t.Fatalf("expected default pluginSkillsMode='deferred', got %q", defParsed.PluginSkillsMode)
	}
	// Verify exact deduplicated non-overlapping plugin counts (alpha: 6 unique skills + 1 command, NOT 7 skills; docpack: 1, NOT 2)
	plugByName := map[string]core.ClaudePluginSummary{}
	for _, p := range defParsed.Plugins {
		plugByName[p.Name] = p
	}
	if plugByName["alpha"].SkillsCount != 6 || plugByName["alpha"].CommandsCount != 1 ||
		plugByName["beta"].SkillsCount != 1 || plugByName["beta"].CommandsCount != 0 ||
		plugByName["docpack"].SkillsCount != 1 || plugByName["docpack"].CommandsCount != 0 {
		t.Fatalf("unexpected deduplicated plugin counts: alpha=%+v (want skills=6,cmds=1), beta=%+v (want skills=1,cmds=0), docpack=%+v (want skills=1,cmds=0)",
			plugByName["alpha"], plugByName["beta"], plugByName["docpack"])
	}
	if defParsed.SkillsCount != len(defParsed.Skills) {
		t.Fatalf("expected skillsCount (%d) == len(skills) (%d)", defParsed.SkillsCount, len(defParsed.Skills))
	}
	if defParsed.DeferredPluginSkillsCount != 6 {
		t.Fatalf("expected 6 deferred plugin skills (4 alpha + 1 beta + 1 docpack), got count=%d map=%v", defParsed.DeferredPluginSkillsCount, defParsed.DeferredPluginSkills)
	}
	alphaDeferred := map[string]bool{}
	for _, n := range defParsed.DeferredPluginSkills["alpha"] {
		alphaDeferred[n] = true
	}
	for _, want := range []string{"alpha-direct", "alpha-nested", "alpha:my-global-skill", "ketchup"} {
		if !alphaDeferred[want] {
			t.Fatalf("expected deferredPluginSkills['alpha'] to contain %q, got %v", want, defParsed.DeferredPluginSkills["alpha"])
		}
	}
	if len(defParsed.DeferredPluginSkills["beta"]) != 1 || defParsed.DeferredPluginSkills["beta"][0] != "beta" {
		t.Fatalf("expected deferredPluginSkills['beta']=['beta'], got %v", defParsed.DeferredPluginSkills["beta"])
	}
	if len(defParsed.DeferredPluginSkills["docpack"]) != 1 || defParsed.DeferredPluginSkills["docpack"][0] != "docx" {
		t.Fatalf("expected deferredPluginSkills['docpack']=['docx'], got %v", defParsed.DeferredPluginSkills["docpack"])
	}
	if defParsed.DeferredSkillsCount != 1 || len(defParsed.DeferredSkills) != 1 || defParsed.DeferredSkills[0] != "legacy-note" {
		t.Fatalf("expected deferredSkillsCount=1 and deferredSkills=['legacy-note'], got count=%d list=%v", defParsed.DeferredSkillsCount, defParsed.DeferredSkills)
	}
	if defParsed.ManualOnlySkillsCount != 1 {
		t.Fatalf("expected manualOnlySkillsCount=1 for disable-model-invocation skill, got %d", defParsed.ManualOnlySkillsCount)
	}
	for _, forbidden := range []string{
		"ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD",
		"ALPHA_NESTED_PLUGIN_SKILL_DESC_SHOULD_FOLD",
		"BETA_ROOT_SKILL_DESC_SHOULD_FOLD",
		"DOCPACK_DOCX_DESC_SHOULD_FOLD",
		"uninstalled-extra",
		"SHOULD_NEVER_LOAD_UNINSTALLED_SUBPLUGIN",
		"LEGACY_NOTE_DESC_OVERRIDDEN_NAME_ONLY",
		"MANUAL_DEPLOY_ONLY_DESC",
		"manual-deploy",
		"blocked-skill",
		"BLOCKED_SKILL_DESC_OVERRIDDEN_OFF",
	} {
		if strings.Contains(defRaw, forbidden) {
			t.Fatalf("default claude_env must omit %q, got:\n%s", forbidden, defRaw)
		}
	}
	for _, must := range []string{"GLOBAL_CUSTOM_SKILL_FULL_DESC_OK", "ALPHA_PINNED_PLUGIN_SKILL_DESC_VISIBLE", "alpha:quick", "ALPHA_COMMAND_DESC_VISIBLE"} {
		if !strings.Contains(defRaw, must) {
			t.Fatalf("default claude_env missing expected non-folded entry %q, got:\n%s", must, defRaw)
		}
	}

	// Case 2: pluginSkillsMode="summary" expands 1-line summary (including when_to_use) and omits deferredPluginSkills
	sumRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false, "pluginSkillsMode": "summary"}, authCtx)
	if sumRes.IsError {
		t.Fatalf("summary claude_env failed: %+v", sumRes)
	}
	sumRaw := sumRes.Content[0].Text
	if strings.Contains(sumRaw, `"deferredPluginSkills"`) {
		t.Fatalf("expected summary mode under budget to omit deferredPluginSkills, got:\n%s", sumRaw)
	}
	if !strings.Contains(sumRaw, "ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD") || strings.Contains(sumRaw, "ALPHA_DIRECT_SECOND_LINE_DETAIL") {
		t.Fatalf("expected summary mode to include 1-line summary and strip line 2+, got:\n%s", sumRaw)
	}
	if !strings.Contains(sumRaw, "Catch up on missed Slack and Git activity digest") {
		t.Fatalf("expected summary mode to include when_to_use for ketchup, got:\n%s", sumRaw)
	}

	// Case 3: pluginSkillsMode="full" includes full multi-line plugin skill descriptions and disambiguated colliding skill
	fullRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false, "pluginSkillsMode": "full"}, authCtx)
	if fullRes.IsError {
		t.Fatalf("full claude_env failed: %+v", fullRes)
	}
	fullRaw := fullRes.Content[0].Text
	for _, must := range []string{
		"ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD",
		"ALPHA_DIRECT_SECOND_LINE_DETAIL",
		"ALPHA_NESTED_PLUGIN_SKILL_DESC_SHOULD_FOLD",
		"ALPHA_NESTED_SECOND_LINE_DETAIL",
		"BETA_ROOT_SKILL_DESC_SHOULD_FOLD",
		"ALPHA_COLLIDING_SKILL_DESC",
		"Catch up on missed Slack and Git activity digest",
	} {
		if !strings.Contains(fullRaw, must) {
			t.Fatalf("expected full mode to include %q, got:\n%s", must, fullRaw)
		}
	}

	// Case 4: skill_hub search (SkillSearch parity), <plugin>:<skill> load, manual-only load, and Plan Mode read whitelist
	searchRes := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "Slack digest"}, authCtx)
	if searchRes.IsError || !strings.Contains(searchRes.Content[0].Text, `"ketchup"`) {
		t.Fatalf("expected skill_hub search 'Slack digest' to find folded plugin skill 'ketchup', got %+v", searchRes)
	}
	manualSearch := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "manual-deploy"}, authCtx)
	if manualSearch.IsError || !strings.Contains(manualSearch.Content[0].Text, `"count":0`) || strings.Contains(manualSearch.Content[0].Text, `"name":"manual-deploy"`) {
		t.Fatalf("expected skill_hub search to hide disable-model-invocation skill by default, got %+v", manualSearch)
	}
	manualLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "manual-deploy"}, authCtx)
	if manualLoad.IsError || !strings.Contains(manualLoad.Content[0].Text, "MANUAL_DEPLOY_BODY_OK") {
		t.Fatalf("expected explicit skill_hub load of manual-deploy to succeed, got %+v", manualLoad)
	}
	nsLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "alpha:alpha-direct"}, authCtx)
	if nsLoad.IsError || !strings.Contains(nsLoad.Content[0].Text, "ALPHA_DIRECT_BODY_CONTENT_OK") {
		t.Fatalf("expected skill_hub load 'alpha:alpha-direct' to resolve plugin namespace, got %+v", nsLoad)
	}
	betaLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "beta"}, authCtx)
	if betaLoad.IsError || !strings.Contains(betaLoad.Content[0].Text, "BETA_ROOT_BODY_OK") {
		t.Fatalf("expected skill_hub load 'beta' root skill to succeed, got %+v", betaLoad)
	}
	// Collision-load parity: bare name loads user's global skill; plugin-prefixed name loads colliding plugin skill
	globalLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "my-global-skill"}, authCtx)
	if globalLoad.IsError || !strings.Contains(globalLoad.Content[0].Text, "# Global Body") || strings.Contains(globalLoad.Content[0].Text, "# Colliding Plugin Skill") {
		t.Fatalf("expected bare skill_hub load 'my-global-skill' to resolve user's global skill, got %+v", globalLoad)
	}
	collideLoad := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "alpha:my-global-skill"}, authCtx)
	if collideLoad.IsError || !strings.Contains(collideLoad.Content[0].Text, "# Colliding Plugin Skill") {
		t.Fatalf("expected prefixed skill_hub load 'alpha:my-global-skill' to resolve colliding plugin skill, got %+v", collideLoad)
	}
	// Sibling-tool leak guards: instructions, computer_status, and local_skills respect manual-only & folded boundaries
	if instr := srv.Registry.GetInstructions(); strings.Contains(instr, "manual-deploy") {
		t.Fatalf("expected GetInstructions to omit manual-only skill 'manual-deploy', got:\n%s", instr)
	}
	csRes := srv.Registry.CallTool("computer_status", map[string]any{"includeSkillDetails": true}, authCtx)
	if csRes.IsError {
		t.Fatalf("computer_status(includeSkillDetails=true) failed: %+v", csRes)
	}
	csRaw := csRes.Content[0].Text
	if strings.Contains(csRaw, "manual-deploy") || strings.Contains(csRaw, "ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD") {
		t.Fatalf("expected computer_status to omit manual-only skills and folded plugin skill descriptions, got:\n%s", csRaw)
	}
	if !strings.Contains(csRaw, "GLOBAL_CUSTOM_SKILL_FULL_DESC_OK") {
		t.Fatalf("expected computer_status to retain expanded global skill description, got:\n%s", csRaw)
	}
	lsUnfiltered := srv.Registry.CallTool("local_skills", map[string]any{"action": "list"}, authCtx)
	if lsUnfiltered.IsError {
		t.Fatalf("local_skills(action=list) failed: %+v", lsUnfiltered)
	}
	lsRaw := lsUnfiltered.Content[0].Text
	if strings.Contains(lsRaw, "manual-deploy") || strings.Contains(lsRaw, "ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD") {
		t.Fatalf("expected unfiltered local_skills to omit manual-only skills and folded plugin skill descriptions, got:\n%s", lsRaw)
	}
	if !strings.Contains(lsRaw, "GLOBAL_CUSTOM_SKILL_FULL_DESC_OK") {
		t.Fatalf("expected unfiltered local_skills to retain expanded global skill description, got:\n%s", lsRaw)
	}
	lsQuery := srv.Registry.CallTool("local_skills", map[string]any{"action": "list", "query": "Slack digest"}, authCtx)
	if lsQuery.IsError || !strings.Contains(lsQuery.Content[0].Text, `"ketchup"`) {
		t.Fatalf("expected local_skills query='Slack digest' to match folded plugin skill 'ketchup', got %+v", lsQuery)
	}
	// Plan Mode hard gate must permit skill_hub(action="search") under skill_hub:read
	cfg.UpdateState(func(cs *core.ConfigState) { cs.PlanModeGate = true })
	planSearch := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "Slack digest"}, core.AuthContext{Kind: "secret-key", CallerID: "plan-search-check"})
	cfg.UpdateState(func(cs *core.ConfigState) { cs.PlanModeGate = false })
	if planSearch.IsError || !strings.Contains(planSearch.Content[0].Text, `"ketchup"`) {
		t.Fatalf("expected Plan Mode whitelist (skill_hub:read) to allow skill_hub action='search', got %+v", planSearch)
	}

	// Case 5: Admin HTML & POST /api/ui/admin/skills persists PLUGIN_SKILLS_MODE to .env and updates default claude_env + ContextMode
	adminHTML := ui.RenderAdminConsoleHTML("test-node", core.Version, "zh-CN", "zh-CN")
	for _, must := range []string{`id="pluginSkillsModeSelect"`, `id="skillTabFolded"`, `setPluginSkillsMode`} {
		if !strings.Contains(adminHTML, must) {
			t.Fatalf("expected rendered /admin HTML to contain %q", must)
		}
	}
	h := srv.Handler()
	reqBody := []byte(`{"pluginSkillsMode":"summary"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Secret-Key", "fold-default-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pluginSkillsMode":"summary"`) {
		t.Fatalf("expected POST /api/ui/admin/skills to update pluginSkillsMode='summary', status=%d body=%s", rec.Code, rec.Body.String())
	}
	envRaw, _ := os.ReadFile(filepath.Join(wsDir, ".env"))
	if !strings.Contains(string(envRaw), "PLUGIN_SKILLS_MODE=summary") {
		t.Fatalf("expected .env to persist PLUGIN_SKILLS_MODE=summary, got:\n%s", string(envRaw))
	}
	_, discovered, _ := core.DiscoverSkillsDetailed(cfg.State())
	ctxByName := map[string]string{}
	for _, ds := range discovered {
		ctxByName[ds.Name] = ds.ContextMode
	}
	if ctxByName["alpha-direct"] != "summary" || ctxByName["manual-deploy"] != "manual-only" || ctxByName["legacy-note"] != "folded" {
		t.Fatalf("unexpected DiscoveredSkill ContextMode values: alpha-direct=%q manual-deploy=%q legacy-note=%q",
			ctxByName["alpha-direct"], ctxByName["manual-deploy"], ctxByName["legacy-note"])
	}
	afterModeRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, authCtx)
	if afterModeRes.IsError || !strings.Contains(afterModeRes.Content[0].Text, `"pluginSkillsMode":"summary"`) || !strings.Contains(afterModeRes.Content[0].Text, "ALPHA_DIRECT_PLUGIN_SKILL_DESC_SHOULD_FOLD") {
		t.Fatalf("expected default claude_env after admin update to use summary mode, got %+v", afterModeRes)
	}

	// Case 6: Regression — disabling & re-enabling a skill via /api/ui/admin/skills works under AUTO_ENABLE_SKILLS=1
	disReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader([]byte(`{"enabledSkills":[],"disabledSkills":["ketchup"]}`)))
	disReq.Header.Set("Content-Type", "application/json")
	disReq.Header.Set("X-Secret-Key", "fold-default-secret")
	disRec := httptest.NewRecorder()
	h.ServeHTTP(disRec, disReq)
	if disRec.Code != http.StatusOK || !strings.Contains(disRec.Body.String(), `"disabledSkills":["ketchup"]`) {
		t.Fatalf("expected POST /api/ui/admin/skills to persist and echo disabledSkills, status=%d body=%s", disRec.Code, disRec.Body.String())
	}
	disSearch := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "Slack digest"}, authCtx)
	if disSearch.IsError || strings.Contains(disSearch.Content[0].Text, `"ketchup"`) {
		t.Fatalf("expected disabled skill 'ketchup' to be excluded from skill_hub search even with AUTO_ENABLE_SKILLS=1, got %+v", disSearch)
	}
	reEnReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader([]byte(`{"enabledSkills":["ketchup"]}`)))
	reEnReq.Header.Set("Content-Type", "application/json")
	reEnReq.Header.Set("X-Secret-Key", "fold-default-secret")
	reEnRec := httptest.NewRecorder()
	h.ServeHTTP(reEnRec, reEnReq)
	if reEnRec.Code != http.StatusOK || strings.Contains(reEnRec.Body.String(), `"disabledSkills":["ketchup"]`) {
		t.Fatalf("expected re-enabling via enabledSkills to prune ketchup from disabledSkills, status=%d body=%s", reEnRec.Code, reEnRec.Body.String())
	}
	reEnSearch := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "Slack digest"}, authCtx)
	if reEnSearch.IsError || !strings.Contains(reEnSearch.Content[0].Text, `"ketchup"`) {
		t.Fatalf("expected re-enabled 'ketchup' to appear in skill_hub search again, got %+v", reEnSearch)
	}

	// Case 7: Regression — PINNED_SKILLS supports >10 items without truncation at 10
	cfg12 := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"PINNED_SKILLS": "p1,p2,p3,p4,p5,p6,p7,p8,p9,p10,p11,p12",
	})
	if len(cfg12.State().PinnedSkills) != 12 {
		t.Fatalf("expected PINNED_SKILLS to preserve all 12 items without 10-item cap, got %d (%v)", len(cfg12.State().PinnedSkills), cfg12.State().PinnedSkills)
	}
}

func TestV042SkillIdentityDisablePinBudgetAndScriptGuard(t *testing.T) {
	baseTmp := t.TempDir()
	fakeClaudeHome := filepath.Join(baseTmp, ".claude")
	wsDir := filepath.Join(baseTmp, "workspace")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	_ = os.MkdirAll(wsDir, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)
	t.Setenv("USERPROFILE", baseTmp)
	t.Setenv("HOME", baseTmp)
	t.Setenv("DOTENV_CONFIG_PATH", "")

	// 全局技能不是主工作区，但其 skills 目录会被自动授权。
	userFooDir := filepath.Join(fakeClaudeHome, "skills", "foo")
	_ = os.MkdirAll(filepath.Join(userFooDir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(userFooDir, "SKILL.md"), []byte("---\nname: foo\ndescription: USER_FOO_DESC\n---\nUSER_FOO_BODY\n"), 0o644)
	extScriptName := "hello.ps1"
	extScriptBody := "Write-Output 'EXT_SCRIPT_OK'\n"
	if runtime.GOOS != "windows" {
		extScriptName = "hello.sh"
		extScriptBody = "#!/bin/sh\necho EXT_SCRIPT_OK\n"
	}
	_ = os.WriteFile(filepath.Join(userFooDir, "scripts", extScriptName), []byte(extScriptBody), 0o755)

	// Workspace skill + script inside workspace
	wsSkillDir := filepath.Join(wsDir, ".claude", "skills", "ws-runner")
	_ = os.MkdirAll(filepath.Join(wsSkillDir, "scripts"), 0o755)
	_ = os.WriteFile(filepath.Join(wsSkillDir, "SKILL.md"), []byte("---\nname: ws-runner\ndescription: WS_RUNNER_DESC\n---\nWS_RUNNER_BODY\n"), 0o644)
	wsScriptName := "ok.ps1"
	wsScriptBody := "Write-Output 'WS_SCRIPT_OK'\n"
	if runtime.GOOS != "windows" {
		wsScriptName = "ok.sh"
		wsScriptBody = "#!/bin/sh\necho WS_SCRIPT_OK\n"
	}
	_ = os.WriteFile(filepath.Join(wsSkillDir, "scripts", wsScriptName), []byte(wsScriptBody), 0o755)

	// Global subagent `reviewer`
	_ = os.MkdirAll(filepath.Join(fakeClaudeHome, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "agents", "reviewer.md"), []byte("---\nname: reviewer\ndescription: USER_REVIEWER_AGENT\n---\nUSER_REVIEWER_BODY\n"), 0o644)

	// Plugin `alpha` with colliding skill `foo`, unique skill `ketchup`, and colliding agent `reviewer`
	alphaRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "test-market", "alpha", "1.0.0")
	_ = os.MkdirAll(filepath.Join(alphaRoot, ".claude-plugin"), 0o755)
	// 这个插件没有 MCP；声明的额外技能可以被发现，但不在默认 skills/ 授权范围内。
	outside := filepath.Join(alphaRoot, "extras", "outside")
	if err := os.MkdirAll(filepath.Join(outside, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("---\nname: outside\ndescription: approval test\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "scripts", extScriptName), []byte(extScriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alphaRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"alpha","version":"1.0.0","description":"Alpha plugin","skills":["./extras/outside"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(alphaRoot, "skills", "foo"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "skills", "foo", "SKILL.md"), []byte("---\nname: foo\ndescription: PLUGIN_ALPHA_FOO_DESC\n---\nPLUGIN_ALPHA_FOO_BODY\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "skills", "ketchup"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "skills", "ketchup", "SKILL.md"), []byte("---\nname: ketchup\ndescription: PLUGIN_KETCHUP_DESC\n---\nPLUGIN_KETCHUP_BODY\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "agents", "reviewer.md"), []byte("---\nname: reviewer\ndescription: PLUGIN_ALPHA_REVIEWER_AGENT\n---\nPLUGIN_ALPHA_REVIEWER_BODY\n"), 0o644)

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"alpha@test-market": []map[string]any{{"scope": "user", "installPath": alphaRoot, "version": "1.0.0"}},
		},
	})
	_ = os.MkdirAll(filepath.Join(fakeClaudeHome, "plugins"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), []byte(`{"enabledPlugins":{"alpha@test-market":true}}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS":    wsDir,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"ALLOW_SHELL":            "1",
		"ALLOW_UNSAFE_SHELL":     "1",
		"PINNED_SKILLS":          "foo",
		"SECRET_KEY":             "v042-regression-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()
	authCtx := core.AuthContext{Kind: "secret-key"}
	h := srv.Handler()

	// 1. Bug 4: Pinning user `foo` must NOT expand colliding plugin `alpha:foo`
	envRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, authCtx)
	if envRes.IsError {
		t.Fatalf("claude_env failed: %+v", envRes)
	}
	envRaw := envRes.Content[0].Text
	if strings.Contains(envRaw, "PLUGIN_ALPHA_FOO_DESC") {
		t.Fatalf("Bug 4 regression: pinning bare 'foo' unexpectedly expanded 'alpha:foo':\n%s", envRaw)
	}
	if !strings.Contains(envRaw, "USER_FOO_DESC") || !strings.Contains(envRaw, `"alpha:foo"`) {
		t.Fatalf("expected user 'foo' expanded and 'alpha:foo' folded, got:\n%s", envRaw)
	}

	// 2. 区分主工作区、自动授权的技能目录、可发现但未授权的外部目录。
	roots := cfg.State().AllowedRoots
	if len(roots) == 0 || !core.IsPathInside(roots[0], wsDir) || !core.IsInsideAnyRoot(roots, userFooDir) || core.IsInsideAnyRoot(roots, outside) {
		t.Fatalf("unexpected workspace or automatic roots: %v", roots)
	}
	autoRun := srv.Registry.CallTool("skill_hub", map[string]any{"action": "run_script", "skill_name": "foo", "script_name": extScriptName}, authCtx)
	if autoRun.IsError || !strings.Contains(autoRun.Content[0].Text, "EXT_SCRIPT_OK") {
		t.Fatalf("auto-authorized global skill failed: %+v", autoRun)
	}
	extRunBlocked := srv.Registry.CallTool("skill_hub", map[string]any{"action": "run_script", "skill_name": "alpha:outside", "script_name": extScriptName}, authCtx)
	if !extRunBlocked.IsError || !strings.Contains(extRunBlocked.Content[0].Text, "external_sub_mcp") {
		t.Fatalf("expected skill_hub run_script outside workspace to be rejected, got: %+v", extRunBlocked)
	}
	// 只模拟用户已确认后的工具调用，不依赖 Gemini 页面在线。
	extRunApproved := srv.Registry.CallTool("external_sub_mcp", map[string]any{"action": "run_skill_script", "skill_name": "alpha:outside", "script_name": extScriptName}, authCtx)
	if extRunApproved.IsError || !strings.Contains(extRunApproved.Content[0].Text, "EXT_SCRIPT_OK") {
		t.Fatalf("expected external_sub_mcp run_skill_script to succeed, got: %+v", extRunApproved)
	}
	wsRunOK := srv.Registry.CallTool("skill_hub", map[string]any{"action": "run_script", "skill_name": "ws-runner", "script_name": wsScriptName}, authCtx)
	if wsRunOK.IsError || !strings.Contains(wsRunOK.Content[0].Text, "WS_SCRIPT_OK") {
		t.Fatalf("expected in-workspace skill_hub run_script to succeed, got: %+v", wsRunOK)
	}

	// 3. Bug 1 & Bug 3: Disabling user `foo` and user `agent:reviewer` must block fallback AND local_skills(read)
	cfg.UpdateState(func(st *core.ConfigState) {
		st.DisabledSkills = []string{"foo", "agent:reviewer", "alpha:ketchup"}
	})
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "foo"}, authCtx); !res.IsError {
		t.Fatalf("Bug 1 regression: disabled user skill 'foo' unexpectedly loaded: %+v", res)
	}
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "alpha:foo"}, authCtx); res.IsError || !strings.Contains(res.Content[0].Text, "PLUGIN_ALPHA_FOO_BODY") {
		t.Fatalf("expected explicit 'alpha:foo' to remain loadable when user 'foo' is disabled, got: %+v", res)
	}
	if res := srv.Registry.CallTool("local_skills", map[string]any{"action": "read", "name": "foo", "includeDisabled": true}, authCtx); !res.IsError {
		t.Fatalf("Bug 3 regression: local_skills(read) returned body for disabled skill 'foo': %+v", res)
	}
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load_agent", "skill_name": "reviewer"}, authCtx); !res.IsError {
		t.Fatalf("Bug 3 regression: disabled user agent 'reviewer' unexpectedly loaded (or fell back to plugin): %+v", res)
	}
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "agent:reviewer"}, authCtx); !res.IsError {
		t.Fatalf("Bug 3 regression: skill_hub(load) returned disabled agent 'agent:reviewer': %+v", res)
	}
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load_agent", "skill_name": "alpha:reviewer"}, authCtx); res.IsError || !strings.Contains(res.Content[0].Text, "PLUGIN_ALPHA_REVIEWER_BODY") {
		t.Fatalf("expected enabled plugin agent 'alpha:reviewer' to load when user 'agent:reviewer' is disabled, got: %+v", res)
	}

	// 4. Bug 2: Plugin `ketchup` was disabled via stable ConfigKey `alpha:ketchup`; adding a same-name user skill `ketchup` must keep `alpha:ketchup` disabled and enable user `ketchup`
	userKetchupDir := filepath.Join(fakeClaudeHome, "skills", "ketchup")
	_ = os.MkdirAll(userKetchupDir, 0o755)
	_ = os.WriteFile(filepath.Join(userKetchupDir, "SKILL.md"), []byte("---\nname: ketchup\ndescription: USER_NEW_KETCHUP_DESC\n---\nUSER_NEW_KETCHUP_BODY\n"), 0o644)
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "ketchup"}, authCtx); res.IsError || !strings.Contains(res.Content[0].Text, "USER_NEW_KETCHUP_BODY") {
		t.Fatalf("Bug 2 regression: newly added user skill 'ketchup' should be enabled, got: %+v", res)
	}
	if res := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "alpha:ketchup"}, authCtx); !res.IsError {
		t.Fatalf("Bug 2 regression: disabled plugin 'alpha:ketchup' unexpectedly re-enabled after adding user 'ketchup': %+v", res)
	}

	// 5. Admin skills persist failure must return HTTP 500 and roll back in-memory ConfigState
	prevEnv := cfg.State().EnvFilePath
	prevDisabled := append([]string(nil), cfg.State().DisabledSkills...)
	blockingDir := filepath.Join(baseTmp, "env-is-dir")
	_ = os.MkdirAll(blockingDir, 0o755)
	cfg.UpdateState(func(st *core.ConfigState) { st.EnvFilePath = blockingDir })
	failReq := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader([]byte(`{"disabledSkills":["ws-runner"]}`)))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("X-Secret-Key", "v042-regression-secret")
	failRec := httptest.NewRecorder()
	h.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 when .env persist fails, got %d body=%s", failRec.Code, failRec.Body.String())
	}
	if strings.Join(cfg.State().DisabledSkills, ",") != strings.Join(prevDisabled, ",") {
		t.Fatalf("expected in-memory DisabledSkills to roll back on persist error: got %v want %v", cfg.State().DisabledSkills, prevDisabled)
	}
	cfg.UpdateState(func(st *core.ConfigState) { st.EnvFilePath = prevEnv })

	// 6. Bug 8: >56 KB protected user skills paginate losslessly within 56,000-byte chunks
	longDesc := strings.Repeat("用于学术检索与工程代码验证的中文详细触发条件说明。", 28)
	for i := 0; i < 125; i++ {
		d := filepath.Join(fakeClaudeHome, "skills", fmt.Sprintf("user-bulk-%03d", i))
		_ = os.MkdirAll(d, 0o755)
		content := fmt.Sprintf("---\nname: user-bulk-%03d\ndescription: %s #%03d\n---\n# Body %03d\n", i, longDesc, i, i)
		_ = os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(content), 0o644)
	}
	var assembled strings.Builder
	cursor := ""
	pages := 0
	for {
		callArgs := map[string]any{"syncMcp": false, "includePrompts": false}
		if cursor != "" {
			callArgs["cursor"] = cursor
		}
		pageRes := srv.Registry.CallTool("claude_env", callArgs, authCtx)
		if pageRes.IsError {
			t.Fatalf("paginated claude_env failed on page %d (cursor=%q): %+v", pages, cursor, pageRes)
		}
		rawPage := pageRes.Content[0].Text
		if len(rawPage) > 56000 {
			t.Fatalf("Bug 8 regression: paginated claude_env page %d exceeded 56,000 bytes: got %d", pages, len(rawPage))
		}
		var page struct {
			Paginated      bool   `json:"paginated"`
			BudgetExceeded bool   `json:"budgetExceeded"`
			TotalBytes     int    `json:"totalBytes"`
			HasMore        bool   `json:"hasMore"`
			NextCursor     string `json:"nextCursor"`
			Chunk          string `json:"chunk"`
		}
		if err := json.Unmarshal([]byte(rawPage), &page); err != nil {
			t.Fatalf("invalid page JSON: %v", err)
		}
		if !page.Paginated || !page.BudgetExceeded {
			t.Fatalf("expected paginated=true & budgetExceeded=true for 125 bulky user skills, got %+v", page)
		}
		assembled.WriteString(page.Chunk)
		pages++
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" || pages > 20 {
			t.Fatalf("unexpected pagination termination: pages=%d nextCursor=%q", pages, page.NextCursor)
		}
		cursor = page.NextCursor
	}
	if pages < 2 {
		t.Fatalf("expected multi-page response for 125 bulky user skills, got %d page(s)", pages)
	}
	var fullEnv struct {
		OK          bool                    `json:"ok"`
		SkillsCount int                     `json:"skillsCount"`
		Skills      []core.ClaudeSkillEntry `json:"skills"`
	}
	if err := json.Unmarshal([]byte(assembled.String()), &fullEnv); err != nil {
		t.Fatalf("concatenated chunks did not reconstruct valid JSON: %v", err)
	}
	if !fullEnv.OK || fullEnv.SkillsCount < 125 || len(fullEnv.Skills) != fullEnv.SkillsCount {
		t.Fatalf("reconstructed claude_env lost skills: ok=%v skillsCount=%d len=%d", fullEnv.OK, fullEnv.SkillsCount, len(fullEnv.Skills))
	}
}

func TestPerSkillContextModeSliderAndOverrides(t *testing.T) {
	baseTmp := t.TempDir()
	fakeClaudeHome := filepath.Join(baseTmp, ".claude")
	wsDir := filepath.Join(baseTmp, "workspace")
	_ = os.MkdirAll(fakeClaudeHome, 0o755)
	_ = os.MkdirAll(wsDir, 0o755)
	t.Setenv("CLAUDE_CONFIG_DIR", fakeClaudeHome)
	t.Setenv("USERPROFILE", baseTmp)
	t.Setenv("HOME", baseTmp)
	t.Setenv("DOTENV_CONFIG_PATH", "")

	// 1. User skills: user-fold (will be folded) & user-manual (will be manual-only)
	userFoldDir := filepath.Join(fakeClaudeHome, "skills", "user-fold")
	_ = os.MkdirAll(userFoldDir, 0o755)
	_ = os.WriteFile(filepath.Join(userFoldDir, "SKILL.md"), []byte("---\nname: user-fold\ndescription: USER_FOLD_UNIQUE_TRIGGER for bibliography checks\n---\nUSER_FOLD_BODY\n"), 0o644)

	userManualDir := filepath.Join(fakeClaudeHome, "skills", "user-manual")
	_ = os.MkdirAll(userManualDir, 0o755)
	_ = os.WriteFile(filepath.Join(userManualDir, "SKILL.md"), []byte("---\nname: user-manual\ndescription: USER_MANUAL_UNIQUE_TRIGGER for dangerous cleanup\n---\nUSER_MANUAL_BODY\n"), 0o644)

	// 2. Global subagents: ag-fold (will be folded) & ag-manual (will be manual-only)
	_ = os.MkdirAll(filepath.Join(fakeClaudeHome, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "agents", "ag-fold.md"), []byte("---\nname: ag-fold\ndescription: AGENT_FOLD_DESC\n---\nAGENT_FOLD_BODY\n"), 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "agents", "ag-manual.md"), []byte("---\nname: ag-manual\ndescription: AGENT_MANUAL_DESC\n---\nAGENT_MANUAL_BODY\n"), 0o644)

	// 3. Plugin `alpha`:
	//    - plug-expand (normal plugin skill, default folded -> override to expanded)
	//    - plug-pin-fold (pinned plugin skill -> override to folded, proving CustomMode > Pinned)
	//    - plug-front-manual (disable-model-invocation: true -> override to folded, then expanded)
	//    - command `alpha:plan` (commands/*.md, default expanded -> override to manual-only)
	alphaRoot := filepath.Join(fakeClaudeHome, "plugins", "cache", "test-market", "alpha", "1.0.0")
	_ = os.MkdirAll(filepath.Join(alphaRoot, ".claude-plugin"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, ".claude-plugin", "plugin.json"), []byte(`{"name":"alpha","version":"1.0.0","description":"Alpha plugin"}`), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "skills", "plug-expand"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "skills", "plug-expand", "SKILL.md"), []byte("---\nname: plug-expand\ndescription: PLUG_EXPAND_FULL_DESC\n---\nPLUG_EXPAND_BODY\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "skills", "plug-pin-fold"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "skills", "plug-pin-fold", "SKILL.md"), []byte("---\nname: plug-pin-fold\ndescription: PLUG_PIN_FOLD_DESC_HIDDEN\n---\nPLUG_PIN_FOLD_BODY\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "skills", "plug-front-manual"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "skills", "plug-front-manual", "SKILL.md"), []byte("---\nname: plug-front-manual\ndescription: PLUG_FRONT_MANUAL_KEYWORD release gate\ndisable-model-invocation: true\n---\nPLUG_FRONT_MANUAL_BODY\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "commands"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "commands", "plan.md"), []byte("---\ndescription: ALPHA_PLAN_CMD_DESC\n---\nALPHA_PLAN_CMD_BODY\n"), 0o644)
	// Same-name compatibility stub command (mirrors oh-my-claudecode commands/accounts.md -> skills/accounts/SKILL.md)
	_ = os.WriteFile(filepath.Join(alphaRoot, "commands", "plug-expand.md"), []byte("---\ndescription: \"\"\n---\nCompat stub forwarding to skills/plug-expand/SKILL.md\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(alphaRoot, "agents"), 0o755)
	_ = os.WriteFile(filepath.Join(alphaRoot, "agents", "bot.md"), []byte("---\nname: bot\ndescription: ALPHA_BOT_AGENT_DESC\n---\nALPHA_BOT_BODY\n"), 0o644)

	installedJSON, _ := json.Marshal(map[string]any{
		"version": 2,
		"plugins": map[string]any{
			"alpha@test-market": []map[string]any{{"scope": "user", "installPath": alphaRoot, "version": "1.0.0"}},
		},
	})
	_ = os.MkdirAll(filepath.Join(fakeClaudeHome, "plugins"), 0o755)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "plugins", "installed_plugins.json"), installedJSON, 0o644)
	_ = os.WriteFile(filepath.Join(fakeClaudeHome, "settings.json"), []byte(`{"enabledPlugins":{"alpha@test-market":true}}`), 0o644)

	cfg := core.NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS": wsDir,
		"AUTO_ENABLE_SKILLS":  "1",
		"PLUGIN_SKILLS_MODE":  "deferred",
		"PINNED_SKILLS":       "alpha:plug-pin-fold",
		"SECRET_KEY":          "slider-mode-secret",
	})
	srv := server.New(cfg)
	defer srv.Close()
	authCtx := core.AuthContext{Kind: "secret-key"}
	h := srv.Handler()

	// 1. Rendered /admin HTML must expose multi-node depth slider and new tabs
	adminHTML := ui.RenderAdminConsoleHTML("test-node", core.Version, "zh-CN", "zh-CN")
	for _, must := range []string{`depth-slider`, `setSkillModeByIdx`, `resetSkillModeByIdx`, `id="skillTabExpanded"`, `id="skillTabManual"`} {
		if !strings.Contains(adminHTML, must) {
			t.Fatalf("expected /admin HTML to contain %q", must)
		}
	}

	// 2. Submit per-skill modes via POST /api/ui/admin/skills and verify .env persistence + reload
	postPayload := map[string]any{
		"skillModes": map[string]string{
			"user-fold":               "folded",
			"user-manual":             "manual-only",
			"alpha:plug-expand":       "expanded",
			"alpha:plug-pin-fold":     "folded",
			"alpha:plug-front-manual": "folded",
			"alpha:plan":              "manual-only",
			"agent:ag-fold":           "folded",
			"agent:ag-manual":         "manual-only",
		},
	}
	postBody, _ := json.Marshal(postPayload)
	req := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader(postBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Secret-Key", "slider-mode-secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ui/admin/skills failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"skillModes"`) || !strings.Contains(rec.Body.String(), `"user-fold":"folded"`) {
		t.Fatalf("expected response to echo skillModes, got: %s", rec.Body.String())
	}
	envRaw, err := os.ReadFile(filepath.Join(wsDir, ".env"))
	if err != nil {
		t.Fatalf("failed to read persisted .env: %v", err)
	}
	envStr := string(envRaw)
	for _, expect := range []string{
		"SKILL_MODES=",
		"user-fold=folded",
		"user-manual=manual-only",
		"alpha:plug-expand=expanded",
		"alpha:plug-pin-fold=folded",
		"alpha:plug-front-manual=folded",
		"alpha:plan=manual-only",
		"agent:ag-fold=folded",
		"agent:ag-manual=manual-only",
	} {
		if !strings.Contains(envStr, expect) {
			t.Fatalf("expected persisted .env to contain %q, got:\n%s", expect, envStr)
		}
	}
	// Reload from disk and verify RuntimeConfig picks up SKILL_MODES cleanly
	if !cfg.Reload(true) {
		t.Fatalf("expected cfg.Reload(true) to succeed")
	}
	if got := cfg.State().SkillModes["alpha:plug-expand"]; got != "expanded" {
		t.Fatalf("expected reloaded SkillModes[alpha:plug-expand]='expanded', got %q", got)
	}

	// 3. Verify claude_env reflects every single per-skill & per-agent override
	envRes := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, authCtx)
	if envRes.IsError {
		t.Fatalf("claude_env failed: %+v", envRes)
	}
	var envDoc struct {
		OK                    bool                       `json:"ok"`
		Plugins               []core.ClaudePluginSummary `json:"plugins"`
		Skills                []core.ClaudeSkillEntry    `json:"skills"`
		DeferredSkills        []string                   `json:"deferredSkills"`
		DeferredPluginSkills  map[string][]string        `json:"deferredPluginSkills"`
		ManualOnlySkillsCount int                        `json:"manualOnlySkillsCount"`
		Agents                []core.ClaudeAgentEntry    `json:"agents"`
		DeferredAgents        []string                   `json:"deferredAgents"`
		ManualOnlyAgentsCount int                        `json:"manualOnlyAgentsCount"`
	}
	if err := json.Unmarshal([]byte(envRes.Content[0].Text), &envDoc); err != nil {
		t.Fatalf("invalid claude_env JSON: %v", err)
	}
	rawEnv := envRes.Content[0].Text

	// plug-expand must be expanded in skills; user-fold & plug-pin-fold & plug-front-manual must NOT have descriptions in skills
	if !strings.Contains(rawEnv, "PLUG_EXPAND_FULL_DESC") {
		t.Fatalf("expected alpha:plug-expand to be expanded in claude_env, got:\n%s", rawEnv)
	}
	for _, hiddenDesc := range []string{"USER_FOLD_UNIQUE_TRIGGER", "USER_MANUAL_UNIQUE_TRIGGER", "PLUG_PIN_FOLD_DESC_HIDDEN", "PLUG_FRONT_MANUAL_KEYWORD", "ALPHA_PLAN_CMD_DESC", "AGENT_FOLD_DESC", "AGENT_MANUAL_DESC"} {
		if strings.Contains(rawEnv, hiddenDesc) {
			t.Fatalf("did not expect folded/manual description %q in claude_env:\n%s", hiddenDesc, rawEnv)
		}
	}
	if !slices.Contains(envDoc.DeferredSkills, "user-fold") {
		t.Fatalf("expected user-fold in deferredSkills, got %v", envDoc.DeferredSkills)
	}
	alphaDef := envDoc.DeferredPluginSkills["alpha"]
	if !slices.Contains(alphaDef, "plug-pin-fold") || !slices.Contains(alphaDef, "plug-front-manual") {
		t.Fatalf("expected plug-pin-fold and plug-front-manual in deferredPluginSkills[alpha], got %v", alphaDef)
	}
	if envDoc.ManualOnlySkillsCount != 2 {
		t.Fatalf("expected manualOnlySkillsCount=2 (user-manual + alpha:plan), got %d", envDoc.ManualOnlySkillsCount)
	}
	if !slices.Contains(envDoc.DeferredAgents, "ag-fold") || envDoc.ManualOnlyAgentsCount != 1 {
		t.Fatalf("expected ag-fold in deferredAgents and manualOnlyAgentsCount=1, got deferred=%v manual=%d", envDoc.DeferredAgents, envDoc.ManualOnlyAgentsCount)
	}

	// 4. Verify skill_hub search & load parity
	// 4a. Folded user skill is searchable & loadable
	sFold := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "bibliography"}, authCtx)
	if sFold.IsError || !strings.Contains(sFold.Content[0].Text, `"user-fold"`) {
		t.Fatalf("expected folded user skill to be searchable, got: %+v", sFold)
	}
	if lFold := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "user-fold"}, authCtx); lFold.IsError || !strings.Contains(lFold.Content[0].Text, "USER_FOLD_BODY") {
		t.Fatalf("expected folded user skill to load cleanly, got: %+v", lFold)
	}
	// 4b. Manual-only user skill & command are hidden from default search, visible with include_manual=true, and loadable by name
	sMan := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "USER_MANUAL_UNIQUE_TRIGGER"}, authCtx)
	if sMan.IsError || !strings.Contains(sMan.Content[0].Text, `"count":0`) {
		t.Fatalf("expected manual-only user skill excluded from default search, got: %+v", sMan)
	}
	sManInc := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "USER_MANUAL_UNIQUE_TRIGGER", "include_manual": true}, authCtx)
	if sManInc.IsError || !strings.Contains(sManInc.Content[0].Text, `"user-manual"`) {
		t.Fatalf("expected manual-only user skill visible with include_manual=true, got: %+v", sManInc)
	}
	if lMan := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "user-manual"}, authCtx); lMan.IsError || !strings.Contains(lMan.Content[0].Text, "USER_MANUAL_BODY") {
		t.Fatalf("expected manual-only user skill to load by name, got: %+v", lMan)
	}
	if lCmd := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load", "skill_name": "alpha:plan"}, authCtx); lCmd.IsError || !strings.Contains(lCmd.Content[0].Text, "ALPHA_PLAN_CMD_BODY") {
		t.Fatalf("expected manual-only plugin command alpha:plan to load by name, got: %+v", lCmd)
	}
	// 4c. Frontmatter disable-model-invocation skill overridden to folded IS searchable!
	sFront := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "PLUG_FRONT_MANUAL_KEYWORD"}, authCtx)
	if sFront.IsError || !strings.Contains(sFront.Content[0].Text, `"plug-front-manual"`) {
		t.Fatalf("expected frontmatter manual-only skill overridden to folded to be searchable, got: %+v", sFront)
	}
	// 4d. Manual-only agent hidden from default search, loadable via load_agent; folded agent searchable
	sAgMan := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "AGENT_MANUAL_DESC"}, authCtx)
	if sAgMan.IsError || !strings.Contains(sAgMan.Content[0].Text, `"agentsCount":0`) {
		t.Fatalf("expected manual-only agent excluded from default search, got: %+v", sAgMan)
	}
	if lAgMan := srv.Registry.CallTool("skill_hub", map[string]any{"action": "load_agent", "skill_name": "ag-manual"}, authCtx); lAgMan.IsError || !strings.Contains(lAgMan.Content[0].Text, "AGENT_MANUAL_BODY") {
		t.Fatalf("expected manual-only agent to load via load_agent, got: %+v", lAgMan)
	}
	sAgFold := srv.Registry.CallTool("skill_hub", map[string]any{"action": "search", "query": "AGENT_FOLD_DESC"}, authCtx)
	if sAgFold.IsError || !strings.Contains(sAgFold.Content[0].Text, `"ag-fold"`) {
		t.Fatalf("expected folded agent to be searchable, got: %+v", sAgFold)
	}

	// 5. Overriding frontmatter manual-only skill to expanded puts full description in claude_env
	postBody2, _ := json.Marshal(map[string]any{
		"skillModes": map[string]string{
			"alpha:plug-front-manual": "expanded",
		},
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/ui/admin/skills", bytes.NewReader(postBody2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Secret-Key", "slider-mode-secret")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second POST /api/ui/admin/skills failed: status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	envRes2 := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "includePrompts": false}, authCtx)
	if envRes2.IsError || !strings.Contains(envRes2.Content[0].Text, "PLUG_FRONT_MANUAL_KEYWORD") {
		t.Fatalf("expected frontmatter manual-only skill overridden to expanded to expose full description in claude_env, got:\n%s", envRes2.Content[0].Text)
	}

	// 6. Verify exact count consistency across claude_env.plugins, skill_hub(list, include_manual=true), and local_skills(includeDisabled=true)
	var alphaPlug *core.ClaudePluginSummary
	for i := range envDoc.Plugins {
		if envDoc.Plugins[i].Name == "alpha" {
			alphaPlug = &envDoc.Plugins[i]
			break
		}
	}
	if alphaPlug == nil {
		t.Fatalf("expected plugin alpha in claude_env.plugins, got %+v", envDoc.Plugins)
	}
	// alpha has 3 skills (plug-expand, plug-pin-fold, plug-front-manual), 1 unique command (plan; compat stub plug-expand.md deduplicated), and 1 agent (bot)
	if alphaPlug.SkillsCount != 3 || alphaPlug.CommandsCount != 1 || alphaPlug.AgentsCount != 1 {
		t.Fatalf("expected alpha plugin counts skills=3 commands=1 agents=1 (deduping compat stub), got skills=%d commands=%d agents=%d",
			alphaPlug.SkillsCount, alphaPlug.CommandsCount, alphaPlug.AgentsCount)
	}
	shList := srv.Registry.CallTool("skill_hub", map[string]any{"action": "list", "plugin": "alpha", "include_manual": true}, authCtx)
	if shList.IsError {
		t.Fatalf("skill_hub(list, plugin=alpha) failed: %+v", shList)
	}
	var shDoc struct {
		Count       int `json:"count"`
		AgentsCount int `json:"agentsCount"`
	}
	if err := json.Unmarshal([]byte(shList.Content[0].Text), &shDoc); err != nil {
		t.Fatalf("invalid skill_hub list JSON: %v", err)
	}
	if shDoc.Count != alphaPlug.SkillsCount+alphaPlug.CommandsCount || shDoc.AgentsCount != alphaPlug.AgentsCount {
		t.Fatalf("skill_hub list counts (%d skills/cmds, %d agents) disagree with plugin summary (%d+%d, %d)",
			shDoc.Count, shDoc.AgentsCount, alphaPlug.SkillsCount, alphaPlug.CommandsCount, alphaPlug.AgentsCount)
	}
	lsAll := srv.Registry.CallTool("local_skills", map[string]any{"action": "list", "source": "plugin-alpha", "includeDisabled": true}, authCtx)
	if lsAll.IsError {
		t.Fatalf("local_skills(list, includeDisabled=true) failed: %+v", lsAll)
	}
	var lsDoc struct {
		Total   int                      `json:"total"`
		Skills  []core.DiscoveredSkill   `json:"skills"`
		Sources []core.SkillCandidateDir `json:"sources"`
	}
	if err := json.Unmarshal([]byte(lsAll.Content[0].Text), &lsDoc); err != nil {
		t.Fatalf("invalid local_skills JSON: %v", err)
	}
	if lsDoc.Total != shDoc.Count {
		t.Fatalf("expected local_skills(includeDisabled=true, source=plugin-alpha) total=%d matching skill_hub count=%d (agents excluded), got %d",
			shDoc.Count, shDoc.Count, lsDoc.Total)
	}
	for _, sk := range lsDoc.Skills {
		if sk.Kind == "agent" {
			t.Fatalf("local_skills must never include Kind=='agent' entries even with includeDisabled=true: %+v", sk)
		}
	}
	alphaSrcCount := -1
	for _, sc := range lsDoc.Sources {
		if sc.ID == "plugin-alpha" {
			alphaSrcCount = sc.Count
		}
		if sc.ID == "claude-agents" {
			t.Fatalf("local_skills sources should omit agent-only source 'claude-agents': %+v", lsDoc.Sources)
		}
	}
	if alphaSrcCount != shDoc.Count {
		t.Fatalf("expected local_skills source plugin-alpha count=%d matching skill_hub count=%d, got %d", shDoc.Count, shDoc.Count, alphaSrcCount)
	}
}





