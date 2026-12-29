// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: live zero-maintenance auto-sync of Claude Code MCP configs, ${VAR} expansion, .credentials.json mcpOAuth loading, Exa ?login anonymous fallback, and marketplace pollution cleanup.

package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/x500x/local-mcp-go/internal/core"
)

var claudeEnvVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// IsPlaceholderMCPServer detects documentation dummy servers such as example-server (mcp.example.com).
func IsPlaceholderMCPServer(sc ServerConfig) bool {
	lowName := strings.ToLower(strings.TrimSpace(sc.Name))
	if lowName == "example-server" || lowName == "example_server" {
		return true
	}
	rawURL := strings.TrimSpace(sc.URL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		lowURL := strings.ToLower(rawURL)
		return strings.Contains(lowURL, "mcp.example.com") || strings.Contains(lowURL, "//example.com")
	}
	host := strings.ToLower(u.Hostname())
	if host == "example.com" || host == "example.org" || host == "example.net" ||
		strings.HasSuffix(host, ".example.com") || strings.HasSuffix(host, ".example.org") || strings.HasSuffix(host, ".example.net") {
		return true
	}
	return false
}

// ExpandClaudeString expands Claude Code ${VAR} and ${VAR:-default} references.
// Unresolved variables with no default evaluate to "" and are recorded in missing.
func ExpandClaudeString(raw string, lookup func(string) (string, bool)) (string, []string) {
	if !strings.Contains(raw, "${") {
		return raw, nil
	}
	var missing []string
	seenMissing := make(map[string]bool)

	expanded := claudeEnvVarRe.ReplaceAllStringFunc(raw, func(match string) string {
		sub := claudeEnvVarRe.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		varName := sub[1]
		hasDefault := strings.Contains(match, ":-")
		defVal := ""
		if len(sub) >= 3 {
			defVal = sub[2]
		}
		if lookup != nil {
			if val, ok := lookup(varName); ok && strings.TrimSpace(val) != "" {
				return val
			}
		}
		if hasDefault {
			return defVal
		}
		if !seenMissing[varName] {
			seenMissing[varName] = true
			missing = append(missing, varName)
		}
		return ""
	})
	return expanded, missing
}

// SanitizeExaAnonymousURL removes the forced-OAuth ?login query flag (and auth-only agent_run tools)
// from mcp.exa.ai URLs when no OAuth token or EXA_API_KEY is present, allowing anonymous web_search_exa / web_fetch_exa to succeed.
func SanitizeExaAnonymousURL(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(u.Hostname(), "mcp.exa.ai") {
		return rawURL, false
	}
	changed := false
	if strings.HasSuffix(strings.ToLower(u.Path), "/mcp/oauth") {
		u.Path = strings.TrimSuffix(u.Path, "/oauth")
		u.Path = strings.TrimSuffix(u.Path, "/OAuth")
		changed = true
	}
	q := u.Query()
	if _, hasLogin := q["login"]; hasLogin {
		q.Del("login")
		changed = true
	}
	if toolsRaw := q.Get("tools"); toolsRaw != "" {
		parts := strings.Split(toolsRaw, ",")
		kept := make([]string, 0, len(parts))
		for _, p := range parts {
			t := strings.TrimSpace(p)
			if t == "" {
				continue
			}
			// agent_run and agent_run_status strictly require Exa login/API key
			if strings.EqualFold(t, "agent_run") || strings.EqualFold(t, "agent_run_status") {
				changed = true
				continue
			}
			kept = append(kept, t)
		}
		if len(kept) == 0 {
			q.Del("tools")
		} else if len(kept) != len(parts) {
			q.Set("tools", strings.Join(kept, ","))
		}
	}
	if !changed {
		return rawURL, false
	}
	u.RawQuery = q.Encode()
	return u.String(), true
}

func cloneServerConfig(sc ServerConfig) ServerConfig {
	cp := sc
	if len(sc.Args) > 0 {
		cp.Args = append([]string(nil), sc.Args...)
	}
	if len(sc.DisabledTools) > 0 {
		cp.DisabledTools = append([]string(nil), sc.DisabledTools...)
	}
	if len(sc.Env) > 0 {
		cp.Env = make(map[string]string, len(sc.Env))
		for k, v := range sc.Env {
			cp.Env[k] = v
		}
	}
	if len(sc.Headers) > 0 {
		cp.Headers = make(map[string]string, len(sc.Headers))
		for k, v := range sc.Headers {
			cp.Headers[k] = v
		}
	}
	return cp
}

