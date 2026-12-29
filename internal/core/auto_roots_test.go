package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func setIsolatedHomeEnv(t *testing.T, fakeHome string) string {
	t.Helper()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	claudeHome := filepath.Join(fakeHome, ".claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
	return claudeHome
}

func TestAppendAutoAllowedRoots_AppendDedupeParentAndOrder(t *testing.T) {
	fakeHome := t.TempDir()
	setIsolatedHomeEnv(t, fakeHome)

	primaryWS := filepath.Join(t.TempDir(), "primary-ws")
	secondaryWS := filepath.Join(t.TempDir(), "secondary-ws")
	wsSubSkills := filepath.Join(primaryWS, ".claude", "skills")
	globalSkills := filepath.Join(fakeHome, ".claude", "skills")
	globalMCP := filepath.Join(fakeHome, ".claude", "mcp")
	missingDir := filepath.Join(fakeHome, ".codex", "skills")

	for _, d := range []string{primaryWS, secondaryWS, wsSubSkills, globalSkills, globalMCP} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	dupCaseGlobalSkills := globalSkills
	if runtime.GOOS == "windows" {
		dupCaseGlobalSkills = strings.ToUpper(globalSkills)
	}

	base := []string{primaryWS, secondaryWS}
	candidates := []string{
		globalSkills,
		globalSkills + string(filepath.Separator), // exact duplicate with trailing sep
		dupCaseGlobalSkills,                       // Windows case-insensitive duplicate
		wsSubSkills,                               // covered by parent primaryWS -> must skip
		filepath.Join(globalSkills, "sub-skill"),  // covered by just-added globalSkills -> must skip
		globalMCP,
		missingDir, // does not exist on disk -> must skip
	}
	if err := os.MkdirAll(filepath.Join(globalSkills, "sub-skill"), 0o755); err != nil {
		t.Fatalf("mkdir sub-skill: %v", err)
	}

	got := AppendAutoAllowedRoots(base, candidates)

	// Strictly preserve Primary Workspace Root at index 0 and existing order
	if len(got) != 4 {
		t.Fatalf("expected 4 roots (2 base + globalSkills + globalMCP), got %d: %v", len(got), got)
	}
	if got[0] != primaryWS {
		t.Fatalf("expected AllowedRoots[0] to stay %q, got %q", primaryWS, got[0])
	}
	if got[1] != secondaryWS {
		t.Fatalf("expected AllowedRoots[1] to stay %q, got %q", secondaryWS, got[1])
	}
	if !isSameCanonicalPath(got[2], globalSkills) {
		t.Fatalf("expected got[2] == %q, got %q", globalSkills, got[2])
	}
	if !isSameCanonicalPath(got[3], globalMCP) {
		t.Fatalf("expected got[3] == %q, got %q", globalMCP, got[3])
	}

	// Empty baseRoots (explicit lockdown) must remain empty
	if empty := AppendAutoAllowedRoots([]string{}, candidates); len(empty) != 0 {
		t.Fatalf("expected empty baseRoots to remain empty, got %v", empty)
	}
}

func TestAppendAutoAllowedRoots_SymlinkDeduplication(t *testing.T) {
	fakeHome := t.TempDir()
	setIsolatedHomeEnv(t, fakeHome)

	primaryWS := filepath.Join(t.TempDir(), "ws")
	realSkills := filepath.Join(fakeHome, ".claude", "skills")
	linkSkills := filepath.Join(fakeHome, ".agents", "skills")

	for _, d := range []string{primaryWS, realSkills, filepath.Dir(linkSkills)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.Symlink(realSkills, linkSkills); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		// 普通 Windows 用户未必有创建符号链接的权限，目录联接同样需要解析真实路径。
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", `.agents\skills`, `.claude\skills`)
		cmd.Dir = fakeHome
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v (%s)", err, out)
		}
	}
	got := AppendAutoAllowedRoots([]string{primaryWS}, []string{linkSkills, realSkills})
	if len(got) != 2 || !isSameCanonicalPath(got[1], realSkills) {
		t.Fatalf("expected symlink pointing to same real skills dir to be deduplicated, got %d: %v", len(got), got)
	}
	if !IsInsideAnyRoot([]string{realSkills}, filepath.Join(linkSkills, "nested")) || !IsInsideAnyRoot([]string{linkSkills}, filepath.Join(realSkills, "nested")) {
		t.Fatalf("expected IsInsideAnyRoot to match symlink/junction alias bidirectionally: real=%q link=%q", realSkills, linkSkills)
	}
	// 仅授权链接的父目录时，链接外的实际目标不在授权范围内。
	cfg := &RuntimeConfig{state: ConfigState{AllowedRoots: []string{filepath.Dir(linkSkills)}}}
	if err := os.WriteFile(filepath.Join(realSkills, "existing.txt"), []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	for file, exists := range map[string]bool{"existing.txt": true, "new.txt": false} {
		if _, err := cfg.ResolveAllowedPath(filepath.Join(linkSkills, file), exists, "write"); err == nil {
			t.Fatalf("write via out-of-scope link incorrectly authorized: %s", file)
		}
	}
}

func TestIsSafeAutoAllowedDir_ExcludesHomeAndClaudeConfigRoot(t *testing.T) {
	fakeHome := t.TempDir()
	claudeHome := setIsolatedHomeEnv(t, fakeHome)

	skillsDir := filepath.Join(claudeHome, "skills")
	mcpDir := filepath.Join(claudeHome, "mcp")
	sshDir := filepath.Join(fakeHome, ".ssh")
	for _, d := range []string{skillsDir, mcpDir, sshDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if IsSafeAutoAllowedDir(fakeHome) {
		t.Fatalf("expected user home dir %q to be rejected", fakeHome)
	}
	if IsSafeAutoAllowedDir(claudeHome) {
		t.Fatalf("expected top-level ~/.claude dir %q to be rejected", claudeHome)
	}
	if IsSafeAutoAllowedDir(sshDir) {
		t.Fatalf("expected sensitive dir %q to be rejected", sshDir)
	}
	if !IsSafeAutoAllowedDir(skillsDir) {
		t.Fatalf("expected skills subdir %q to be allowed", skillsDir)
	}
	if !IsSafeAutoAllowedDir(mcpDir) {
		t.Fatalf("expected mcp subdir %q to be allowed", mcpDir)
	}
}

func TestRuntimeConfig_StartupAndDynamicSyncAutoAllowedDirs(t *testing.T) {
	fakeHome := t.TempDir()
	claudeHome := setIsolatedHomeEnv(t, fakeHome)

	wsDir := filepath.Join(t.TempDir(), "my-project")
	skillsDir := filepath.Join(claudeHome, "skills")
	mcpDir := filepath.Join(claudeHome, "mcp")
	agentsSkillsDir := filepath.Join(fakeHome, ".agents", "skills")
	for _, d := range []string{wsDir, skillsDir, mcpDir, agentsSkillsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// Create top-level credential/config files that MUST remain outside auto-allowed write scope
	claudeJSON := filepath.Join(fakeHome, ".claude.json")
	settingsJSON := filepath.Join(claudeHome, "settings.json")
	_ = os.WriteFile(claudeJSON, []byte(`{}`), 0o600)
	_ = os.WriteFile(settingsJSON, []byte(`{}`), 0o600)

	rc := NewRuntimeConfigWithOverrides(wsDir, map[string]string{
		"LOCAL_CONTROL_ROOTS": wsDir,
		"ALLOW_WRITES":        "1",
	})
	st := rc.State()

	if len(st.AllowedRoots) < 4 {
		t.Fatalf("expected startup AllowedRoots to include wsDir + skills/mcp dirs, got: %v", st.AllowedRoots)
	}
	if !isSameCanonicalPath(st.AllowedRoots[0], wsDir) {
		t.Fatalf("expected AllowedRoots[0] to stay primary workspace %q, got %q", wsDir, st.AllowedRoots[0])
	}

	// Writing inside skillsDir and mcpDir must be allowed without approval
	if _, err := rc.ResolveAllowedPath(filepath.Join(skillsDir, "my-skill", "SKILL.md"), false, "write"); err != nil {
		t.Fatalf("expected write inside skillsDir to succeed, got err: %v", err)
	}
	if _, err := rc.ResolveAllowedPath(filepath.Join(mcpDir, "my-server", "index.js"), false, "write"); err != nil {
		t.Fatalf("expected write inside mcpDir to succeed, got err: %v", err)
	}

	// Top-level ~/.claude.json and ~/.claude/settings.json MUST stay outside AllowedRoots!
	if _, err := rc.ResolveAllowedPath(claudeJSON, false, "write"); err == nil {
		t.Fatalf("expected ~/.claude.json to remain outside AllowedRoots")
	}
	if _, err := rc.ResolveAllowedPath(settingsJSON, false, "write"); err == nil {
		t.Fatalf("expected ~/.claude/settings.json to remain outside AllowedRoots")
	}

	// Dynamic scan: create a new ecosystem skills dir after startup and re-sync
	codexSkills := filepath.Join(fakeHome, ".codex", "skills")
	if err := os.MkdirAll(codexSkills, 0o755); err != nil {
		t.Fatalf("mkdir codexSkills: %v", err)
	}
	added := rc.SyncAutoAllowedDirs()
	if len(added) != 1 || !isSameCanonicalPath(added[0], codexSkills) {
		t.Fatalf("expected dynamic SyncAutoAllowedDirs to add only %q, got %v", codexSkills, added)
	}
	// Repeating sync must be idempotent (0 newly added)
	if addedAgain := rc.SyncAutoAllowedDirs(); len(addedAgain) != 0 {
		t.Fatalf("expected second SyncAutoAllowedDirs to skip duplicates, got %v", addedAgain)
	}
	if !isSameCanonicalPath(rc.State().AllowedRoots[0], wsDir) {
		t.Fatalf("expected AllowedRoots[0] to stay %q after dynamic sync", wsDir)
	}
	if err := rc.PersistToEnv(); err != nil {
		t.Fatal(err)
	}
	values, err := ParseDotEnv(rc.State().EnvFilePath)
	if err != nil || values["LOCAL_CONTROL_ROOTS"] != wsDir {
		t.Fatalf("automatic roots leaked into manual configuration: %v (%v)", values["LOCAL_CONTROL_ROOTS"], err)
	}
	if err := os.Remove(codexSkills); err != nil {
		t.Fatal(err)
	}
	rc.Reload(true)
	if IsInsideAnyRoot(rc.State().AllowedRoots, codexSkills) || !IsInsideAnyRoot(rc.State().AllowedRoots, skillsDir) {
		t.Fatal("reload must drop vanished directories and keep existing ones")
	}
	if err := rc.UpdateStateAndPersistToEnv(func(s *ConfigState) { s.AllowedRoots = nil }); err != nil {
		t.Fatal(err)
	}
	rc.Reload(true)
	rc.SyncStdioRoots([]string{mcpDir})
	if len(rc.State().AllowedRoots) != 0 {
		t.Fatal("automatic discovery reopened an explicitly locked workspace")
	}
}

func TestAutoRootsRejectUnrelatedArguments(t *testing.T) {
	home := filepath.Join(t.TempDir(), "users", "demo")
	setIsolatedHomeEnv(t, home)
	server := filepath.Join(home, "my-service")
	data := filepath.Join(home, "documents")
	bin := filepath.Join(home, "runtime")
	for _, dir := range []string{server, data, bin, filepath.Join(home, "AppData")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	entry, input, runtimePath := filepath.Join(server, "index.js"), filepath.Join(data, "input.json"), filepath.Join(bin, "node.exe")
	for _, file := range []string{entry, input, runtimePath} {
		if err := os.WriteFile(file, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dirs := ExtractLocalMCPServerDirs(nil, []string{runtimePath, "python", "npx", "node"}, [][]string{{entry, "--data", input, data}, {"-c", input}, {"some-package", data}, {"--data", input}})
	if !slices.Equal(dirs, []string{canonicalPathOrClean(server)}) {
		t.Fatalf("unexpected automatic directories: %v", dirs)
	}
	if IsSafeAutoAllowedDir(filepath.Dir(home)) || IsSafeAutoAllowedDir(filepath.Join(home, "AppData")) {
		t.Fatal("parent of a protected directory was allowed")
	}
}

func TestExtractLocalMCPServerDirs(t *testing.T) {
	fakeHome := t.TempDir()
	claudeHome := setIsolatedHomeEnv(t, fakeHome)

	srvDirA := filepath.Join(t.TempDir(), "custom-mcp-a")
	srvDirB := filepath.Join(t.TempDir(), "custom-mcp-b")
	srvScriptB := filepath.Join(srvDirB, "server.py")
	for _, d := range []string{srvDirA, srvDirB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(srvScriptB, []byte("# mcp"), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}

	dirs := ExtractLocalMCPServerDirs(
		[]string{srvDirA, fakeHome, claudeHome},
		[]string{"python"},
		[][]string{{"--directory", srvDirB, srvScriptB}},
	)
	got := AppendAutoAllowedRoots([]string{filepath.Join(t.TempDir(), "ws")}, dirs)
	// Expected: ws + srvDirA + srvDirB (fakeHome and claudeHome rejected; srvDirB deduped)
	if len(got) != 3 {
		t.Fatalf("expected 3 roots (ws + srvDirA + srvDirB), got %d: %v", len(got), got)
	}
}
