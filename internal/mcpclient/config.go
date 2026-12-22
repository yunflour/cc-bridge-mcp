package mcpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/i18n"
)

const (
	DefaultTimeoutMs = 30000
	ConfigFileName   = "mcp_servers.json"
)

var prefixSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// ServerConfig describes one upstream local/remote MCP server to aggregate.
type ServerConfig struct {
	Name          string            `json:"name"`
	Transport     string            `json:"transport,omitempty"` // "stdio" | "http" | "sse"
	Command       string            `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Cwd           string            `json:"cwd,omitempty"`
	URL           string            `json:"url,omitempty"`
	RawURL        string            `json:"rawUrl,omitempty"` // Unsanitized original URL (e.g. with ?login&tools=... before anonymous fallback)
	Headers       map[string]string `json:"headers,omitempty"`
	Enabled       bool              `json:"enabled"`
	Prefix        string            `json:"prefix,omitempty"`
	TimeoutMs     int               `json:"timeoutMs,omitempty"`
	DisabledTools []string          `json:"disabledTools,omitempty"`
	Source        string            `json:"source,omitempty"`        // "claude-sync" | "manual" | "import"
	AutoPauseHint string            `json:"autoPauseHint,omitempty"` // Reason when auto-paused due to missing env/auth
}

// EffectiveRawURL returns RawURL when present, falling back to URL.
func (c ServerConfig) EffectiveRawURL() string {
	if r := strings.TrimSpace(c.RawURL); r != "" {
		return r
	}
	return strings.TrimSpace(c.URL)
}

// ConfigFile is the on-disk JSON schema for mcp_servers.json.
type ConfigFile struct {
	Version int            `json:"version"`
	Servers []ServerConfig `json:"servers"`
}

// DiscoveredServer wraps a discovered ServerConfig with local preflight status.
type DiscoveredServer struct {
	ServerConfig
	Available bool   `json:"available"`
	Issue     string `json:"issue,omitempty"`
}

// DiscoveredSource represents MCP servers found in a local AI client config file.
type DiscoveredSource struct {
	Source  string             `json:"source"`
	Path    string             `json:"path"`
	Servers []DiscoveredServer `json:"servers"`
}

var resolvedCmdCache sync.Map // command -> resolved full path

// ResolveCommandPath finds a stdio executable on PATH, common user shim dirs, or via Everything/Spotlight index.
func ResolveCommandPath(command string) (string, error) {
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return "", fmt.Errorf("empty command")
	}
	if p, err := exec.LookPath(cmd); err == nil {
		return p, nil
	}
	// If it already looks like a path, don't scan user bin dirs or index.
	if strings.ContainsAny(cmd, `/\`) {
		return "", fmt.Errorf("executable not found: %s", cmd)
	}
	if cached, ok := resolvedCmdCache.Load(strings.ToLower(cmd)); ok {
		if p, _ := cached.(string); p != "" {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	home, _ := os.UserHomeDir()
	var dirs []string
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("APPDATA"); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
		if home != "" {
			dirs = append(dirs,
				filepath.Join(home, ".local", "bin"),
				filepath.Join(home, ".cargo", "bin"),
				filepath.Join(home, "scoop", "shims"),
			)
		}
		exts := []string{"", ".exe", ".cmd", ".bat"}
		for _, d := range dirs {
			for _, ext := range exts {
				cand := filepath.Join(d, cmd+ext)
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					resolvedCmdCache.Store(strings.ToLower(cmd), cand)
					return cand, nil
				}
			}
		}
		// Fallback: fast Everything IPC search for executables in venvs or non-PATH directories.
		if p := findExecutableViaIndex(cmd); p != "" {
			resolvedCmdCache.Store(strings.ToLower(cmd), p)
			return p, nil
		}
	} else if home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".cargo", "bin"),
			"/usr/local/bin",
			"/opt/homebrew/bin",
		)
		for _, d := range dirs {
			cand := filepath.Join(d, cmd)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				resolvedCmdCache.Store(strings.ToLower(cmd), cand)
				return cand, nil
			}
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", cmd)
}

func findExecutableViaIndex(cmd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	wants := map[string]int{
		strings.ToLower(cmd + ".exe"): 3,
		strings.ToLower(cmd + ".cmd"): 2,
		strings.ToLower(cmd + ".bat"): 1,
	}
	if strings.Contains(cmd, ".") {
		wants[strings.ToLower(cmd)] = 4
	}

	var bestPath string
	bestScore := -1
	for _, q := range []string{cmd + ".exe", cmd + ".cmd"} {
		paths, ok := core.QueryEverything(ctx, "", q, 40)
		if !ok {
			break
		}
		for _, p := range paths {
			base := strings.ToLower(filepath.Base(p))
			extScore, match := wants[base]
			if !match {
				continue
			}
			low := strings.ToLower(p)
			if strings.Contains(low, `$recycle.bin`) || strings.Contains(low, `\temp\`) || strings.Contains(low, `\cache\`) {
				continue
			}
			st, err := os.Stat(p)
			if err != nil || st.IsDir() {
				continue
			}
			score := extScore * 10
			if strings.Contains(low, `\.venv\scripts\`) || strings.Contains(low, `\venv\scripts\`) {
				score += 5
			} else if strings.Contains(low, `\scripts\`) || strings.Contains(low, `\bin\`) || strings.Contains(low, `\npm\`) {
				score += 4
			}
			if score > bestScore {
				bestScore = score
				bestPath = p
			}
		}
		if bestPath != "" {
			return bestPath
		}
	}
	return ""
}

func preflightDiscovered(sc ServerConfig) DiscoveredServer {
	ds := DiscoveredServer{ServerConfig: sc, Available: true}
	if sc.Transport == "stdio" {
		if _, err := ResolveCommandPath(sc.Command); err != nil {
			ds.Available = false
			ds.Issue = i18n.T("mcpclient.issue.cmd_not_found", sc.Command)
			return ds
		}
		// Check --directory / cwd if specified
		if sc.Cwd != "" {
			if st, err := os.Stat(sc.Cwd); err != nil || !st.IsDir() {
				ds.Available = false
				ds.Issue = i18n.T("mcpclient.issue.cwd_not_found", sc.Cwd)
				return ds
			}
		}
		for i := 0; i+1 < len(sc.Args); i++ {
			if sc.Args[i] == "--directory" {
				dir := sc.Args[i+1]
				if st, err := os.Stat(dir); err != nil || !st.IsDir() {
					ds.Available = false
					ds.Issue = i18n.T("mcpclient.issue.arg_dir_not_found", dir)
					return ds
				}
			}
		}
	}
	return ds
}

// Normalize validates and normalizes a ServerConfig in place.
func (c *ServerConfig) Normalize() error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return fmt.Errorf("server name is required")
	}
	c.Command = strings.TrimSpace(c.Command)
	c.URL = strings.TrimSpace(c.URL)
	c.Cwd = strings.TrimSpace(c.Cwd)
	c.Transport = strings.ToLower(strings.TrimSpace(c.Transport))

	switch c.Transport {
	case "", "auto":
		if c.URL != "" {
			c.Transport = "http"
		} else {
			c.Transport = "stdio"
		}
	case "streamable-http", "streamable_http", "http":
		c.Transport = "http"
	case "sse":
		c.Transport = "sse"
	case "stdio":
		c.Transport = "stdio"
	default:
		return fmt.Errorf("unsupported transport %q (expected stdio, http, or sse)", c.Transport)
	}

	if c.Transport == "stdio" && c.Command == "" {
		return fmt.Errorf("stdio server %q requires command", c.Name)
	}
	if (c.Transport == "http" || c.Transport == "sse") && c.URL == "" {
		return fmt.Errorf("%s server %q requires url", c.Transport, c.Name)
	}

	c.Prefix = SanitizePrefix(c.Prefix)
	if c.Prefix == "" {
		c.Prefix = SanitizePrefix(c.Name)
	}
	if c.Prefix == "" {
		c.Prefix = "mcp"
	}
	if c.TimeoutMs <= 0 {
		c.TimeoutMs = DefaultTimeoutMs
	}
	if c.TimeoutMs > 300000 {
		c.TimeoutMs = 300000
	}
	return nil
}

// SanitizePrefix converts an arbitrary name into a safe MCP tool prefix.
func SanitizePrefix(raw string) string {
	s := strings.TrimSpace(raw)
	s = prefixSanitizeRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_-")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// LoadConfigFile reads mcp_servers.json from disk. Missing file returns empty slice without error.
func LoadConfigFile(path string) ([]ServerConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cf ConfigFile
	if err := json.Unmarshal(b, &cf); err != nil {
		return nil, err
	}
	out := make([]ServerConfig, 0, len(cf.Servers))
	for _, s := range cf.Servers {
		if err := s.Normalize(); err != nil {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// SaveConfigFile atomically writes mcp_servers.json with 0600 permissions.
func SaveConfigFile(path string, servers []ServerConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	sorted := make([]ServerConfig, len(servers))
	copy(sorted, servers)
	sort.Slice(sorted, func(i, j int) bool {
		return strings.ToLower(sorted[i].Name) < strings.ToLower(sorted[j].Name)
	})
	b, err := json.MarshalIndent(ConfigFile{Version: 1, Servers: sorted}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ParseImportJSON parses standard Claude/Cursor/VSCode/generic MCP JSON formats into ServerConfig entries.
func ParseImportJSON(raw []byte) ([]ServerConfig, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("empty JSON input")
	}

	// 1. Array of ServerConfig
	if strings.HasPrefix(trimmed, "[") {
		var list []ServerConfig
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, fmt.Errorf("invalid JSON array: %w", err)
		}
		return normalizeImported(list)
	}

	// 2. Object wrapper: { "mcpServers": {...} } or { "servers": {...} } or bare map { "name": {...} }
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return nil, fmt.Errorf("invalid JSON object: %w", err)
	}

	var serverMap map[string]json.RawMessage
	for _, key := range []string{"mcpServers", "mcp_servers", "servers"} {
		if v, ok := root[key]; ok {
			// Could be an array under "servers"
			if strings.HasPrefix(strings.TrimSpace(string(v)), "[") {
				var list []ServerConfig
				if err := json.Unmarshal(v, &list); err == nil {
					return normalizeImported(list)
				}
			}
			var m map[string]json.RawMessage
			if err := json.Unmarshal(v, &m); err == nil {
				serverMap = m
				break
			}
		}
	}
	if serverMap == nil {
		// Check if root itself is a single ServerConfig (has command or url)
		if _, hasCmd := root["command"]; hasCmd {
			var single ServerConfig
			if err := json.Unmarshal([]byte(trimmed), &single); err == nil {
				if single.Name == "" {
					single.Name = "imported-mcp"
				}
				single.Enabled = true
				return normalizeImported([]ServerConfig{single})
			}
		}
		if _, hasURL := root["url"]; hasURL {
			var single ServerConfig
			if err := json.Unmarshal([]byte(trimmed), &single); err == nil {
				if single.Name == "" {
					single.Name = "imported-mcp"
				}
				single.Enabled = true
				return normalizeImported([]ServerConfig{single})
			}
		}
		serverMap = root
	}

	type rawEntry struct {
		Type          string            `json:"type"`
		Transport     string            `json:"transport"`
		Command       string            `json:"command"`
		Args          []string          `json:"args"`
		Env           map[string]string `json:"env"`
		Cwd           string            `json:"cwd"`
		URL           string            `json:"url"`
		ServerURL     string            `json:"serverUrl"`
		HTTPURL       string            `json:"httpUrl"`
		Headers       map[string]string `json:"headers"`
		Disabled      bool              `json:"disabled"`
		Enabled       *bool             `json:"enabled"`
		Prefix        string            `json:"prefix"`
		TimeoutMs     int               `json:"timeoutMs"`
		DisabledTools []string          `json:"disabledTools"`
	}

	keys := make([]string, 0, len(serverMap))
	for k := range serverMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []ServerConfig
	for _, name := range keys {
		var e rawEntry
		if err := json.Unmarshal(serverMap[name], &e); err != nil {
			continue
		}
		u := firstNonEmpty(e.URL, e.ServerURL, e.HTTPURL)
		if e.Command == "" && u == "" {
			continue
		}
		tr := firstNonEmpty(e.Transport, e.Type)
		enabled := !e.Disabled
		if e.Enabled != nil {
			enabled = *e.Enabled
		}
		sc := ServerConfig{
			Name:          name,
			Transport:     tr,
			Command:       e.Command,
			Args:          e.Args,
			Env:           e.Env,
			Cwd:           e.Cwd,
			URL:           u,
			Headers:       e.Headers,
			Enabled:       enabled,
			Prefix:        e.Prefix,
			TimeoutMs:     e.TimeoutMs,
			DisabledTools: e.DisabledTools,
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no valid MCP servers found in JSON")
	}
	return out, nil
}

func normalizeImported(list []ServerConfig) ([]ServerConfig, error) {
	out := make([]ServerConfig, 0, len(list))
	for _, sc := range list {
		if err := sc.Normalize(); err != nil {
			continue
		}
		out = append(out, sc)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no valid MCP servers found")
	}
	return out, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// isSelfServer prevents recursively mounting local-mcp-go into itself.
func isSelfServer(sc ServerConfig, selfPort int) bool {
	lowName := strings.ToLower(sc.Name)
	if strings.Contains(lowName, "localmcp") || strings.Contains(lowName, "local-mcp") {
		if sc.URL != "" && (strings.Contains(sc.URL, fmt.Sprintf(":%d/", selfPort)) || strings.Contains(sc.URL, "127.0.0.1")) {
			return true
		}
		if strings.Contains(strings.ToLower(sc.Command), "localmcp") {
			return true
		}
	}
	if selfPort > 0 && sc.URL != "" {
		needle := fmt.Sprintf("127.0.0.1:%d/", selfPort)
		needle2 := fmt.Sprintf("localhost:%d/", selfPort)
		if strings.Contains(sc.URL, needle) || strings.Contains(sc.URL, needle2) {
			return true
		}
	}
	return false
}

// DiscoverLocalMCPConfigs scans well-known local AI client config files on this machine,
// plus project-level .mcp.json files under extraRoots.
func DiscoverLocalMCPConfigs(selfPort int, extraRoots ...string) []DiscoveredSource {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}

	type candidate struct {
		source string
		path   string
		kind   string // "" (json) | "toml" | "sqlite" | "magpie" | "opencode" | "zed"
	}

	var candidates []candidate
	if runtime.GOOS == "windows" {
		appData := os.Getenv("APPDATA")
		if appData != "" {
			candidates = append(candidates,
				candidate{source: "Claude Desktop", path: filepath.Join(appData, "Claude", "claude_desktop_config.json")},
				candidate{source: "VS Code", path: filepath.Join(appData, "Code", "User", "mcp.json")},
				candidate{source: "Trae", path: filepath.Join(appData, "Trae", "User", "mcp.json")},
				candidate{source: "Cline (VS Code)", path: filepath.Join(appData, "Code", "User", "globalStorage", "saoudrizwan.claude-dev", "settings", "cline_mcp_settings.json")},
				candidate{source: "Roo Code (VS Code)", path: filepath.Join(appData, "Code", "User", "globalStorage", "rooveterinaryinc.roo-cline", "settings", "mcp_settings.json")},
				candidate{source: "Zed", path: filepath.Join(appData, "Zed", "settings.json"), kind: "zed"},
			)
		}
	} else if runtime.GOOS == "darwin" {
		appSup := filepath.Join(home, "Library", "Application Support")
		candidates = append(candidates,
			candidate{source: "Claude Desktop", path: filepath.Join(appSup, "Claude", "claude_desktop_config.json")},
			candidate{source: "VS Code", path: filepath.Join(appSup, "Code", "User", "mcp.json")},
			candidate{source: "Trae", path: filepath.Join(appSup, "Trae", "User", "mcp.json")},
			candidate{source: "Cline (VS Code)", path: filepath.Join(appSup, "Code", "User", "globalStorage", "saoudrizwan.claude-dev", "settings", "cline_mcp_settings.json")},
			candidate{source: "Roo Code (VS Code)", path: filepath.Join(appSup, "Code", "User", "globalStorage", "rooveterinaryinc.roo-cline", "settings", "mcp_settings.json")},
			candidate{source: "Zed", path: filepath.Join(home, ".config", "zed", "settings.json"), kind: "zed"},
		)
	} else {
		candidates = append(candidates,
			candidate{source: "Claude Desktop", path: filepath.Join(home, ".config", "Claude", "claude_desktop_config.json")},
			candidate{source: "VS Code", path: filepath.Join(home, ".config", "Code", "User", "mcp.json")},
			candidate{source: "Trae", path: filepath.Join(home, ".config", "Trae", "User", "mcp.json")},
			candidate{source: "Cline (VS Code)", path: filepath.Join(home, ".config", "Code", "User", "globalStorage", "saoudrizwan.claude-dev", "settings", "cline_mcp_settings.json")},
			candidate{source: "Roo Code (VS Code)", path: filepath.Join(home, ".config", "Code", "User", "globalStorage", "rooveterinaryinc.roo-cline", "settings", "mcp_settings.json")},
			candidate{source: "Zed", path: filepath.Join(home, ".config", "zed", "settings.json"), kind: "zed"},
		)
	}

	candidates = append(candidates,
		candidate{source: "CC-Switch", path: filepath.Join(home, ".cc-switch", "cc-switch.db"), kind: "sqlite"},
		candidate{source: "CC-Switch Plus", path: filepath.Join(home, ".cc-switch-plus", "cc-switch-plus.db"), kind: "sqlite"},
		candidate{source: "Magpie", path: filepath.Join(home, ".config", "magpie", "library.json"), kind: "magpie"},
		candidate{source: "OpenCode", path: filepath.Join(home, ".config", "opencode", "opencode.json"), kind: "opencode"},
		candidate{source: "Claude Code", path: filepath.Join(home, ".claude.json"), kind: "claude-user"},
		candidate{source: "Cursor", path: filepath.Join(home, ".cursor", "mcp.json")},
		candidate{source: "Windsurf", path: filepath.Join(home, ".codeium", "windsurf", "mcp_config.json")},
		candidate{source: "Kiro", path: filepath.Join(home, ".kiro", "settings", "mcp.json")},
		candidate{source: "Antigravity", path: filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")},
		candidate{source: "Gemini CLI", path: filepath.Join(home, ".gemini", "settings.json")},
		candidate{source: "Codex", path: filepath.Join(home, ".codex", "config.toml"), kind: "toml"},
	)

	seenPaths := map[string]struct{}{}
	for _, root := range extraRoots {
		r := strings.TrimSpace(root)
		if r == "" {
			continue
		}
		p := filepath.Join(r, ".mcp.json")
		key := strings.ToLower(filepath.Clean(p))
		if _, dup := seenPaths[key]; dup {
			continue
		}
		seenPaths[key] = struct{}{}
		candidates = append(candidates, candidate{
			source: "Project (" + filepath.Base(r) + ")",
			path:   p,
		})
	}
	for _, plug := range core.ScanClaudePlugins(extraRoots) {
		for _, mf := range plug.MCPFiles {
			key := strings.ToLower(filepath.Clean(mf))
			if _, dup := seenPaths[key]; dup {
				continue
			}
			seenPaths[key] = struct{}{}
			candidates = append(candidates, candidate{
				source: "Claude Plugin (" + plug.Name + ")",
				path:   mf,
			})
		}
	}

	var results []DiscoveredSource
	for _, c := range candidates {
		var parsed []ServerConfig
		switch c.kind {
		case "claude-user":
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed = ParseClaudeUserJSON(raw, extraRoots)
		case "sqlite":
			if _, err := os.Stat(c.path); err != nil {
				continue
			}
			parsed = ParseCCSwitchSQLite(c.path)
		case "magpie":
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed = ParseMagpieLibraryJSON(raw)
		case "opencode":
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed = ParseOpenCodeJSON(raw)
		case "zed":
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed = ParseZedSettingsJSON(raw)
		case "toml":
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed = parseCodexTOMLMCP(string(raw))
		default:
			raw, err := os.ReadFile(c.path)
			if err != nil || len(raw) == 0 {
				continue
			}
			parsed, _ = ParseImportJSON(raw)
		}
		filtered := make([]DiscoveredServer, 0, len(parsed))
		for _, sc := range parsed {
			if isSelfServer(sc, selfPort) || IsPlaceholderMCPServer(sc) {
				continue
			}
			sc, _ = PrepareServerRuntimeConfig(sc, extraRoots, nil)
			filtered = append(filtered, preflightDiscovered(sc))
		}
		if len(filtered) > 0 {
			results = append(results, DiscoveredSource{
				Source:  c.source,
				Path:    c.path,
				Servers: filtered,
			})
		}
	}
	return results
}

// ParseCCSwitchSQLite reads all MCP servers (including currently disabled ones) from a CC-Switch SQLite DB.
func ParseCCSwitchSQLite(dbPath string) []ServerConfig {
	type rawCfg struct {
		Type      string            `json:"type"`
		Transport string            `json:"transport"`
		Command   string            `json:"command"`
		Args      []string          `json:"args"`
		Env       map[string]string `json:"env"`
		Cwd       string            `json:"cwd"`
		URL       string            `json:"url"`
		ServerURL string            `json:"serverUrl"`
		HTTPURL   string            `json:"httpUrl"`
		Headers   map[string]string `json:"headers"`
	}

	var out []ServerConfig
	err := core.QuerySQLiteTable(dbPath, "mcp_servers", []string{"id", "name", "server_config"}, func(vals []string) bool {
		cfgStr := strings.TrimSpace(vals[2])
		if cfgStr == "" {
			return true
		}
		var rc rawCfg
		if json.Unmarshal([]byte(cfgStr), &rc) != nil {
			return true
		}
		serverName := firstNonEmpty(vals[1], vals[0])
		targetURL := firstNonEmpty(rc.URL, rc.ServerURL, rc.HTTPURL)
		if rc.Command == "" && targetURL == "" {
			return true
		}
		sc := ServerConfig{
			Name:      serverName,
			Transport: firstNonEmpty(rc.Transport, rc.Type),
			Command:   rc.Command,
			Args:      rc.Args,
			Env:       rc.Env,
			Cwd:       rc.Cwd,
			URL:       targetURL,
			Headers:   rc.Headers,
			Enabled:   true,
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
		return true
	})
	if err != nil {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// ParseMagpieLibraryJSON reads all MCP servers (including hidden/paused ones) from ~/.config/magpie/library.json.
func ParseMagpieLibraryJSON(raw []byte) []ServerConfig {
	var doc struct {
		MCP []struct {
			Name      string            `json:"name"`
			Transport string            `json:"transport"`
			Type      string            `json:"type"`
			Command   string            `json:"command"`
			Args      []string          `json:"args"`
			Env       map[string]string `json:"env"`
			Cwd       string            `json:"cwd"`
			URL       string            `json:"url"`
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	var out []ServerConfig
	for _, item := range doc.MCP {
		targetURL := firstNonEmpty(item.URL, item.ServerURL)
		if item.Command == "" && targetURL == "" {
			continue
		}
		sc := ServerConfig{
			Name:      item.Name,
			Transport: firstNonEmpty(item.Transport, item.Type),
			Command:   item.Command,
			Args:      item.Args,
			Env:       item.Env,
			Cwd:       item.Cwd,
			URL:       targetURL,
			Headers:   item.Headers,
			Enabled:   true,
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
	}
	return out
}

// ParseOpenCodeJSON reads MCP servers from ~/.config/opencode/opencode.json ("mcp": {...}).
func ParseOpenCodeJSON(raw []byte) []ServerConfig {
	var doc struct {
		MCP map[string]struct {
			Type        string            `json:"type"` // "local" | "remote"
			Command     []string          `json:"command"`
			Environment map[string]string `json:"environment"`
			URL         string            `json:"url"`
			Headers     map[string]string `json:"headers"`
			Enabled     *bool             `json:"enabled"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.MCP) == 0 {
		return nil
	}
	names := make([]string, 0, len(doc.MCP))
	for k := range doc.MCP {
		names = append(names, k)
	}
	sort.Strings(names)

	var out []ServerConfig
	for _, name := range names {
		item := doc.MCP[name]
		sc := ServerConfig{
			Name:    name,
			Env:     item.Environment,
			Headers: item.Headers,
			Enabled: item.Enabled == nil || *item.Enabled,
		}
		if strings.EqualFold(item.Type, "remote") || item.URL != "" {
			sc.Transport = "http"
			sc.URL = item.URL
		} else if len(item.Command) > 0 {
			sc.Transport = "stdio"
			sc.Command = item.Command[0]
			if len(item.Command) > 1 {
				sc.Args = item.Command[1:]
			}
		} else {
			continue
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
	}
	return out
}

