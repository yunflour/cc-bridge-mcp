package core

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// CanonicalizeDirPath resolves raw to a cleaned absolute directory path and its symlink-resolved real path.
// It returns ok=false when the path is empty, does not exist on disk, or is not a directory.
func CanonicalizeDirPath(raw string) (display string, realPath string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}
	expanded := ExpandHome(trimmed)
	if expanded == "" || strings.HasPrefix(filepath.ToSlash(expanded), "//") {
		return "", "", false
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", "", false
	}
	display = filepath.Clean(StripWindowsVerbatimPrefix(abs))
	st, err := os.Stat(display)
	if err != nil || !st.IsDir() {
		return "", "", false
	}
	resolved, err := ResolveExistingPath(display)
	if err != nil || strings.TrimSpace(resolved) == "" {
		return "", "", false
	}
	realPath = filepath.Clean(StripWindowsVerbatimPrefix(resolved))
	return display, realPath, !strings.HasPrefix(filepath.ToSlash(realPath), "//")
}

func isSameCanonicalPath(a, b string) bool {
	ca := canonicalPathOrClean(a)
	cb := canonicalPathOrClean(b)
	if ca == "" || cb == "" {
		return false
	}
	return IsPathInside(ca, cb) && IsPathInside(cb, ca)
}

func canonicalPathOrClean(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	expanded := ExpandHome(trimmed)
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return filepath.Clean(StripWindowsVerbatimPrefix(expanded))
	}
	clean := filepath.Clean(StripWindowsVerbatimPrefix(abs))
	if resolved, err := ResolveRealPathAny(clean); err == nil && strings.TrimSpace(resolved) != "" {
		return filepath.Clean(StripWindowsVerbatimPrefix(resolved))
	}
	return clean
}

// ConfiguredRoots 只返回显式工作区；技能和 MCP 目录不是额外的项目配置来源。
func (s ConfigState) ConfiguredRoots() []string {
	n := len(s.AllowedRoots) - s.autoRootCount
	if n < 0 {
		return nil
	}
	return s.AllowedRoots[:n:n]
}

type autoRootPolicy struct{ parents, system []string }

// 每轮扫描只解析一次保护目录，避免逐候选重复访问磁盘。
func newAutoRootPolicy() autoRootPolicy {
	var policy autoRootPolicy
	add := func(list *[]string, raw string) {
		if raw != "" {
			*list = append(*list, canonicalPathOrClean(raw))
		}
	}
	add(&policy.parents, os.TempDir())
	add(&policy.parents, ResolveClaudeHome())
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(&policy.parents, home)
		for _, sub := range []string{".config", ".local", ".local/share", ".claude", "AppData"} {
			add(&policy.parents, filepath.Join(home, sub))
		}
	}
	if runtime.GOOS == "windows" {
		for _, k := range []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA"} {
			add(&policy.parents, os.Getenv(k))
		}
		for _, k := range []string{"WINDIR", "SYSTEMROOT", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
			add(&policy.system, os.Getenv(k))
		}
	} else {
		for _, root := range []string{"/etc", "/usr", "/bin", "/sbin", "/var", "/System", "/Library"} {
			add(&policy.system, root)
		}
	}
	return policy
}

// IsSafeAutoAllowedDir validates that dir is an existing local directory safe to auto-append
// to AllowedRoots without exposing home directories, top-level ~/.claude credential/config roots,
// filesystem roots, OS system directories, or sensitive credential paths.
func IsSafeAutoAllowedDir(dir string) bool {
	display, realPath, ok := CanonicalizeDirPath(dir)
	return ok && newAutoRootPolicy().allows(display, realPath)
}

func (policy autoRootPolicy) allows(display, realPath string) bool {
	// Reject drive/filesystem roots (e.g., C:\ or /)
	if filepath.Dir(display) == display || filepath.Dir(realPath) == realPath {
		return false
	}
	// Reject sensitive credential/browser paths
	if IsSensitivePath(display) || IsSensitivePath(realPath) {
		return false
	}
	// Reject private LocalMCP runtime path segments
	for _, cand := range []string{display, realPath} {
		vol := filepath.VolumeName(cand)
		rest := strings.TrimPrefix(cand, vol)
		for _, seg := range strings.Split(rest, string(filepath.Separator)) {
			if seg != "" && IsPrivateRuntimeSegment(seg) {
				return false
			}
		}
	}

	// 自动授权不得覆盖配置根、主目录或它们的父级。只允许专用子目录。
	for _, root := range policy.parents {
		if IsPathInside(display, root) || IsPathInside(realPath, root) {
			return false
		}
	}
	for _, root := range policy.system {
		if IsPathInside(root, realPath) || IsPathInside(root, display) || IsPathInside(realPath, root) {
			return false
		}
	}
	return true
}

