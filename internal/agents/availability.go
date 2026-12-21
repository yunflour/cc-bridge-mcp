package agents

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// EngineQuota summarizes observed quota/usage telemetry for an engine.
type EngineQuota struct {
	Status    string         `json:"status"`
	UpdatedAt string         `json:"updatedAt"`
	Tiers     []any          `json:"tiers"`
	Providers []any          `json:"providers"`
	Observed  map[string]any `json:"observed"`
}

// EngineStatus describes availability and capabilities of one AI coding engine.
type EngineStatus struct {
	Engine         string      `json:"engine"`
	Label          string      `json:"label,omitempty"`
	Available      bool        `json:"available"`
	Installed      bool        `json:"installed"`
	CLIInstalled   bool        `json:"cliInstalled"`
	CLIReady       bool        `json:"cliReady"`
	SupportsPush   bool        `json:"supportsPush"`
	ForegroundPush bool        `json:"foregroundPush"`
	QueueSupported bool        `json:"queueSupported"`
	Executable     string      `json:"executable"`
	DataDir        string      `json:"dataDir"`
	Transport      string      `json:"transport"`
	Detail         string      `json:"detail"`
	ACPSupported   bool        `json:"acpSupported"`
	ACPCommand     string      `json:"acpCommand"`
	ACPRegistryID  string      `json:"acpRegistryId,omitempty"`
	ActivationMode string      `json:"activationMode"`
	Quota          EngineQuota `json:"quota"`
}

// ModelInfo describes an available model for an engine.
type ModelInfo struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Tag           string `json:"tag,omitempty"`
	Description   string `json:"description,omitempty"`
	PlaceholderID string `json:"placeholderId,omitempty"`
	Default       bool   `json:"default,omitempty"`
}