// ParseZedSettingsJSON reads MCP servers from Zed settings.json ("context_servers": {...}).
func ParseZedSettingsJSON(raw []byte) []ServerConfig {
	var doc struct {
		ContextServers map[string]struct {
			Command struct {
				Path string            `json:"path"`
				Args []string          `json:"args"`
				Env  map[string]string `json:"env"`
			} `json:"command"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Enabled *bool             `json:"enabled"`
		} `json:"context_servers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.ContextServers) == 0 {
		return nil
	}
	names := make([]string, 0, len(doc.ContextServers))
	for k := range doc.ContextServers {
		names = append(names, k)
	}
	sort.Strings(names)

	var out []ServerConfig
	for _, name := range names {
		item := doc.ContextServers[name]
		sc := ServerConfig{
			Name:    name,
			Command: item.Command.Path,
			Args:    item.Command.Args,
			Env:     item.Command.Env,
			URL:     item.URL,
			Headers: item.Headers,
			Enabled: item.Enabled == nil || *item.Enabled,
		}
		if sc.Command == "" && sc.URL == "" {
			continue
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
	}
	return out
}

// parseCodexTOMLMCP extracts [mcp_servers.<name>] blocks from ~/.codex/config.toml.
func parseCodexTOMLMCP(content string) []ServerConfig {
	byName := map[string]*ServerConfig{}
	var curName string
	var curIsEnv bool

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			curName = ""
			curIsEnv = false
			if strings.HasPrefix(sec, "mcp_servers.") {
				rest := strings.TrimPrefix(sec, "mcp_servers.")
				if strings.HasSuffix(rest, ".env") {
					curName = strings.Trim(strings.TrimSuffix(rest, ".env"), `"'`)
					curIsEnv = true
				} else if !strings.Contains(rest, ".") {
					curName = strings.Trim(rest, `"'`)
				}
				if curName != "" && byName[curName] == nil {
					byName[curName] = &ServerConfig{Name: curName, Enabled: true, Env: map[string]string{}}
				}
			}
			continue
		}
		if curName == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.Trim(strings.TrimSpace(line[:eq]), `"'`)
		v := strings.TrimSpace(line[eq+1:])
		sc := byName[curName]
		if curIsEnv {
			sc.Env[k] = unquoteTOMLString(v)
			continue
		}
		switch k {
		case "command":
			sc.Command = unquoteTOMLString(v)
		case "url":
			sc.URL = unquoteTOMLString(v)
		case "cwd":
			sc.Cwd = unquoteTOMLString(v)
		case "enabled":
			sc.Enabled = (v != "false")
		case "args":
			var arr []string
			if json.Unmarshal([]byte(v), &arr) == nil {
				sc.Args = arr
			}
		}
	}

	keys := make([]string, 0, len(byName))
	for k := range byName {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var out []ServerConfig
	for _, k := range keys {
		sc := *byName[k]
		if len(sc.Env) == 0 {
			sc.Env = nil
		}
		if err := sc.Normalize(); err == nil {
			out = append(out, sc)
		}
	}
	return out
}

func unquoteTOMLString(v string) string {
	v = strings.TrimSpace(v)
	if idx := strings.Index(v, " #"); idx > 0 && !strings.HasPrefix(v, `"`) && !strings.HasPrefix(v, `'`) {
		v = strings.TrimSpace(v[:idx])
	}
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		var s string
		if json.Unmarshal([]byte(v), &s) == nil {
			return s
		}
		return v[1 : len(v)-1]
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}