// isRuntimeToolchainDir reports whether dir points into a common language runtime / package manager
// bin directory (e.g. nodejs, Python, npm global bin, uv, cargo/bin) that should not be auto-authorized
// when inspecting stdio MCP server commands/args.
func isRuntimeToolchainDir(dir string) bool {
	norm := strings.ToLower(strings.ReplaceAll(filepath.Clean(StripWindowsVerbatimPrefix(dir)), `\`, "/"))
	toolchainMarkers := []string{
		"/nodejs",
		"/appdata/roaming/npm",
		"/appdata/local/programs/python",
		"/appdata/local/programs/nodejs",
		"/appdata/local/microsoft/windowsapps",
		"/.cargo/bin",
		"/go/bin",
		"/.nvm/",
		"/.pyenv/",
		"/miniconda",
		"/anaconda",
		"/scoop/shims",
		"/chocolatey/bin",
	}
	for _, m := range toolchainMarkers {
		if strings.Contains(norm, m) {
			return true
		}
	}
	return false
}

// AppendAutoAllowedRoots appends existing, safe candidate directories to the end of baseRoots,
// strictly preserving baseRoots[0] (Primary Workspace Root) and existing order.
// Candidates that already exist in the list (after symlink + case-insensitive normalization)
// or are already covered by an ancestor directory in the list are skipped.
// When baseRoots is empty (explicit lockdown), it returns an empty slice without adding candidates.
func AppendAutoAllowedRoots(baseRoots []string, candidates []string) []string {
	if len(baseRoots) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(baseRoots)+len(candidates))
	existingDisplays := make([]string, 0, len(baseRoots)+len(candidates))
	existingReals := make([]string, 0, len(baseRoots)+len(candidates))

	for _, r := range baseRoots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		out = append(out, trimmed)
		disp := filepath.Clean(StripWindowsVerbatimPrefix(ExpandHome(trimmed)))
		realR := canonicalPathOrClean(trimmed)
		existingDisplays = append(existingDisplays, disp)
		existingReals = append(existingReals, realR)
	}
	if len(out) == 0 {
		return []string{}
	}
	baseCount := len(out)

	isCovered := func(display, realCand string) bool {
		for i := range existingReals {
			if IsPathInside(existingReals[i], realCand) || IsPathInside(existingDisplays[i], display) {
				return true
			}
		}
		return false
	}

	policy := newAutoRootPolicy()
	for _, cand := range candidates {
		display, realCand, ok := CanonicalizeDirPath(cand)
		if !ok || !policy.allows(display, realCand) {
			continue
		}
		if isCovered(display, realCand) {
			continue
		}
		// 若新候选父目录覆盖了此前已加入的自动子目录（绝不修改 baseRoots），原位收敛为父目录并移除其余被覆盖子目录。
		replaced := false
		writeIdx := baseCount
		for i := baseCount; i < len(out); i++ {
			if IsPathInside(realCand, existingReals[i]) || IsPathInside(display, existingDisplays[i]) {
				if !replaced {
					out[writeIdx] = realCand
					existingDisplays[writeIdx] = display
					existingReals[writeIdx] = realCand
					writeIdx++
					replaced = true
				}
				continue
			}
			out[writeIdx] = out[i]
			existingDisplays[writeIdx] = existingDisplays[i]
			existingReals[writeIdx] = existingReals[i]
			writeIdx++
		}
		out = out[:writeIdx]
		existingDisplays = existingDisplays[:writeIdx]
		existingReals = existingReals[:writeIdx]
		if !replaced {
			out = append(out, realCand)
			existingDisplays = append(existingDisplays, display)
			existingReals = append(existingReals, realCand)
		}
	}
	return out
}

// DiscoverAutoAllowedSkillDirs returns all existing-on-disk local skills storage subdirectories
// across Claude Code, active plugins, PrimarySkillDir, and supported agent ecosystems.
// It strictly returns skills subdirectories (never ~ or ~/.claude itself).
func DiscoverAutoAllowedSkillDirs(s ConfigState) []string {
	return safeAutoDirs(skillDirCandidates(s, ScanClaudePlugins(s.ConfiguredRoots())))
}

func skillDirCandidates(s ConfigState, plugins []ClaudePluginSummary) []string {
	home, _ := os.UserHomeDir()
	var candidates []string

	if strings.TrimSpace(s.PrimarySkillDir) != "" {
		candidates = append(candidates, s.PrimarySkillDir)
	}
	if cHome := ResolveClaudeHome(); cHome != "" {
		candidates = append(candidates,
			filepath.Join(cHome, "skills"),
			filepath.Join(cHome, "commands"),
			filepath.Join(cHome, "agents"),
		)
	}
	if home != "" {
		for _, entry := range ToolCatalog {
			if dir := ResolveCatalogSkillDir(entry, home); dir != "" {
				candidates = append(candidates, dir)
			}
		}
		candidates = append(candidates,
			filepath.Join(home, ".cc-switch", "skills"),
			filepath.Join(home, ".cc-switch-plus", "skills"),
			filepath.Join(home, ".config", "magpie", "skills"),
			filepath.Join(home, ".magpie", "skills"),
			filepath.Join(home, ".gemini", "skills"),
		)
	}
	for _, p := range plugins {
		if p.Dir == "" {
			continue
		}
		// 共享 marketplace 不能把未声明的兄弟技能一起放行。
		skills := filepath.Join(p.Dir, "skills")
		if !p.SharedMktRoot {
			for _, dir := range []string{
				skills,
				filepath.Join(p.Dir, "commands"),
				filepath.Join(p.Dir, "agents"),
				p.CommandsRoot,
				p.AgentsRoot,
			} {
				if dir != "" && normComparePath(dir) != normComparePath(p.Dir) && isRealPathInside(p.Dir, dir) {
					candidates = append(candidates, dir)
				}
			}
			continue
		}
		for _, file := range p.SkillFiles {
			if isRealPathInside(skills, file) && isRealPathInside(p.Dir, file) {
				candidates = append(candidates, filepath.Dir(file))
			}
		}
	}
	return candidates
}

// DiscoverAutoAllowedMCPDirs returns all existing-on-disk dedicated local MCP storage subdirectories
// and active MCP-providing plugin directories (strictly excluding ~ and ~/.claude top-level config dir).
func DiscoverAutoAllowedMCPDirs(s ConfigState) []string {
	return safeAutoDirs(mcpDirCandidates(ScanClaudePlugins(s.ConfiguredRoots())))
}

func mcpDirCandidates(plugins []ClaudePluginSummary) []string {
	home, _ := os.UserHomeDir()
	var candidates []string

	if cHome := ResolveClaudeHome(); cHome != "" {
		candidates = append(candidates,
			filepath.Join(cHome, "mcp"),
			filepath.Join(cHome, "mcps"),
			filepath.Join(cHome, "mcp-servers"),
		)
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".mcp"),
			filepath.Join(home, ".mcps"),
			filepath.Join(home, ".config", "mcp"),
			filepath.Join(home, ".cc-switch", "mcp"),
		)
	}
	for _, p := range plugins {
		if p.Dir != "" && (p.HasMCP || len(p.MCPFiles) > 0) {
			candidates = append(candidates, p.Dir)
		}
	}

	return candidates
}

func safeAutoDirs(candidates []string) []string {
	policy := newAutoRootPolicy()
	var dirs []string
	for _, raw := range candidates {
		if display, real, ok := CanonicalizeDirPath(raw); ok && policy.allows(display, real) {
			dirs = append(dirs, real)
		}
	}
	return dirs
}

// 只识别本地 stdio 服务自身的入口和工作目录，绝不根据数据文件、挂载路径、
// 解释器 -c 代码或任意位置参数授权其父目录。
func ExtractLocalMCPServerDirs(cwds, commands []string, argLists [][]string) []string {
	var dirs []string
	local := func(raw string) string {
		p := ExpandHome(strings.TrimSpace(raw))
		if !filepath.IsAbs(p) || strings.HasPrefix(filepath.ToSlash(p), "//") || strings.Contains(p, "://") || IsSensitivePath(p) {
			return ""
		}
		return filepath.Clean(p)
	}
	addDir := func(raw string) {
		if p := local(raw); p != "" && !isRuntimeToolchainDir(p) {
			dirs = append(dirs, p)
		}
	}
	addFile := func(raw string, command bool) {
		p := local(raw)
		if p == "" || isRuntimeToolchainDir(p) {
			return
		}
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			return
		}
		if command {
			if runtime.GOOS == "windows" {
				switch strings.ToLower(filepath.Ext(p)) {
				case ".exe", ".com", ".bat", ".cmd":
				default:
					return
				}
			} else if st.Mode().Perm()&0o111 == 0 {
				return
			}
		}
		addDir(filepath.Dir(p))
	}
	for _, cwd := range cwds {
		addDir(cwd)
	}
	for i, command := range commands {
		exe := strings.ToLower(filepath.Base(command))
		exe = strings.TrimSuffix(strings.TrimSuffix(exe, ".exe"), ".cmd")
		switch exe {
		case "node", "nodejs", "python", "pythonw", "py", "deno", "bun", "ruby", "php", "java", "pwsh", "powershell", "sh", "bash", "uv", "uvx":
		case "npm", "npx", "pnpm", "yarn", "pip", "pipx", "cmd", "env", "go", "cargo", "dotnet":
			continue
		default:
			if !strings.HasPrefix(exe, "python3") {
				addFile(command, true)
				continue
			}
		}
		if i >= len(argLists) {
			continue
		}
		args := argLists[i]
		for j := 0; j < len(args); j++ {
			arg := strings.TrimSpace(args[j])
			flag, value, inline := strings.Cut(arg, "=")
			switch strings.ToLower(flag) {
			case "--directory", "--project", "--cwd":
				if !inline {
					j++
					if j >= len(args) {
						break
					}
					value = args[j]
				}
				addDir(value)
				continue
			case "-u", "-b", "-i", "-s", "-noprofile", "-noninteractive", "-file", "-jar", "--":
				continue
			case "run":
				if exe == "uv" || exe == "deno" || exe == "bun" {
					continue
				}
			}
			if !strings.HasPrefix(arg, "-") {
				switch strings.ToLower(filepath.Ext(arg)) {
				case ".js", ".mjs", ".cjs", ".ts", ".py", ".pyw", ".ps1", ".sh", ".rb", ".php", ".jar":
					addFile(arg, false)
				}
			}
			break
		}
	}
	safe := safeAutoDirs(dirs)
	return slices.DeleteFunc(safe, isRuntimeToolchainDir)
}

// 发现结果仅保存在运行时；持久化配置与授权目录编辑器始终使用手动设置的根。
func (rc *RuntimeConfig) SyncAutoAllowedDirs() []string {
	return rc.refreshAutoRoots(nil, false)
}

// SyncStdioRoots 接收当前已启用服务的完整列表，停用、移除或更换服务会撤回旧目录。
func (rc *RuntimeConfig) SyncStdioRoots(dirs []string) {
	rc.refreshAutoRoots(dirs, true)
}

func (rc *RuntimeConfig) refreshAutoRoots(stdio []string, replace bool) []string {
	rc.autoMu.Lock()
	defer rc.autoMu.Unlock()
	rc.mu.RLock()
	s := rc.snapshotLocked()
	if !replace {
		stdio = rc.stdioRoots
	}
	rc.mu.RUnlock()
	if len(s.AllowedRoots) == 0 {
		return nil
	}
	plugins := ScanClaudePlugins(s.AllowedRoots)
	candidates := append(skillDirCandidates(s, plugins), mcpDirCandidates(plugins)...)
	candidates = append(candidates, stdio...)
	roots := AppendAutoAllowedRoots(s.AllowedRoots, candidates)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if !slices.Equal(s.AllowedRoots, rc.state.AllowedRoots) || s.PrimarySkillDir != rc.state.PrimarySkillDir || len(roots) < len(s.AllowedRoots) {
		return nil
	}
	if replace {
		rc.stdioRoots = slices.Clone(stdio)
	}
	next := roots[len(s.AllowedRoots):]
	if slices.Equal(next, rc.autoRoots) {
		return nil
	}
	var added []string
	for _, p := range next {
		if !slices.Contains(rc.autoRoots, p) {
			added = append(added, p)
		}
	}
	rc.autoRoots = next
	rc.state.ConfigGeneration++
	return added
}