func hasNonEmptyAuthHeader(hdrs map[string]string) bool {
	for k, v := range hdrs {
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "x-api-key") || strings.EqualFold(k, "api-key") {
			return true
		}
	}
	return false
}

func isMalformedEmptyAuthHeader(headerKey, headerVal string) bool {
	val := strings.TrimSpace(headerVal)
	if val == "" {
		return true
	}
	if strings.EqualFold(headerKey, "Authorization") {
		low := strings.ToLower(val)
		if low == "bearer" || low == "basic" || low == "token" || strings.Contains(val, "${") {
			return true
		}
	}
	return strings.Contains(val, "${")
}

// PrepareServerRuntimeConfig expands ${VAR} / ${VAR:-default}, injects Claude settings.json env & .credentials.json mcpOAuth tokens,
// strips malformed unexpanded Authorization headers, and applies Exa anonymous URL fallback when needed.
func PrepareServerRuntimeConfig(sc ServerConfig, workspaceRoots []string, extraVars map[string]string) (ServerConfig, []string) {
	return PrepareServerRuntimeConfigWithOAuth(sc, workspaceRoots, extraVars, nil, true)
}

// PrepareServerRuntimeConfigWithOAuth prepares runtime server config, optionally injecting live OAuthManager / Claude tokens
// when injectEphemeralAuth is true, while always preserving cp.RawURL before any anonymous URL sanitization.
func PrepareServerRuntimeConfigWithOAuth(sc ServerConfig, workspaceRoots []string, extraVars map[string]string, oauthMgr *OAuthManager, injectEphemeralAuth bool) (ServerConfig, []string) {
	cp := cloneServerConfig(sc)
	claudeSettings := core.LoadClaudeSettings(workspaceRoots)

	getRaw := func(k string) (string, bool) {
		if extraVars != nil {
			if v, ok := extraVars[k]; ok && strings.TrimSpace(v) != "" {
				return v, true
			}
		}
		if cp.Env != nil {
			if v, ok := cp.Env[k]; ok && strings.TrimSpace(v) != "" && !strings.Contains(v, "${") {
				return v, true
			}
		}
		if v := os.Getenv(k); strings.TrimSpace(v) != "" {
			return v, true
		}
		if v, ok := claudeSettings.Env[k]; ok && strings.TrimSpace(v) != "" {
			return v, true
		}
		return "", false
	}

	lookup := func(key string) (string, bool) {
		if v, ok := getRaw(key); ok {
			return v, true
		}
		switch key {
		case "GITHUB_PERSONAL_ACCESS_TOKEN":
			for _, alt := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
				if v, ok := getRaw(alt); ok {
					return v, true
				}
			}
		case "GITLAB_PERSONAL_ACCESS_TOKEN":
			if v, ok := getRaw("GITLAB_TOKEN"); ok {
				return v, true
			}
		case "EXA_API_KEY":
			if v, ok := getRaw("EXA_MCP_API_KEY"); ok {
				return v, true
			}
		}
		return "", false
	}

	var missingAuthVars []string
	seenMissing := make(map[string]bool)
	addMissing := func(vars []string) {
		for _, v := range vars {
			if v != "" && !seenMissing[v] {
				seenMissing[v] = true
				missingAuthVars = append(missingAuthVars, v)
			}
		}
	}

	// Expand stdio fields
	if cp.Command != "" {
		cp.Command, _ = ExpandClaudeString(cp.Command, lookup)
	}
	for i, arg := range cp.Args {
		cp.Args[i], _ = ExpandClaudeString(arg, lookup)
	}
	if cp.Cwd != "" {
		cp.Cwd, _ = ExpandClaudeString(cp.Cwd, lookup)
	}
	if len(cp.Env) > 0 {
		cleanedEnv := make(map[string]string, len(cp.Env))
		for k, v := range cp.Env {
			expVal, miss := ExpandClaudeString(v, lookup)
			if len(miss) > 0 && strings.TrimSpace(expVal) == "" {
				continue
			}
			cleanedEnv[k] = expVal
		}
		cp.Env = cleanedEnv
	}

	// Expand URL, RawURL & Headers
	if cp.RawURL != "" {
		cp.RawURL, _ = ExpandClaudeString(cp.RawURL, lookup)
	}
	if cp.URL != "" {
		var urlMiss []string
		cp.URL, urlMiss = ExpandClaudeString(cp.URL, lookup)
		addMissing(urlMiss)
		if cp.RawURL == "" {
			cp.RawURL = cp.URL
		}
	}
	origURL := cp.EffectiveRawURL()

	if len(cp.Headers) > 0 {
		cleanedHeaders := make(map[string]string, len(cp.Headers))
		for hk, hv := range cp.Headers {
			expVal, hMiss := ExpandClaudeString(hv, lookup)
			if len(hMiss) > 0 || isMalformedEmptyAuthHeader(hk, expVal) {
				addMissing(hMiss)
				continue
			}
			cleanedHeaders[hk] = strings.TrimSpace(expVal)
		}
		if len(cleanedHeaders) == 0 {
			cp.Headers = nil
		} else {
			cp.Headers = cleanedHeaders
		}
	}

	// Inject dedicated cc-bridge-mcp OAuth token, Claude Code OAuth Bearer token, or provider env key for HTTP/SSE servers
	if cp.Transport == "http" || cp.Transport == "sse" || (cp.Transport == "" && cp.URL != "") {
		hasOAuthToken := false
		if oauthMgr != nil {
			if injectEphemeralAuth {
				if bearer, err := oauthMgr.GetValidBearer(context.Background(), cp.Name, origURL, false); err == nil && bearer != "" {
					if origURL != "" {
						cp.URL = origURL
					}
					if cp.Headers == nil {
						cp.Headers = make(map[string]string)
					}
					cp.Headers["Authorization"] = "Bearer " + bearer
					missingAuthVars = nil
					hasOAuthToken = true
				}
			} else if oauthMgr.HasUsableCredentials(cp.Name, origURL) {
				if origURL != "" {
					cp.URL = origURL
				}
				missingAuthVars = nil
				hasOAuthToken = true
			}
		}

		if !hasOAuthToken && !hasNonEmptyAuthHeader(cp.Headers) {
			bearer := core.ResolveClaudeMCPOAuthBearer(cp.Name, origURL)
			if bearer == "" && cp.URL != origURL {
				bearer = core.ResolveClaudeMCPOAuthBearer(cp.Name, cp.URL)
			}
			if bearer != "" {
				if origURL != "" {
					cp.URL = origURL
				}
				if injectEphemeralAuth {
					if cp.Headers == nil {
						cp.Headers = make(map[string]string)
					}
					cp.Headers["Authorization"] = "Bearer " + bearer
				}
				missingAuthVars = nil
			} else if u, err := url.Parse(origURL); err == nil && strings.EqualFold(u.Hostname(), "mcp.exa.ai") {
				if exaKey, ok := lookup("EXA_API_KEY"); ok && exaKey != "" {
					if injectEphemeralAuth {
						if cp.Headers == nil {
							cp.Headers = make(map[string]string)
						}
						cp.Headers["x-api-key"] = exaKey
					}
					if cleaned, ok := SanitizeExaAnonymousURL(origURL); ok {
						cp.URL = cleaned
					}
					missingAuthVars = nil
				} else if u.Query().Get("exaApiKey") == "" {
					if cleaned, ok := SanitizeExaAnonymousURL(origURL); ok {
						cp.URL = cleaned
						missingAuthVars = nil
					}
				}
			} else if u, err := url.Parse(origURL); err == nil && strings.Contains(strings.ToLower(u.Hostname()), "gitlab") {
				if glTok, ok := lookup("GITLAB_PERSONAL_ACCESS_TOKEN"); ok && glTok != "" {
					if injectEphemeralAuth {
						if cp.Headers == nil {
							cp.Headers = make(map[string]string)
						}
						cp.Headers["Authorization"] = "Bearer " + glTok
					}
					missingAuthVars = nil
				}
			}
		}
	}

	sort.Strings(missingAuthVars)
	return cp, missingAuthVars
}

