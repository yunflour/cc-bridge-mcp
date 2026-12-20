package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillIndexEntry represents lightweight metadata ("index card") so full private SKILL.md bodies
// are never uploaded unless explicitly loaded on demand.
type SkillIndexEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scope       string   `json:"scope"`  // "workspace", "plugin", "global"
	Source      string   `json:"source"` // relative or friendly origin label
	HasScripts  bool     `json:"has_scripts"`
	Scripts     []string `json:"scripts,omitempty"`
	skillFile   string
	skillDir    string
}

type PluginSummary struct {
	Name        string   `json:"name"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Scope       string   `json:"scope"`
	SkillsCount int      `json:"skills_count"`
	HasMCP      bool     `json:"has_mcp"`
	MCPFiles    []string `json:"-"`
	Dir         string   `json:"-"`
}

type ClaudeHub struct {
	paths  *AppPaths
	cfgMgr *ConfigManager
	guard  *WorkspaceGuard
	logger *Logger
}

func NewClaudeHub(paths *AppPaths, cfgMgr *ConfigManager, guard *WorkspaceGuard, logger *Logger) *ClaudeHub {
	return &ClaudeHub{
		paths:  paths,
		cfgMgr: cfgMgr,
		guard:  guard,
		logger: logger,
	}
}

// ResolveClaudeHome returns the read-only global Claude Code config directory (if present),
// never creating or writing anything on C:\.
func (h *ClaudeHub) ResolveClaudeHome() string {
	cfg := h.cfgMgr.Get()
	if strings.TrimSpace(cfg.ClaudeConfigDir) != "" {
		return filepath.Clean(cfg.ClaudeConfigDir)
	}
	if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" {
		return filepath.Clean(envDir)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// ResolveClaudeUserJSON locates ~/.claude.json (read-only) where Claude Code stores user & per-project MCP servers.
func (h *ClaudeHub) ResolveClaudeUserJSON() string {
	cHome := h.ResolveClaudeHome()
	if cHome == "" {
		return ""
	}
	// Standard Claude Code stores ~/.claude.json right next to ~/.claude/
	candidate := filepath.Join(filepath.Dir(cHome), ".claude.json")
	if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
		return candidate
	}
	inside := filepath.Join(cHome, ".claude.json")
	if st, err := os.Stat(inside); err == nil && !st.IsDir() {
		return inside
	}
	return ""
}

// LoadEnvironmentPrompts dynamically merges CLAUDE.md, rules, and memory files without modifying them.
func (h *ClaudeHub) LoadEnvironmentPrompts() (map[string]any, error) {
	cfg := h.cfgMgr.Get()
	wsReal, err := h.guard.WorkspaceRootReal()
	if err != nil {
		return nil, err
	}

	type docSection struct {
		Label   string `json:"label"`
		Scope   string `json:"scope"`
		Content string `json:"content"`
	}
	var sections []docSection

	readIfExists := func(label, scope, fullPath string) {
		st, err := os.Stat(fullPath)
		if err != nil || st.IsDir() || st.Size() == 0 {
			return
		}
		// Cap single instruction file read to 64 KB
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			return
		}
		if len(raw) > 65536 {
			raw = append(raw[:65536], []byte("\n...(truncated)")...)
		}
		sections = append(sections, docSection{
			Label:   label,
			Scope:   scope,
			Content: strings.TrimSpace(string(raw)),
		})
	}

	// 1. Global Claude Code instructions (only if allow_readonly_claude_home is enabled)
	if cfg.AllowReadonlyClaudeHome {
		if cHome := h.ResolveClaudeHome(); cHome != "" {
			readIfExists("Global ~/.claude/CLAUDE.md", "global", filepath.Join(cHome, "CLAUDE.md"))
			rulesDir := filepath.Join(cHome, "rules")
			if entries, err := os.ReadDir(rulesDir); err == nil {
				for _, e := range entries {
					if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
						readIfExists("Global rule: "+e.Name(), "global", filepath.Join(rulesDir, e.Name()))
					}
				}
			}
		}
	}

	// 2. Project-level Claude Code instructions inside workspace_dir
	readIfExists("Workspace CLAUDE.md", "workspace", filepath.Join(wsReal, "CLAUDE.md"))
	readIfExists("Workspace .claude/CLAUDE.md", "workspace", filepath.Join(wsReal, ".claude", "CLAUDE.md"))
	readIfExists("Workspace CLAUDE.local.md", "workspace", filepath.Join(wsReal, "CLAUDE.local.md"))
	readIfExists("Workspace AGENTS.md", "workspace", filepath.Join(wsReal, "AGENTS.md"))

	wsRulesDir := filepath.Join(wsReal, ".claude", "rules")
	if entries, err := os.ReadDir(wsRulesDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				readIfExists("Workspace rule: "+e.Name(), "workspace", filepath.Join(wsRulesDir, e.Name()))
			}
		}
	}

	wsMemFile := filepath.Join(wsReal, ".claude", "agent-memory", "MEMORY.md")
	readIfExists("Workspace .claude/agent-memory/MEMORY.md", "workspace", wsMemFile)

	skills := h.ScanSkills()
	plugins := h.ScanPlugins()

	return map[string]any{
		"workspace_dir":     wsReal,
		"prompt_documents":  sections,
		"skills_count":      len(skills),
		"skills_index":      skills,
		"plugins_count":     len(plugins),
		"plugins":           plugins,
		"permission_policy": "工作目录内通过 workspace_fs / workspace_shell / skill_hub / sub_mcp / batch_run 免确认自动放行；涉及工作目录外任何路径或切换工作目录必须调用 external_fs / external_shell / external_sub_mcp / workspace_switch，由 Google Gemini 聊天界面直接弹出原生审批框确认。",
	}, nil
}

// ScanPlugins discovers Claude Code plugins in both workspace and ~/.claude/plugins.
func (h *ClaudeHub) ScanPlugins() []PluginSummary {
	cfg := h.cfgMgr.Get()
	wsReal, _ := h.guard.WorkspaceRootReal()

	type rootSpec struct {
		dir   string
		scope string
	}
	var roots []rootSpec
	if wsReal != "" {
		roots = append(roots,
			rootSpec{filepath.Join(wsReal, "plugins"), "workspace"},
			rootSpec{filepath.Join(wsReal, ".claude", "plugins"), "workspace"},
		)
	}
	if cfg.AllowReadonlyClaudeHome {
		if cHome := h.ResolveClaudeHome(); cHome != "" {
			roots = append(roots, rootSpec{filepath.Join(cHome, "plugins"), "global"})
		}
	}

	seen := make(map[string]bool)
	var plugins []PluginSummary

	for _, r := range roots {
		st, err := os.Stat(r.dir)
		if err != nil || !st.IsDir() {
			continue
		}
		_ = filepath.WalkDir(r.dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if d.Name() != "plugin.json" || filepath.Base(filepath.Dir(path)) != ".claude-plugin" {
				return nil
			}
			pluginRoot := filepath.Dir(filepath.Dir(path))
			if seen[pluginRoot] {
				return nil
			}
			seen[pluginRoot] = true

			var manifest struct {
				Name        string `json:"name"`
				Version     string `json:"version"`
				Description string `json:"description"`
			}
			if raw, err := os.ReadFile(path); err == nil {
				_ = json.Unmarshal(raw, &manifest)
			}
			if manifest.Name == "" {
				manifest.Name = filepath.Base(pluginRoot)
			}

			// Count bundled skills
			skillCnt := 0
			if entries, err := os.ReadDir(filepath.Join(pluginRoot, "skills")); err == nil {
				for _, e := range entries {
					if e.IsDir() {
						if _, err := os.Stat(filepath.Join(pluginRoot, "skills", e.Name(), "SKILL.md")); err == nil {
							skillCnt++
						}
					}
				}
			}

			var mcpFiles []string
			mcpCandidate := filepath.Join(pluginRoot, ".mcp.json")
			if st, err := os.Stat(mcpCandidate); err == nil && !st.IsDir() {
				mcpFiles = append(mcpFiles, mcpCandidate)
			}

			plugins = append(plugins, PluginSummary{
				Name:        manifest.Name,
				Version:     manifest.Version,
				Description: manifest.Description,
				Scope:       r.scope,
				SkillsCount: skillCnt,
				HasMCP:      len(mcpFiles) > 0,
				MCPFiles:    mcpFiles,
				Dir:         pluginRoot,
			})
			return nil
		})
	}

	sort.Slice(plugins, func(i, j int) bool {
		return plugins[i].Name < plugins[j].Name
	})
	return plugins
}

// ScanSkills dynamically scans workspace skills, global Claude skills, commands, and plugin-bundled skills.
func (h *ClaudeHub) ScanSkills() []SkillIndexEntry {
	cfg := h.cfgMgr.Get()
	wsReal, _ := h.guard.WorkspaceRootReal()

	type scanTarget struct {
		dir    string
		scope  string
		source string
		isCmd  bool
	}
	var targets []scanTarget

	if wsReal != "" {
		targets = append(targets,
			scanTarget{filepath.Join(wsReal, ".claude", "skills"), "workspace", ".claude/skills", false},
			scanTarget{filepath.Join(wsReal, ".agents", "skills"), "workspace", ".agents/skills", false},
			scanTarget{filepath.Join(wsReal, ".claude", "commands"), "workspace", ".claude/commands", true},
		)
	}

	for _, p := range h.ScanPlugins() {
		targets = append(targets, scanTarget{
			dir:    filepath.Join(p.Dir, "skills"),
			scope:  "plugin:" + p.Scope,
			source: "plugin/" + p.Name,
			isCmd:  false,
		})
	}

	if cfg.AllowReadonlyClaudeHome {
		if cHome := h.ResolveClaudeHome(); cHome != "" {
			targets = append(targets,
				scanTarget{filepath.Join(cHome, "skills"), "global", "~/.claude/skills", false},
				scanTarget{filepath.Join(cHome, "commands"), "global", "~/.claude/commands", true},
			)
		}
	}

	byName := make(map[string]SkillIndexEntry)
	var order []string

	addEntry := func(entry SkillIndexEntry) {
		// Workspace skills win over plugin/global skills of the same name (matches Claude Code precedence)
		if _, exists := byName[entry.Name]; exists {
			return
		}
		byName[entry.Name] = entry
		order = append(order, entry.Name)
	}

	for _, t := range targets {
		entries, err := os.ReadDir(t.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if t.isCmd {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					continue
				}
				mdFile := filepath.Join(t.dir, e.Name())
				baseName := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				fmName, fmDesc := parseSkillFrontmatter(mdFile)
				if fmName == "" {
					fmName = baseName
				}
				if fmDesc == "" {
					fmDesc = "Custom Claude command (" + baseName + ")"
				}
				addEntry(SkillIndexEntry{
					Name:        fmName,
					Description: fmDesc,
					Scope:       t.scope,
					Source:      t.source,
					skillFile:   mdFile,
					skillDir:    t.dir,
				})
				continue
			}

			if !e.IsDir() {
				continue
			}
			sDir := filepath.Join(t.dir, e.Name())
			mdFile := filepath.Join(sDir, "SKILL.md")
			if st, err := os.Stat(mdFile); err != nil || st.IsDir() {
				continue
			}
			fmName, fmDesc := parseSkillFrontmatter(mdFile)
			if fmName == "" {
				fmName = e.Name()
			}
			var scripts []string
			if scEntries, err := os.ReadDir(filepath.Join(sDir, "scripts")); err == nil {
				for _, se := range scEntries {
					if !se.IsDir() {
						scripts = append(scripts, se.Name())
					}
				}
			}
			addEntry(SkillIndexEntry{
				Name:        fmName,
				Description: fmDesc,
				Scope:       t.scope,
				Source:      t.source,
				HasScripts:  len(scripts) > 0,
				Scripts:     scripts,
				skillFile:   mdFile,
				skillDir:    sDir,
			})
		}
	}

	sort.Strings(order)
	out := make([]SkillIndexEntry, 0, len(order))
	for _, k := range order {
		out = append(out, byName[k])
	}
	return out
}

// FindSkill looks up a skill by name from live disk scan.
func (h *ClaudeHub) FindSkill(name string) (*SkillIndexEntry, bool) {
	target := strings.TrimSpace(name)
	for _, s := range h.ScanSkills() {
		if strings.EqualFold(s.Name, target) || strings.EqualFold(filepath.Base(s.skillDir), target) {
			cp := s
			return &cp, true
		}
	}
	return nil, false
}

// parseSkillFrontmatter extracts only YAML frontmatter name & description without exposing body text.
func parseSkillFrontmatter(mdPath string) (name, desc string) {
	f, err := os.Open(mdPath)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	if n == 0 {
		return "", ""
	}
	text := strings.ReplaceAll(string(buf[:n]), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		// Fallback: take first non-heading line as summary
		for _, line := range strings.Split(text, "\n") {
			l := strings.TrimSpace(line)
			if l != "" && !strings.HasPrefix(l, "#") {
				return "", truncateStr(l, 180)
			}
		}
		return "", ""
	}
	endIdx := strings.Index(text[4:], "\n---")
	if endIdx < 0 {
		return "", ""
	}
	fmBlock := text[4 : 4+endIdx]
	lines := strings.Split(fmBlock, "\n")
	var descBuilder []string
	inMultilineDesc := false

	for _, line := range lines {
		if inMultilineDesc {
			if strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t") {
				descBuilder = append(descBuilder, strings.TrimSpace(line))
				continue
			}
			inMultilineDesc = false
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		val = strings.Trim(val, `"'`)
		switch key {
		case "name":
			name = val
		case "description":
			if val == ">" || val == ">-" || val == "|" || val == "|-" || val == "" {
				inMultilineDesc = true
			} else {
				descBuilder = append(descBuilder, val)
			}
		}
	}
	desc = truncateStr(strings.Join(descBuilder, " "), 220)
	return name, desc
}