func lookBinary(names ...string) string {
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// findWindowsDshBinary locates DeepSeek Harness (dsh) CLI on Windows across
// LOCALAPPDATA, Program Files, and non-default drive roots inferred from PATH.
func findWindowsDshBinary(home string) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	seen := make(map[string]struct{})
	var roots []string
	addRoot := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		k := strings.ToLower(dir)
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		roots = append(roots, dir)
	}
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		addRoot(filepath.Join(localApp, "Programs", "DeepSeek Harness"))
		addRoot(filepath.Join(localApp, "DeepSeek Harness"))
	} else if home != "" {
		addRoot(filepath.Join(home, "AppData", "Local", "Programs", "DeepSeek Harness"))
	}
	for _, pf := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if pf != "" {
			addRoot(filepath.Join(pf, "DeepSeek Harness"))
		}
	}
	// Derive non-default drive roots from PATH plus D:\, E:\, F:\.
	driveSeen := make(map[string]struct{})
	var drives []string
	addDrive := func(d string) {
		d = strings.ToUpper(strings.TrimSpace(d))
		if len(d) < 2 || d[1] != ':' {
			return
		}
		root := d[:2] + `\`
		if _, ok := driveSeen[root]; ok {
			return
		}
		driveSeen[root] = struct{}{}
		drives = append(drives, root)
	}
	for _, seg := range strings.Split(os.Getenv("PATH"), ";") {
		addDrive(seg)
	}
	for _, d := range []string{`D:\`, `E:\`, `F:\`} {
		addDrive(d)
	}
	for _, drv := range drives {
		addRoot(filepath.Join(drv, "Program Files", "DeepSeek Harness"))
		addRoot(filepath.Join(drv, "DeepSeek Harness"))
	}
	relBins := []string{
		filepath.Join("resources", "app.asar.unpacked", "bin", "dsh.cmd"),
		filepath.Join("resources", "bin", "dsh.cmd"),
		filepath.Join("bin", "dsh.cmd"),
		"dsh.cmd",
		"dsh.exe",
	}
	for _, r := range roots {
		if st, err := os.Stat(r); err != nil || !st.IsDir() {
			continue
		}
		for _, rel := range relBins {
			cand := filepath.Join(r, rel)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	return ""
}

var (
	engineProbeMu        sync.RWMutex
	engineProbeCache     []EngineStatus
	engineProbeCachedAt  time.Time
	engineProbeRefreshing bool
)

func probeEnginesFresh() []EngineStatus {
	home, _ := os.UserHomeDir()
	now := time.Now().UTC().Format(time.RFC3339)

	specs := []struct {
		id         string
		label      string
		bins       []string
		acpBins    []string
		acpArgs    string
		acpRegID   string
		dataRel    []string
		transport  string
		fgPush     bool
		queue      bool
	}{
		{"antigravity", "Antigravity", []string{"agy"}, nil, "", "antigravity-acp", []string{".gemini", "antigravity", "daemon"}, "antigravity", false, false},
		{"codex", "Codex", []string{"codex"}, []string{"codex-acp"}, "", "codex-acp", []string{".codex"}, "codex_queue", true, true},
		{"claude", "Claude Code", []string{"claude"}, []string{"claude-agent-acp"}, "", "claude-acp", []string{".claude"}, "claude_cli", false, false},
		{"gemini", "Gemini CLI", []string{"gemini"}, []string{"gemini"}, "acp", "gemini", []string{".gemini"}, "gemini_cli", false, false},
		{"opencode", "OpenCode", []string{"opencode"}, []string{"opencode"}, "acp", "opencode", []string{".local", "share", "opencode"}, "opencode_cli", false, true},
		{"pi", "Pi", []string{"pi"}, []string{"pi-acp"}, "", "pi", []string{".pi"}, "pi_rpc", false, true},
		{"dsh", "DSH", []string{"dsh"}, nil, "", "", []string{".dsh", "sessions"}, "dsh_cli", false, false},
		{"workbuddy", "WorkBuddy", []string{"codebuddy", "workbuddy"}, []string{"codebuddy"}, "--acp", "codebuddy-code", []string{".workbuddy"}, "codebuddy_cli", false, false},
		{"zcode", "ZCode", []string{"zcode"}, nil, "", "", []string{".zcode"}, "zcode_cli", false, false},
		{"cursor", "Cursor", []string{"cursor"}, nil, "", "cursor", []string{".cursor"}, "inbox", false, false},
		{"windsurf", "Windsurf", []string{"windsurf"}, nil, "", "windsurf", []string{".codeium", "windsurf"}, "inbox", false, false},
		{"kimi", "Kimi", []string{"kimi"}, []string{"kimi"}, "acp", "kimi", []string{".kimi-code"}, "acp", false, false},
		{"qwen-code", "Qwen Code", []string{"qwen"}, []string{"qwen"}, "acp", "qwen-code", []string{".qwen"}, "acp", false, false},
		{"doubao", "Doubao CLI", []string{"doubao"}, []string{"doubao"}, "acp serve", "doubao", []string{".doubao"}, "doubao_cli", false, true},
	}

	out := make([]EngineStatus, len(specs))
	var wg sync.WaitGroup
	for i, sp := range specs {
		wg.Add(1)
		go func(idx int, sp struct {
			id         string
			label      string
			bins       []string
			acpBins    []string
			acpArgs    string
			acpRegID   string
			dataRel    []string
			transport  string
			fgPush     bool
			queue      bool
		}) {
			defer wg.Done()
			exe := lookBinary(sp.bins...)
			if exe == "" && sp.id == "dsh" {
				exe = findWindowsDshBinary(home)
			}
			acpExe := ""
			if len(sp.acpBins) > 0 {
				if len(sp.acpBins) == 1 && len(sp.bins) > 0 && sp.acpBins[0] == sp.bins[0] {
					acpExe = exe
				} else {
					acpExe = lookBinary(sp.acpBins...)
				}
				if acpExe != "" && sp.acpArgs != "" {
					acpExe = acpExe + " " + sp.acpArgs
				}
			}
			dataDir := filepath.Join(append([]string{home}, sp.dataRel...)...)
			avail := exe != ""
			transport := sp.transport
			activation := "cli_ready"
			detail := sp.label + " CLI ready (" + filepath.Base(exe) + ")"
			if !avail {
				transport = "none"
				activation = "not_installed"
				detail = sp.label + " not installed"
			}
			out[idx] = EngineStatus{
				Engine:         sp.id,
				Label:          sp.label,
				Available:      avail,
				Installed:      avail,
				CLIInstalled:   avail,
				CLIReady:       avail,
				SupportsPush:   avail && sp.id != "cursor" && sp.id != "windsurf",
				ForegroundPush: avail && sp.fgPush,
				QueueSupported: avail && sp.queue,
				Executable:     exe,
				DataDir:        dataDir,
				Transport:      transport,
				Detail:         detail,
				ACPSupported:   acpExe != "",
				ACPCommand:     acpExe,
				ACPRegistryID:  sp.acpRegID,
				ActivationMode: activation,
				Quota: EngineQuota{
					Status:    "unavailable",
					UpdatedAt: now,
					Tiers:     []any{},
					Providers: []any{},
					Observed:  map[string]any{"sessionCount": 0},
				},
			}
		}(i, sp)
	}
	wg.Wait()
	return out
}

// DetectEngines probes the host for all supported AI coding engines (cached 60s, parallel probe).
func DetectEngines(sessionCounts map[string]int) []EngineStatus {
	engineProbeMu.RLock()
	cached := engineProbeCache
	stale := len(cached) == 0 || time.Since(engineProbeCachedAt) > 60*time.Second
	engineProbeMu.RUnlock()

	if len(cached) == 0 {
		fresh := probeEnginesFresh()
		engineProbeMu.Lock()
		engineProbeCache = fresh
		engineProbeCachedAt = time.Now()
		engineProbeMu.Unlock()
		cached = fresh
	} else if stale {
		engineProbeMu.Lock()
		if !engineProbeRefreshing {
			engineProbeRefreshing = true
			go func() {
				fresh := probeEnginesFresh()
				engineProbeMu.Lock()
				engineProbeCache = fresh
				engineProbeCachedAt = time.Now()
				engineProbeRefreshing = false
				engineProbeMu.Unlock()
			}()
		}
		engineProbeMu.Unlock()
	}

	out := make([]EngineStatus, len(cached))
	for i, item := range cached {
		cp := item
		count := 0
		if sessionCounts != nil {
			count = sessionCounts[cp.Engine]
		}
		cp.Quota.Observed = map[string]any{"sessionCount": count}
		out[i] = cp
	}
	return out
}

// GetModelCatalog returns default model lists per engine, enriched with live
// Antigravity online Hub discovery when available.
func GetModelCatalog() map[string][]ModelInfo {
	cat := map[string][]ModelInfo{
		"claude": {
			{ID: "claude-sonnet-4-5", Label: "Claude Sonnet 4.5", Default: true},
			{ID: "claude-opus-4-1", Label: "Claude Opus 4.1"},
			{ID: "claude-haiku-3-5", Label: "Claude Haiku 3.5"},
		},
		"codex": {
			{ID: "gpt-5.4", Label: "GPT-5.4", Default: true},
			{ID: "o3", Label: "o3"},
			{ID: "codex-mini", Label: "Codex Mini"},
		},
		"gemini": {
			{ID: "gemini-2.5-pro", Label: "Gemini 2.5 Pro", Default: true},
			{ID: "gemini-2.5-flash", Label: "Gemini 2.5 Flash"},
		},
		"opencode": {
			{ID: "default", Label: "OpenCode Default", Default: true},
		},
		"zcode": {
			{ID: "default", Label: "ZCode Default", Default: true},
		},
		"workbuddy": {
			{ID: "default", Label: "CodeBuddy Default", Default: true},
		},
		"kimi": {
			{ID: "kimi-k2", Label: "Kimi K2", Default: true},
		},
		"doubao": {
			{ID: "default", Label: "Doubao Default", Default: true},
		},
	}
	home, _ := os.UserHomeDir()
	if home != "" {
		cat["codex"] = enrichCodexModelsFromCache(home, cat["codex"])
		cat["claude"] = enrichClaudeModelsFromStats(home, cat["claude"])
		cat["gemini"] = enrichGeminiModelsFromCache(home, cat["gemini"])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if agy := DiscoverAntigravityModels(ctx, home, false); len(agy) > 0 {
		cat["antigravity"] = agy
	}
	return cat
}

func appendUniqueModel(list []ModelInfo, m ModelInfo) []ModelInfo {
	id := strings.TrimSpace(m.ID)
	if id == "" {
		return list
	}
	if strings.TrimSpace(m.Label) == "" {
		m.Label = id
	}
	low := strings.ToLower(id)
	for i := range list {
		if strings.ToLower(list[i].ID) == low {
			if list[i].Description == "" && m.Description != "" {
				list[i].Description = m.Description
			}
			if list[i].Tag == "" && m.Tag != "" {
				list[i].Tag = m.Tag
			}
			return list
		}
	}
	return append(list, m)
}

func enrichCodexModelsFromCache(home string, base []ModelInfo) []ModelInfo {
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "models_cache.json"))
	if err != nil {
		return base
	}
	var payload struct {
		Models []struct {
			Slug        string `json:"slug"`
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Name        string `json:"name"`
			Description string `json:"description"`
			IsNew       bool   `json:"is_new"`
			Tag         string `json:"tag"`
		} `json:"models"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Models) == 0 {
		return base
	}
	out := append([]ModelInfo(nil), base...)
	for _, m := range payload.Models {
		id := strings.TrimSpace(m.Slug)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		label := strings.TrimSpace(m.DisplayName)
		if label == "" {
			label = strings.TrimSpace(m.Name)
		}
		tag := strings.TrimSpace(m.Tag)
		if tag == "" && m.IsNew {
			tag = "New"
		}
		out = appendUniqueModel(out, ModelInfo{
			ID:          id,
			Label:       label,
			Tag:         tag,
			Description: strings.TrimSpace(m.Description),
		})
	}
	return out
}

func enrichClaudeModelsFromStats(home string, base []ModelInfo) []ModelInfo {
	raw, err := os.ReadFile(filepath.Join(home, ".claude", "stats-cache.json"))
	if err != nil {
		return base
	}
	var payload struct {
		ModelUsage map[string]any `json:"modelUsage"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.ModelUsage) == 0 {
		return base
	}
	out := append([]ModelInfo(nil), base...)
	for id := range payload.ModelUsage {
		out = appendUniqueModel(out, ModelInfo{ID: id, Label: id})
	}
	return out
}

func enrichGeminiModelsFromCache(home string, base []ModelInfo) []ModelInfo {
	out := append([]ModelInfo(nil), base...)
	if raw, err := os.ReadFile(filepath.Join(home, ".gemini", "settings.json")); err == nil {
		var s struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s.Model) != "" {
			out = appendUniqueModel(out, ModelInfo{ID: s.Model, Label: s.Model})
		}
	}
	return out
}