// ParseClaudeUserJSON extracts both top-level global mcpServers and per-project
// projects[<workspace>].mcpServers from Claude Code's ~/.claude.json.
func ParseClaudeUserJSON(raw []byte, workspaceRoots []string) []ServerConfig {
	var doc struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
		Projects   map[string]struct {
			MCPServers             map[string]json.RawMessage `json:"mcpServers"`
			DisabledMcpjsonServers []string                   `json:"disabledMcpjsonServers"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}

	byName := make(map[string]ServerConfig)
	var order []string

	mergeMap := func(m map[string]json.RawMessage, overwrite bool) {
		if len(m) == 0 {
			return
		}
		wrapped, err := json.Marshal(map[string]any{"mcpServers": m})
		if err != nil {
			return
		}
		parsed, err := ParseImportJSON(wrapped)
		if err != nil {
			return
		}
		for _, sc := range parsed {
			if IsPlaceholderMCPServer(sc) {
				continue
			}
			key := strings.ToLower(sc.Name)
			if _, exists := byName[key]; !exists {
				order = append(order, key)
				byName[key] = sc
			} else if overwrite {
				byName[key] = sc
			}
		}
	}

	// 1. Global user-scoped MCP servers
	mergeMap(doc.MCPServers, false)

	// 2. Project-scoped MCP servers matching any active workspace root
	if len(doc.Projects) > 0 && len(workspaceRoots) > 0 {
		normPath := func(p string) string {
			c := filepath.Clean(strings.TrimSpace(p))
			if runtime.GOOS == "windows" {
				c = strings.ToLower(c)
			}
			return c
		}
		rootSet := make(map[string]bool, len(workspaceRoots)*2)
		for _, r := range workspaceRoots {
			if r == "" {
				continue
			}
			rootSet[normPath(r)] = true
			if realR, err := filepath.EvalSymlinks(r); err == nil {
				rootSet[normPath(realR)] = true
			}
		}
		for projKey, projCfg := range doc.Projects {
			if rootSet[normPath(projKey)] {
				mergeMap(projCfg.MCPServers, true)
			}
		}
	}

	out := make([]ServerConfig, 0, len(order))
	for _, k := range order {
		out = append(out, byName[k])
	}
	return out
}

// DiscoverClaudeCodeServers discovers all MCP servers configured across Claude Code's active ecosystem.
func DiscoverClaudeCodeServers(selfPort int, workspaceRoots []string) []ServerConfig {
	return DiscoverClaudeCodeServersWithOAuth(selfPort, workspaceRoots, nil, true)
}

// DiscoverClaudeCodeServersWithOAuth discovers all MCP servers across Claude Code's active ecosystem:
//  1. <workspace>/.mcp.json (excluding disabledMcpjsonServers)
//  2. ~/.claude.json (both global mcpServers and matching projects[<workspace>].mcpServers)
//  3. ~/.claude/settings.json (if mcpServers present)
//  4. Installed & enabled Claude Code plugins (.mcp.json inside active plugins only, never marketplaces/*)
func DiscoverClaudeCodeServersWithOAuth(selfPort int, workspaceRoots []string, oauthMgr *OAuthManager, injectEphemeralAuth bool) []ServerConfig {
	claudeSettings := core.LoadClaudeSettings(workspaceRoots)
	primaryProj := ""
	for _, r := range workspaceRoots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean != "" && filepath.Dir(clean) != clean {
			primaryProj = clean
			break
		}
	}

	byName := make(map[string]ServerConfig)
	var order []string

	addList := func(list []ServerConfig, extraVars map[string]string, respectDisabledMcpjson bool) {
		for _, sc := range list {
			if isSelfServer(sc, selfPort) || IsPlaceholderMCPServer(sc) ||
				strings.Contains(strings.ToLower(sc.Name), "cc-bridge") ||
				strings.Contains(strings.ToLower(sc.Name), "claude-bridge") {
				continue
			}
			key := strings.ToLower(sc.Name)
			if respectDisabledMcpjson && claudeSettings.DisabledMcpjsonServers[key] {
				continue
			}
			if _, exists := byName[key]; exists {
				continue
			}
			prepared, missingVars := PrepareServerRuntimeConfigWithOAuth(sc, workspaceRoots, extraVars, oauthMgr, injectEphemeralAuth)
			prepared.Source = "claude-sync"
			if err := prepared.Normalize(); err != nil {
				continue
			}
			if (prepared.Transport == "http" || prepared.Transport == "sse") && len(missingVars) > 0 {
				prepared.Enabled = false
				prepared.AutoPauseHint = fmt.Sprintf(
					"已自动跳过：未检测到环境变量 %s（可在 Claude settings.json 中配置，或点击右侧「编辑」填入请求头后开启）",
					strings.Join(missingVars, ", "),
				)
			}
			byName[key] = prepared
			order = append(order, key)
		}
	}

	// 1. Workspace .mcp.json (highest priority)
	for _, r := range workspaceRoots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(clean, ".mcp.json")); err == nil && len(raw) > 0 {
			if parsed, perr := ParseImportJSON(raw); perr == nil {
				for i := range parsed {
					if parsed[i].Cwd == "" && parsed[i].Transport == "stdio" {
						parsed[i].Cwd = clean
					}
				}
				addList(parsed, map[string]string{"CLAUDE_PROJECT_DIR": clean}, true)
			}
		}
	}

	// 2. Claude Code ~/.claude.json (per-project + global)
	if uJson := core.ResolveClaudeUserJSON(); uJson != "" {
		if raw, err := os.ReadFile(uJson); err == nil && len(raw) > 0 {
			extra := map[string]string{}
			if primaryProj != "" {
				extra["CLAUDE_PROJECT_DIR"] = primaryProj
			}
			addList(ParseClaudeUserJSON(raw, workspaceRoots), extra, false)
		}
	}

	// 3. Claude Code ~/.claude/settings.json
	if cHome := core.ResolveClaudeHome(); cHome != "" {
		if raw, err := os.ReadFile(filepath.Join(cHome, "settings.json")); err == nil && len(raw) > 0 {
			if parsed, perr := ParseImportJSON(raw); perr == nil {
				addList(parsed, nil, false)
			}
		}
	}

	// 4. Installed & enabled Claude Code plugins' .mcp.json
	for _, p := range core.ScanClaudePlugins(workspaceRoots) {
		extra := map[string]string{
			"CLAUDE_PLUGIN_ROOT": p.Dir,
		}
		if p.DataDir != "" {
			extra["CLAUDE_PLUGIN_DATA"] = p.DataDir
		}
		if primaryProj != "" {
			extra["CLAUDE_PROJECT_DIR"] = primaryProj
		}
		for _, mf := range p.MCPFiles {
			if raw, err := os.ReadFile(mf); err == nil && len(raw) > 0 {
				if parsed, perr := ParseImportJSON(raw); perr == nil {
					for i := range parsed {
						if parsed[i].Cwd == "" && parsed[i].Transport == "stdio" {
							parsed[i].Cwd = p.Dir
						}
					}
					addList(parsed, extra, false)
				}
			}
		}
	}

	out := make([]ServerConfig, 0, len(order))
	for _, k := range order {
		out = append(out, byName[k])
	}
	return out
}

func serverSignature(name, transport, urlStr, command string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	tr := strings.ToLower(strings.TrimSpace(transport))
	if tr == "http" || tr == "sse" || urlStr != "" {
		u := strings.ToLower(strings.TrimSpace(urlStr))
		if idx := strings.IndexByte(u, '?'); idx > 0 {
			u = u[:idx]
		}
		u = strings.TrimRight(u, "/")
		return n + "|url|" + u
	}
	cmd := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	cmd = strings.TrimSuffix(cmd, ".exe")
	cmd = strings.TrimSuffix(cmd, ".cmd")
	cmd = strings.TrimSuffix(cmd, ".bat")
	return n + "|cmd|" + cmd
}

// DiscoverInactivePluginServerSignatures returns signatures of MCP servers defined inside
// uninstalled marketplace catalogs (~/.claude/plugins/marketplaces/*) and disabled plugin caches,
// enabling self-healing removal of entries persisted to mcp_servers.json by older builds.
func DiscoverInactivePluginServerSignatures(workspaceRoots []string) map[string]bool {
	sigs := make(map[string]bool)
	for _, mf := range core.ScanInactiveClaudePluginMCPFiles(workspaceRoots) {
		raw, err := os.ReadFile(mf)
		if err != nil || len(raw) == 0 {
			continue
		}
		parsed, err := ParseImportJSON(raw)
		if err != nil {
			continue
		}
		for _, sc := range parsed {
			sigs[serverSignature(sc.Name, sc.Transport, sc.URL, sc.Command)] = true
			sigs["name|"+strings.ToLower(strings.TrimSpace(sc.Name))] = true
		}
	}
	return sigs
}

// SyncClaudeCodeServers reconciles active Claude Code MCP servers into the live Manager,
// prunes stale/placeholder marketplace entries, and connects newly active servers.
func (m *Manager) SyncClaudeCodeServers() int {
	return m.reconcileClaudeServers(true)
}

func hasCustomManualCredentials(sc ServerConfig) bool {
	if sc.Source == "claude-sync" {
		// claude-sync entries do not contain user-typed manual headers unless edited in /admin (which flips Source to "manual")
		return false
	}
	for _, v := range sc.Headers {
		trimmed := strings.TrimSpace(v)
		if trimmed != "" && !strings.Contains(trimmed, "${") &&
			!strings.EqualFold(trimmed, "Bearer") && !strings.EqualFold(trimmed, "Basic") {
			return true
		}
	}
	return false
}

func (m *Manager) reconcileClaudeServers(connectImmediately bool) int {
	if m == nil || m.config == nil {
		return 0
	}
	m.syncMu.Lock()

	s := m.config.State()
	autoSync := s.AutoSyncClaudeMCP

	var discovered []ServerConfig
	activeByLower := make(map[string]ServerConfig)
	if autoSync {
		discovered = DiscoverClaudeCodeServersWithOAuth(s.Port, s.ConfiguredRoots(), m.oauth, false)
		for _, sc := range discovered {
			activeByLower[strings.ToLower(sc.Name)] = sc
		}
	}
	inactivePluginSigs := DiscoverInactivePluginServerSignatures(s.ConfiguredRoots())

	var toClose []*Client
	var toConnect []string
	dirtyPersist := false

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.syncMu.Unlock()
		return 0
	}
	// Step 1: Prune placeholder servers & stale/legacy marketplace-polluted entries
	for name, ms := range m.servers {
		low := strings.ToLower(name)
		if IsPlaceholderMCPServer(ms.cfg) {
			if c := ms.detachLocked(); c != nil {
				toClose = append(toClose, c)
			}
			delete(m.servers, name)
			dirtyPersist = true
			continue
		}
		if autoSync {
			if _, stillActive := activeByLower[low]; !stillActive {
				if ms.cfg.Source == "claude-sync" {
					if c := ms.detachLocked(); c != nil {
						toClose = append(toClose, c)
					}
					delete(m.servers, name)
					dirtyPersist = true
					continue
				}
				// Legacy self-healing: entries saved with empty Source by older versions from marketplaces/
				sig := serverSignature(ms.cfg.Name, ms.cfg.Transport, ms.cfg.URL, ms.cfg.Command)
				if ms.cfg.Source == "" && inactivePluginSigs[sig] && !hasCustomManualCredentials(ms.cfg) {
					if c := ms.detachLocked(); c != nil {
						toClose = append(toClose, c)
					}
					delete(m.servers, name)
					dirtyPersist = true
					continue
				}
			}
		}
	}

	// Step 2: Merge active discovered Claude Code servers
	existingByLower := make(map[string]string, len(m.servers))
	for name := range m.servers {
		existingByLower[strings.ToLower(name)] = name
	}

	for _, sc := range discovered {
		low := strings.ToLower(sc.Name)
		if sc.Transport == "stdio" {
			if _, err := ResolveCommandPath(sc.Command); err != nil {
				continue
			}
		}
		if existName, exists := existingByLower[low]; exists {
			cur := m.servers[existName]
			if cur.cfg.Source == "manual" {
				if cur.cfg.RawURL == "" && sc.RawURL != "" {
					cur.cfg.RawURL = sc.RawURL
					dirtyPersist = true
				}
				continue
			}
			if cur.cfg.Source == "claude-sync" {
				nextCfg := sc
				nextCfg.Name = existName
				nextCfg.Prefix = cur.cfg.Prefix
				nextCfg.DisabledTools = append([]string(nil), cur.cfg.DisabledTools...)
				changed := connectionChanged(cur.cfg, nextCfg)
				if !changed {
					// Keep auto-paused 401/403 servers paused until connection config actually changes.
					if !cur.cfg.Enabled && cur.cfg.AutoPauseHint != "" {
						continue
					}
					if cur.cfg.RawURL != nextCfg.RawURL && nextCfg.RawURL != "" {
						cur.cfg.RawURL = nextCfg.RawURL
						dirtyPersist = true
					}
					if cur.cfg.Enabled && (cur.client == nil || cur.client.IsClosed()) && cur.attempt == nil && cur.status == "connecting" {
						toConnect = append(toConnect, existName)
					}
					continue
				}
				if c := cur.detachLocked(); c != nil {
					toClose = append(toClose, c)
				}
				m.servers[existName] = newManagedServer(nextCfg)
				if nextCfg.Enabled {
					toConnect = append(toConnect, existName)
				}
				dirtyPersist = true
				continue
			}
			// Upgrade legacy empty-source entry that matches active Claude Code config
			if cur.cfg.Source == "" && !hasCustomManualCredentials(cur.cfg) {
				sc.Name = existName
				sc.Prefix = cur.cfg.Prefix
				sc.DisabledTools = append([]string(nil), cur.cfg.DisabledTools...)
				if !sc.Enabled || connectionChanged(cur.cfg, sc) {
					if c := cur.detachLocked(); c != nil {
						toClose = append(toClose, c)
					}
					m.servers[existName] = newManagedServer(sc)
					if sc.Enabled {
						toConnect = append(toConnect, existName)
					}
				} else {
					cur.cfg = sc
					if (cur.client == nil || cur.client.IsClosed()) && cur.attempt == nil {
						cur.status = "connecting"
						cur.lastError = ""
						toConnect = append(toConnect, existName)
					}
				}
				dirtyPersist = true
			}
			continue
		}

		sc.Prefix = m.ensureUniquePrefixLocked(sc.Prefix, sc.Name)
		m.servers[sc.Name] = newManagedServer(sc)
		if sc.Enabled {
			toConnect = append(toConnect, sc.Name)
		}
		existingByLower[low] = sc.Name
	}

	if dirtyPersist {
		_ = m.persistLocked()
	}
	m.mu.Unlock()
	m.syncMu.Unlock()
	m.syncStdioRoots()

	for _, c := range toClose {
		c.Close()
	}

	if connectImmediately {
		for _, name := range toConnect {
			go func(n string) { _ = m.connectOneWithMode(n, true) }(name)
		}
	}
	if dirtyPersist || len(toConnect) > 0 || len(toClose) > 0 {
		m.notifyChanged()
	}
	return len(toConnect)
}

// 串行读取最新服务表，避免过期的扫描结果在删除或禁用后重新授权。
// 只在复制配置时持有服务表锁，不在该锁下访问磁盘。
func (m *Manager) syncStdioRoots() {
	if m.config == nil {
		return
	}
	m.syncMu.Lock()
	defer m.syncMu.Unlock()
	m.mu.RLock()
	var names []string
	for name, ms := range m.servers {
		if !m.closed && ms.cfg.Enabled && ms.cfg.Transport == "stdio" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var cwds, commands []string
	var args [][]string
	for _, name := range names {
		sc := m.servers[name].cfg
		cwds = append(cwds, sc.Cwd)
		commands = append(commands, sc.Command)
		args = append(args, append([]string(nil), sc.Args...))
	}
	m.mu.RUnlock()
	m.config.SyncStdioRoots(core.ExtractLocalMCPServerDirs(cwds, commands, args))
}

// CallDirectTool invokes a named server and raw toolName directly (used by sub_mcp and Gemini-approved external_sub_mcp).
func (m *Manager) CallDirectTool(serverName, toolName string, args map[string]any) (core.ToolResult, error) {
	if m == nil {
		return core.ToolResult{}, os.ErrNotExist
	}
	target := strings.TrimSpace(serverName)
	lookup := func() string {
		m.mu.RLock()
		defer m.mu.RUnlock()
		for name, ms := range m.servers {
			if strings.EqualFold(name, target) || strings.EqualFold(ms.cfg.Prefix, target) {
				return name
			}
		}
		return ""
	}
	resolvedName := lookup()
	if resolvedName == "" {
		m.SyncClaudeCodeServers()
		resolvedName = lookup()
	}
	if resolvedName == "" {
		return core.ErrorResult(os.ErrNotExist), os.ErrNotExist
	}
	res, ok := m.callServerTool(resolvedName, strings.TrimSpace(toolName), args)
	if !ok {
		return core.ErrorResult(os.ErrNotExist), os.ErrNotExist
	}
	return res, nil
}
