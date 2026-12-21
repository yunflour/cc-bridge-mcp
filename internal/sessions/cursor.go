package sessions

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

// ParseCursorDeepLink extracts a background-agent ID (bc-*) from a Cursor or
// Grok Build deeplink URL (e.g. cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-123)
// or returns the bare bc-* ID directly.
func ParseCursorDeepLink(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "bc-") && !strings.ContainsAny(s, " \t\r\n/?#") {
		return s, true
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "cursor" && scheme != "grokbuild" && scheme != "grok-build" {
		return "", false
	}
	if bcID := strings.TrimSpace(u.Query().Get("bcId")); bcID != "" {
		return bcID, true
	}
	if bcID := strings.TrimSpace(u.Query().Get("id")); strings.HasPrefix(bcID, "bc-") {
		return bcID, true
	}
	return "", false
}

// BuildCursorDeepLink builds the official Cursor background-agent deeplink for bcID.
func BuildCursorDeepLink(bcID string) string {
	id := strings.TrimSpace(bcID)
	if id == "" {
		return ""
	}
	return "cursor://anysphere.cursor-deeplink/background-agent?bcId=" + url.QueryEscape(id)
}

// NormalizeCursorEngineAlias maps grokbuild / grok-build aliases to "cursor".
func NormalizeCursorEngineAlias(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "grokbuild", "grok-build", "grok_build":
		return "cursor"
	default:
		return strings.ToLower(strings.TrimSpace(engine))
	}
}

func cursorGlobalStateDBPaths(homeDir string) []string {
	var paths []string
	switch runtime.GOOS {
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			paths = append(paths,
				filepath.Join(appData, "Cursor", "User", "globalStorage", "state.vscdb"),
				filepath.Join(appData, "Grok Build", "User", "globalStorage", "state.vscdb"),
			)
		}
		if homeDir != "" {
			paths = append(paths,
				filepath.Join(homeDir, "AppData", "Roaming", "Cursor", "User", "globalStorage", "state.vscdb"),
				filepath.Join(homeDir, "AppData", "Roaming", "Grok Build", "User", "globalStorage", "state.vscdb"),
			)
		}
	case "darwin":
		if homeDir != "" {
			paths = append(paths,
				filepath.Join(homeDir, "Library", "Application Support", "Cursor", "User", "globalStorage", "state.vscdb"),
				filepath.Join(homeDir, "Library", "Application Support", "Grok Build", "User", "globalStorage", "state.vscdb"),
			)
		}
	default:
		if homeDir != "" {
			paths = append(paths,
				filepath.Join(homeDir, ".config", "Cursor", "User", "globalStorage", "state.vscdb"),
				filepath.Join(homeDir, ".config", "Grok Build", "User", "globalStorage", "state.vscdb"),
			)
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		clean := filepath.Clean(p)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		if _, err := os.Stat(clean); err == nil {
			out = append(out, clean)
		}
	}
	return out
}

func countCursorSessions(homeDir string) int {
	n := countDirSessionFiles(filepath.Join(homeDir, ".cursor", "agent-transcripts"), true)
	for _, dbPath := range cursorGlobalStateDBPaths(homeDir) {
		n += len(readCursorStateDBSessions(dbPath))
	}
	return n
}

func scanCursorSessions(homeDir string, pc *transientPeekCache) []SessionSummary {
	var out []SessionSummary
	seen := map[string]bool{}

	// 1. Local agent-transcripts directory (~/.cursor/agent-transcripts)
	transcriptRoot := filepath.Join(homeDir, ".cursor", "agent-transcripts")
	for _, s := range scanGenericDirSessions("cursor", "inbox", transcriptRoot, true, pc) {
		if !seen[s.SessionID] {
			seen[s.SessionID] = true
			out = append(out, s)
		}
	}

	// 2. Global state.vscdb (cloudAgentRepository.agents.* & composer.composerData)
	for _, dbPath := range cursorGlobalStateDBPaths(homeDir) {
		for _, s := range readCursorStateDBSessions(dbPath) {
			if !seen[s.SessionID] {
				seen[s.SessionID] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func readCursorStateDBSessions(dbPath string) []SessionSummary {
	var out []SessionSummary
	info, err := os.Stat(dbPath)
	if err != nil {
		return nil
	}
	fallbackMs := info.ModTime().UnixMilli()

	_ = core.QuerySQLiteTable(dbPath, "ItemTable", []string{"key", "value"}, func(vals []string) bool {
		if len(vals) < 2 {
			return true
		}
		key, rawVal := vals[0], vals[1]
		switch {
		case strings.HasPrefix(key, "cloudAgentRepository.agents."):
			if s, ok := parseCursorCloudAgentJSON(key, rawVal, dbPath, fallbackMs); ok {
				out = append(out, s)
			}
		case key == "composer.composerData" || key == "composerHeaders":
			out = append(out, parseCursorComposerListJSON(rawVal, dbPath, fallbackMs)...)
		}
		return len(out) < maxPerEngineSessions
	})
	return out
}

func parseCursorCloudAgentJSON(key, rawVal, dbPath string, fallbackMs int64) (SessionSummary, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(rawVal), &obj); err != nil {
		return SessionSummary{}, false
	}
	id := firstString(obj, "id", "bcId", "agentId")
	if id == "" {
		id = strings.TrimPrefix(key, "cloudAgentRepository.agents.")
	}
	if id == "" {
		return SessionSummary{}, false
	}
	title := firstString(obj, "name", "title", "summary")
	if title == "" {
		title = id
	}
	cwd := firstString(obj, "repoPath", "workspacePath", "cwd")
	preview := firstString(obj, "summary", "prompt", "lastMessage")
	if preview == "" && strings.HasPrefix(id, "bc-") {
		preview = BuildCursorDeepLink(id)
	}
	tsMs := extractMillis(obj, "updatedAt", "createdAt", fallbackMs)
	status := "idle"
	if st := strings.ToLower(firstString(obj, "status")); st == "running" || st == "in_progress" {
		status = "running"
	}
	return SessionSummary{
		ID:              "cursor:" + id,
		AgentID:         "cursor",
		SessionID:       id,
		Engine:          "cursor",
		Title:           title,
		Cwd:             cwd,
		Status:          status,
		Transport:       "inbox",
		UpdatedAt:       time.UnixMilli(tsMs).UTC().Format(time.RFC3339),
		Preview:         preview,
		FilePath:        dbPath,
		UpdatedAtUnixMs: tsMs,
	}, true
}

func parseCursorComposerListJSON(rawVal, dbPath string, fallbackMs int64) []SessionSummary {
	var wrapper map[string]any
	if err := json.Unmarshal([]byte(rawVal), &wrapper); err != nil {
		return nil
	}
	rawList, _ := wrapper["allComposers"].([]any)
	if len(rawList) == 0 {
		rawList, _ = wrapper["composers"].([]any)
	}
	var out []SessionSummary
	for _, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := firstString(m, "composerId", "id")
		if id == "" {
			continue
		}
		title := firstString(m, "name", "title")
		if title == "" {
			title = "Cursor Composer " + id[:min(8, len(id))]
		}
		tsMs := extractMillis(m, "lastUpdatedAt", "createdAt", fallbackMs)
		out = append(out, SessionSummary{
			ID:              "cursor:" + id,
			AgentID:         "cursor",
			SessionID:       id,
			Engine:          "cursor",
			Title:           title,
			Status:          "idle",
			Transport:       "inbox",
			UpdatedAt:       time.UnixMilli(tsMs).UTC().Format(time.RFC3339),
			Preview:         firstString(m, "subtitle", "text"),
			FilePath:        dbPath,
			UpdatedAtUnixMs: tsMs,
		})
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func extractMillis(m map[string]any, primary, secondary string, fallback int64) int64 {
	for _, k := range []string{primary, secondary} {
		switch v := m[k].(type) {
		case float64:
			if v > 1e12 {
				return int64(v)
			}
			if v > 1e9 {
				return int64(v * 1000)
			}
		case string:
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				return t.UnixMilli()
			}
		}
	}
	return fallback
}
