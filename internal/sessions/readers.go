package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

type cachedPeekMeta struct {
	Mtime   int64  `json:"m"`
	Size    int64  `json:"s"`
	Title   string `json:"t,omitempty"`
	Cwd     string `json:"c,omitempty"`
	Preview string `json:"p,omitempty"`
	Model   string `json:"mo,omitempty"`
}

// transientPeekCache holds peek metadata only during a single Refresh pass so zero MB stay pinned in global RAM.
type transientPeekCache struct {
	mu      sync.Mutex
	prev    map[string]cachedPeekMeta
	next    map[string]cachedPeekMeta
	changed bool
}

func newTransientPeekCache(cachePath string) *transientPeekCache {
	tc := &transientPeekCache{
		next: make(map[string]cachedPeekMeta, 128),
	}
	if cachePath == "" {
		return tc
	}
	st, err := os.Stat(cachePath)
	if err != nil {
		return tc
	}
	// Skip unmarshaling oversized legacy cache files (> 512 KB) to avoid multi-MB map allocations;
	// peeking only top-K files directly and rewriting a compact cache is faster and uses ~100x less RAM.
	if st.Size() > 512*1024 {
		tc.changed = true
		return tc
	}
	b, err := os.ReadFile(cachePath)
	if err != nil {
		return tc
	}
	var m map[string]cachedPeekMeta
	if json.Unmarshal(b, &m) == nil && len(m) > 0 {
		tc.prev = m
		if len(m) > 400 {
			tc.changed = true
		}
	}
	return tc
}

func (tc *transientPeekCache) lookupOrPeek(p string, mtime, size int64) (string, string, string, string) {
	tc.mu.Lock()
	if tc.prev != nil {
		if c, ok := tc.prev[p]; ok && c.Mtime == mtime && c.Size == size {
			tc.next[p] = c
			tc.mu.Unlock()
			return c.Title, c.Cwd, c.Preview, c.Model
		}
	}
	tc.mu.Unlock()

	title, cwd, preview, model := peekJSONLSession(p)
	meta := cachedPeekMeta{
		Mtime:   mtime,
		Size:    size,
		Title:   truncateText(title, 90),
		Cwd:     cwd,
		Preview: truncateText(preview, 180),
		Model:   model,
	}
	tc.mu.Lock()
	tc.next[p] = meta
	tc.changed = true
	tc.mu.Unlock()
	return meta.Title, meta.Cwd, meta.Preview, meta.Model
}

func (tc *transientPeekCache) savePruned(cachePath string) {
	if cachePath == "" {
		return
	}
	tc.mu.Lock()
	if !tc.changed {
		tc.mu.Unlock()
		return
	}
	data, err := json.Marshal(tc.next)
	tc.mu.Unlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(cachePath), 0o700)
	tmp := cachePath + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, cachePath)
	}
}

type walkFileItem struct {
	path  string
	name  string
	mtime int64
	mod   time.Time
	size  int64
}

func countDirSessionFiles(root string, allowJSON bool) int {
	if _, err := os.Stat(root); err != nil {
		return 0
	}
	count := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if strings.HasSuffix(lower, ".jsonl") || (allowJSON && strings.HasSuffix(lower, ".json")) {
			count++
		}
		return nil
	})
	return count
}

func countAllEngineSessions(h string) map[string]int {
	counts := make(map[string]int, 16)
	add := func(engine string, n int) {
		if n > 0 {
			counts[engine] += n
		}
	}
	add("claude", countDirSessionFiles(filepath.Join(h, ".claude", "projects"), false))
	add("codex", countDirSessionFiles(filepath.Join(h, ".codex", "sessions"), false))

	ocCount := 0
	ocDB := filepath.Join(h, ".local", "share", "opencode", "opencode.db")
	if _, err := os.Stat(ocDB); err == nil {
		_ = core.QuerySQLiteTable(ocDB, "session", []string{"id"}, func(vals []string) bool {
			if vals[0] != "" {
				ocCount++
			}
			return true
		})
	}
	if ocCount == 0 {
		ocCount = countDirSessionFiles(filepath.Join(h, ".local", "share", "opencode", "storage", "session"), true)
	}
	add("opencode", ocCount)

	add("dsh", countDirSessionFiles(filepath.Join(h, ".dsh", "sessions"), true))
	add("zcode", countDirSessionFiles(filepath.Join(h, ".zcode", "sessions"), true))
	add("workbuddy", countDirSessionFiles(filepath.Join(h, ".workbuddy", "sessions"), true))
	add("codebuddy", countDirSessionFiles(filepath.Join(h, ".codebuddy", "sessions"), true))
	add("kimi", countDirSessionFiles(filepath.Join(h, ".kimi", "sessions"), true))
	add("qoder", countDirSessionFiles(filepath.Join(h, ".qoder", "sessions"), true))
	add("gemini", countDirSessionFiles(filepath.Join(h, ".gemini", "tmp"), true))
	add("pi", countDirSessionFiles(filepath.Join(h, ".pi", "sessions"), true))
	agyCount := countDirSessionFiles(filepath.Join(h, ".gemini", "antigravity", "conversations"), true) +
		countDirSessionFiles(filepath.Join(h, ".gemini", "antigravity-cli", "brain"), true)
	add("antigravity", agyCount)
	add("doubao", countDirSessionFiles(filepath.Join(h, ".doubao"), true))
	add("accio", countDirSessionFiles(filepath.Join(h, ".accio", "sessions"), true))
	add("factory", countDirSessionFiles(filepath.Join(h, ".factory", "sessions"), true))
	add("hermes", countDirSessionFiles(filepath.Join(h, ".hermes", "sessions"), true))
	add("openclaw", countDirSessionFiles(filepath.Join(h, ".openclaw", "sessions"), true))
	add("cursor", countCursorSessions(h))
	return counts
}

func scanJSONLDirTopK(root string, allowJSON bool, maxKeep int, pc *transientPeekCache, build func(it walkFileItem, title, cwd, preview, model string) SessionSummary) []SessionSummary {
	if _, err := os.Stat(root); err != nil {
		return nil
	}
	if maxKeep <= 0 {
		maxKeep = maxPerEngineSessions
	}
	items := make([]walkFileItem, 0, maxKeep+16)
	minMtime := int64(0)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if !strings.HasSuffix(lower, ".jsonl") && (!allowJSON || !strings.HasSuffix(lower, ".json")) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 || info.Size() > 50*1024*1024 {
			return nil
		}
		mt := info.ModTime().UnixNano()
		if len(items) >= maxKeep && mt <= minMtime {
			return nil
		}
		items = append(items, walkFileItem{
			path:  p,
			name:  d.Name(),
			mtime: mt,
			mod:   info.ModTime(),
			size:  info.Size(),
		})
		if len(items) >= maxKeep*2 {
			sort.Slice(items, func(i, j int) bool { return items[i].mtime > items[j].mtime })
			items = items[:maxKeep]
			minMtime = items[maxKeep-1].mtime
		}
		return nil
	})
	if len(items) == 0 {
		return nil
	}
	if len(items) > maxKeep {
		sort.Slice(items, func(i, j int) bool { return items[i].mtime > items[j].mtime })
		items = items[:maxKeep]
	}

	out := make([]SessionSummary, len(items))
	workers := 2
	if len(items) < workers {
		workers = len(items)
	}
	var nextIdx int
	var idxMu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				idxMu.Lock()
				i := nextIdx
				nextIdx++
				idxMu.Unlock()
				if i >= len(items) {
					return
				}
				it := items[i]
				title, cwd, preview, model := pc.lookupOrPeek(it.path, it.mtime, it.size)
				out[i] = build(it, title, cwd, preview, model)
			}
		}()
	}
	wg.Wait()
	return out
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func truncateText(s string, maxLen int) string {
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func extractRawContentText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] == 'n' {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	if raw[0] == '[' {
		var arr []struct {
			Text    string `json:"text"`
			Content string `json:"content"`
		}
		if json.Unmarshal(raw, &arr) == nil {
			var parts []string
			for _, item := range arr {
				if item.Text != "" {
					parts = append(parts, item.Text)
				} else if item.Content != "" {
					parts = append(parts, item.Content)
				}
			}
			return strings.Join(parts, "\n")
		}
		return ""
	}
	if raw[0] == '{' {
		var obj struct {
			Text    string          `json:"text"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if obj.Text != "" {
				return obj.Text
			}
			if len(obj.Content) > 0 {
				return extractRawContentText(obj.Content)
			}
		}
	}
	return ""
}

func extractTextFromContent(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if t, _ := m["text"].(string); t != "" {
					parts = append(parts, t)
				} else if c, _ := m["content"].(string); c != "" {
					parts = append(parts, c)
				}
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if t, _ := v["text"].(string); t != "" {
			return t
		}
		if c, ok := v["content"]; ok {
			return extractTextFromContent(c)
		}
	}
	return ""
}

func scanClaudeSessions(homeDir string, pc *transientPeekCache) []SessionSummary {
	root := filepath.Join(homeDir, ".claude", "projects")
	return scanJSONLDirTopK(root, false, maxPerEngineSessions, pc, func(it walkFileItem, title, cwd, preview, model string) SessionSummary {
		sid := strings.TrimSuffix(it.name, ".jsonl")
		if title == "" {
			title = sid
		}
		return SessionSummary{
			ID:              "claude:" + sid,
			AgentID:         "claude:" + shortID(sid),
			SessionID:       sid,
			Engine:          "claude",
			Title:           truncateText(title, 90),
			Cwd:             cwd,
			Project:         filepath.Base(cwd),
			Status:          "idle",
			SupportsPush:    true,
			Transport:       "claude_cli",
			UpdatedAt:       it.mod.UTC().Format(time.RFC3339),
			Preview:         truncateText(preview, 180),
			Model:           model,
			FilePath:        it.path,
			UpdatedAtUnixMs: it.mod.UnixMilli(),
		}
	})
}

func readCodexArchivedSessionIDs(homeDir string) map[string]struct{} {
	dbPath := filepath.Join(homeDir, ".codex", "state_5.sqlite")
	if _, err := os.Stat(dbPath); err != nil {
		return nil
	}
	archived := make(map[string]struct{})
	_ = core.QuerySQLiteTable(dbPath, "threads", []string{"id", "archived"}, func(vals []string) bool {
		if len(vals) < 2 {
			return true
		}
		id := strings.TrimSpace(vals[0])
		arch := strings.TrimSpace(vals[1])
		if id != "" && arch != "" && arch != "0" && strings.ToLower(arch) != "false" {
			archived[id] = struct{}{}
		}
		return true
	})
	return archived
}

func extractCodexSessionID(filename string) string {
	base := strings.TrimSuffix(filename, ".jsonl")
	// Codex rollout filenames often end with a 36-char UUID, e.g. rollout-2026-12-20T10-00-00-019c...-....
	if len(base) >= 36 {
		cand := base[len(base)-36:]
		if cand[8] == '-' && cand[13] == '-' && cand[18] == '-' && cand[23] == '-' {
			return cand
		}
	}
	return base
}

func codexRolloutHasActivity(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 8*1024)
	for linesRead := 0; linesRead < 80; linesRead++ {
		rawLine, isPrefix, err := br.ReadLine()
		if len(rawLine) == 0 && err != nil {
			break
		}
		if isPrefix {
			for isPrefix && err == nil {
				_, isPrefix, err = br.ReadLine()
			}
			// A >8KB line in a Codex rollout strongly implies real content/tool output.
			return true
		}
		rawLine = bytes.TrimSpace(rawLine)
		if len(rawLine) == 0 || rawLine[0] != '{' {
			if err == io.EOF {
				break
			}
			continue
		}
		var obj struct {
			Type    string `json:"type"`
			Payload *struct {
				Type    string          `json:"type"`
				Role    string          `json:"role"`
				Message string          `json:"message"`
				Content json.RawMessage `json:"content"`
				Info    *struct {
					LastTokenUsage *struct {
						TotalTokens int64 `json:"total_tokens"`
					} `json:"last_token_usage"`
					TotalTokenUsage *struct {
						TotalTokens int64 `json:"total_tokens"`
					} `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(rawLine, &obj) != nil {
			if err == io.EOF {
				break
			}
			continue
		}
		if obj.Type == "session_meta" || obj.Payload == nil {
			if err == io.EOF {
				break
			}
			continue
		}
		p := obj.Payload
		if obj.Type == "event_msg" {
			switch p.Type {
			case "user_message":
				if strings.TrimSpace(p.Message) != "" {
					return true
				}
			case "task_started", "turn_started", "task_complete", "turn_completed", "turn_aborted", "turn_cancelled", "turn_canceled":
				return true
			case "token_count":
				if p.Info != nil {
					if (p.Info.LastTokenUsage != nil && p.Info.LastTokenUsage.TotalTokens > 0) ||
						(p.Info.TotalTokenUsage != nil && p.Info.TotalTokenUsage.TotalTokens > 0) {
						return true
					}
				}
			}
		} else if obj.Type == "response_item" {
			switch p.Type {
			case "message":
				if (p.Role == "user" || p.Role == "assistant") && strings.TrimSpace(extractRawContentText(p.Content)) != "" {
					return true
				}
			case "reasoning", "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "tool_call", "tool_result":
				return true
			default:
				low := strings.ToLower(p.Type)
				if strings.HasSuffix(low, "_call") || strings.HasSuffix(low, "_call_output") ||
					strings.HasSuffix(low, "_tool_use") || strings.HasSuffix(low, "_tool_result") {
					return true
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	return false
}

func scanCodexSessions(homeDir string, pc *transientPeekCache) []SessionSummary {
	root := filepath.Join(homeDir, ".codex", "sessions")
	archivedIDs := readCodexArchivedSessionIDs(homeDir)
	raw := scanJSONLDirTopK(root, false, maxPerEngineSessions, pc, func(it walkFileItem, title, cwd, preview, model string) SessionSummary {
		baseID := strings.TrimSuffix(it.name, ".jsonl")
		uuid := extractCodexSessionID(it.name)
		if _, isArch := archivedIDs[baseID]; isArch {
			return SessionSummary{}
		}
		if _, isArch := archivedIDs[uuid]; isArch {
			return SessionSummary{}
		}
		// Filter empty Codex drafts that only contain session_meta and no activity.
		if title == "" && preview == "" && !codexRolloutHasActivity(it.path) {
			return SessionSummary{}
		}
		sid := baseID
		if title == "" {
			title = sid
		}
		return SessionSummary{
			ID:              "codex:" + sid,
			AgentID:         "codex:" + shortID(sid),
			SessionID:       sid,
			Engine:          "codex",
			Title:           truncateText(title, 90),
			Cwd:             cwd,
			Project:         filepath.Base(cwd),
			Status:          "idle",
			SupportsPush:    true,
			ForegroundPush:  true,
			QueueSupported:  true,
			Transport:       "codex_queue",
			UpdatedAt:       it.mod.UTC().Format(time.RFC3339),
			Preview:         truncateText(preview, 180),
			Model:           model,
			FilePath:        it.path,
			UpdatedAtUnixMs: it.mod.UnixMilli(),
		}
	})
	out := raw[:0]
	for _, s := range raw {
		if s.ID != "" {
			out = append(out, s)
		}
	}
	return out
}

func extractDshRowTitle(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] == 'n' {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	if raw[0] == '{' {
		var obj struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			return strings.TrimSpace(obj.Title)
		}
	}
	return ""
}

func readDshProjCacheMeta(homeDir, sid string) (title, cwd string) {
	if sid == "" {
		return "", ""
	}
	cacheFile := filepath.Join(homeDir, ".dsh", "storages", "session_projcache", "sessions", sid+".json")
	raw, err := os.ReadFile(cacheFile)
	if err != nil {
		return "", ""
	}
	var meta struct {
		Record struct {
			Identity struct {
				Cwd string `json:"cwd"`
			} `json:"identity"`
			Rows struct {
				Title struct {
					Val json.RawMessage `json:"val"`
				} `json:"title"`
				TitleSnapshot struct {
					Val json.RawMessage `json:"val"`
				} `json:"titleSnapshot"`
				SessionTitle struct {
					Val json.RawMessage `json:"val"`
				} `json:"sessionTitle"`
			} `json:"rows"`
		} `json:"record"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return "", ""
	}
	cwd = strings.TrimSpace(meta.Record.Identity.Cwd)
	for _, cand := range []json.RawMessage{
		meta.Record.Rows.Title.Val,
		meta.Record.Rows.TitleSnapshot.Val,
		meta.Record.Rows.SessionTitle.Val,
	} {
		if t := extractDshRowTitle(cand); t != "" {
			title = t
			break
		}
	}
	return title, cwd
}

func scanDshSessions(homeDir string, pc *transientPeekCache) []SessionSummary {
	root := filepath.Join(homeDir, ".dsh", "sessions")
	out := scanGenericDirSessions("dsh", "dsh_cli", root, false, pc)
	for i := range out {
		sid := out[i].SessionID
		cachedTitle, cachedCwd := readDshProjCacheMeta(homeDir, sid)
		if cachedTitle != "" {
			out[i].Title = truncateText(cachedTitle, 90)
		}
		if out[i].Cwd == "" && cachedCwd != "" {
			out[i].Cwd = cachedCwd
			out[i].Project = filepath.Base(cachedCwd)
		}
	}
	return out
}

func scanOpenCodeSessions(homeDir string, _ *transientPeekCache) []SessionSummary {
	var out []SessionSummary
	dbPath := filepath.Join(homeDir, ".local", "share", "opencode", "opencode.db")
	if _, err := os.Stat(dbPath); err == nil {
		_ = core.QuerySQLiteTable(dbPath, "session", []string{"id", "title", "directory", "time_updated"}, func(vals []string) bool {
			id := vals[0]
			if id == "" {
				return true
			}
			title := vals[1]
			if title == "" {
				title = id
			}
			dir := vals[2]
			updated, _ := strconv.ParseInt(vals[3], 10, 64)
			ts := time.UnixMilli(updated).UTC()
			if updated > 0 && updated < 1e11 {
				ts = time.Unix(updated, 0).UTC()
			}
			out = append(out, SessionSummary{
				ID:              "opencode:" + id,
				AgentID:         "opencode:" + shortID(id),
				SessionID:       id,
				Engine:          "opencode",
				Title:           truncateText(title, 90),
				Cwd:             dir,
				Project:         filepath.Base(dir),
				Status:          "idle",
				SupportsPush:    true,
				QueueSupported:  true,
				Transport:       "opencode_cli",
				UpdatedAt:       ts.Format(time.RFC3339),
				UpdatedAtUnixMs: ts.UnixMilli(),
			})
			return true
		})
		if len(out) > 0 {
			sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAtUnixMs > out[j].UpdatedAtUnixMs })
			if len(out) > maxPerEngineSessions {
				out = out[:maxPerEngineSessions]
			}
			return out
		}
	}

	jsonRoot := filepath.Join(homeDir, ".local", "share", "opencode", "storage", "session")
	if _, err := os.Stat(jsonRoot); err != nil {
		return nil
	}
	var files []walkFileItem
	minMtime := int64(0)
	_ = filepath.WalkDir(jsonRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() == 0 || info.Size() > 1024*1024 {
			return nil
		}
		mt := info.ModTime().UnixNano()
		if len(files) >= maxPerEngineSessions && mt <= minMtime {
			return nil
		}
		files = append(files, walkFileItem{path: p, name: d.Name(), mtime: mt, mod: info.ModTime(), size: info.Size()})
		if len(files) >= maxPerEngineSessions*2 {
			sort.Slice(files, func(i, j int) bool { return files[i].mtime > files[j].mtime })
			files = files[:maxPerEngineSessions]
			minMtime = files[maxPerEngineSessions-1].mtime
		}
		return nil
	})
	if len(files) > maxPerEngineSessions {
		sort.Slice(files, func(i, j int) bool { return files[i].mtime > files[j].mtime })
		files = files[:maxPerEngineSessions]
	}
	for _, it := range files {
		b, err := os.ReadFile(it.path)
		if err != nil {
			continue
		}
		var doc struct {
			ID        string `json:"id"`
			Title     string `json:"title"`
			Directory string `json:"directory"`
			Time      struct {
				Updated int64 `json:"updated"`
			} `json:"time"`
		}
		if json.Unmarshal(b, &doc) != nil || doc.ID == "" {
			continue
		}
		ms := doc.Time.Updated
		if ms == 0 {
			ms = it.mod.UnixMilli()
		}
		title := doc.Title
		if title == "" {
			title = doc.ID
		}
		out = append(out, SessionSummary{
			ID:              "opencode:" + doc.ID,
			AgentID:         "opencode:" + shortID(doc.ID),
			SessionID:       doc.ID,
			Engine:          "opencode",
			Title:           truncateText(title, 90),
			Cwd:             doc.Directory,
			Project:         filepath.Base(doc.Directory),
			Status:          "idle",
			SupportsPush:    true,
			QueueSupported:  true,
			Transport:       "opencode_cli",
			UpdatedAt:       time.UnixMilli(ms).UTC().Format(time.RFC3339),
			FilePath:        it.path,
			UpdatedAtUnixMs: ms,
		})
	}
	return out
}

func scanGenericDirSessions(engine, transport, rootDir string, supportsPush bool, pc *transientPeekCache) []SessionSummary {
	return scanJSONLDirTopK(rootDir, true, maxPerEngineSessions, pc, func(it walkFileItem, title, cwd, preview, model string) SessionSummary {
		sid := strings.TrimSuffix(strings.TrimSuffix(it.name, ".jsonl"), ".json")
		if title == "" {
			title = sid
		}
		return SessionSummary{
			ID:              engine + ":" + sid,
			AgentID:         engine + ":" + shortID(sid),
			SessionID:       sid,
			Engine:          engine,
			Title:           truncateText(title, 90),
			Cwd:             cwd,
			Project:         filepath.Base(cwd),
			Status:          "idle",
			SupportsPush:    supportsPush,
			Transport:       transport,
			UpdatedAt:       it.mod.UTC().Format(time.RFC3339),
			Preview:         truncateText(preview, 180),
			Model:           model,
			FilePath:        it.path,
			UpdatedAtUnixMs: it.mod.UnixMilli(),
		}
	})
}

var peekReaderPool = make(chan *bufio.Reader, 1)

func init() {
	core.RegisterMemoryCleanup(func() {
		for {
			select {
			case <-peekReaderPool:
			default:
				return
			}
		}
	})
}

type peekLineEnvelope struct {
	Role             string          `json:"role"`
	Type             string          `json:"type"`
	Model            string          `json:"model"`
	Cwd              string          `json:"cwd"`
	WorkingDirectory string          `json:"workingDirectory"`
	Workdir          string          `json:"workdir"`
	ProjectPath      string          `json:"projectPath"`
	Directory        string          `json:"directory"`
	Text             string          `json:"text"`
	Content          json.RawMessage `json:"content"`
	Message          *struct {
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Payload *struct {
		Role    string          `json:"role"`
		Cwd     string          `json:"cwd"`
		Content json.RawMessage `json:"content"`
	} `json:"payload"`
}

func peekJSONLSession(path string) (title, cwd, preview, model string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	var br *bufio.Reader
	select {
	case br = <-peekReaderPool:
		br.Reset(f)
	default:
		br = bufio.NewReaderSize(f, 8*1024)
	}
	defer func() {
		br.Reset(bytes.NewReader(nil))
		select {
		case peekReaderPool <- br:
		default:
		}
	}()

	for linesRead := 0; linesRead < 40; linesRead++ {
		rawLine, isPrefix, err := br.ReadLine()
		if len(rawLine) == 0 && err != nil {
			break
		}
		if isPrefix {
			// Skip oversized line (> 8KB) without allocating megabytes
			var lineBuf []byte
			if len(rawLine) <= 64*1024 {
				lineBuf = append(lineBuf, rawLine...)
			}
			for isPrefix && err == nil {
				var more []byte
				more, isPrefix, err = br.ReadLine()
				if lineBuf != nil && len(lineBuf)+len(more) <= 64*1024 {
					lineBuf = append(lineBuf, more...)
				} else {
					lineBuf = nil
				}
			}
			rawLine = lineBuf
		}
		rawLine = bytes.TrimSpace(rawLine)
		if len(rawLine) == 0 || rawLine[0] != '{' {
			if err == io.EOF {
				break
			}
			continue
		}
		var env peekLineEnvelope
		if json.Unmarshal(rawLine, &env) != nil {
			if err == io.EOF {
				break
			}
			continue
		}
		if cwd == "" {
			for _, cand := range []string{env.Cwd, env.WorkingDirectory, env.Workdir, env.ProjectPath, env.Directory} {
				if cand != "" {
					cwd = cand
					break
				}
			}
			if cwd == "" && env.Payload != nil && env.Payload.Cwd != "" {
				cwd = env.Payload.Cwd
			}
		}
		if model == "" {
			if env.Model != "" {
				model = env.Model
			} else if env.Message != nil && env.Message.Model != "" {
				model = env.Message.Model
			}
		}
		role := env.Role
		typ := env.Type
		var text string
		if env.Message != nil {
			if env.Message.Role != "" {
				role = env.Message.Role
			}
			text = extractRawContentText(env.Message.Content)
		} else if env.Payload != nil {
			if env.Payload.Role != "" {
				role = env.Payload.Role
			}
			text = extractRawContentText(env.Payload.Content)
		} else {
			text = extractRawContentText(env.Content)
			if text == "" {
				text = env.Text
			}
		}
		text = strings.TrimSpace(text)
		if text != "" {
			if title == "" && (role == "user" || typ == "user") {
				title = truncateText(text, 90)
			}
			if role == "assistant" || typ == "assistant" {
				preview = truncateText(text, 180)
			}
		}
		if (title != "" && cwd != "" && preview != "" && model != "") || err == io.EOF {
			break
		}
	}
	return
}

// ReadSessionDetail loads and normalizes messages from a session file.
func ReadSessionDetail(summary SessionSummary, limit int) SessionDetail {
	if limit <= 0 {
		limit = 200
	}
	detail := SessionDetail{
		Session:  summary,
		Messages: make([]MessageTurn, 0),
	}
	if summary.FilePath == "" {
		return detail
	}
	f, err := os.Open(summary.FilePath)
	if err != nil {
		return detail
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 4*1024), 8*1024*1024)
	idx := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] != '{' {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		role, _ := m["role"].(string)
		typ, _ := m["type"].(string)
		ts, _ := m["timestamp"].(string)
		model, _ := m["model"].(string)
		var content any
		if msg, ok := m["message"].(map[string]any); ok {
			if r, _ := msg["role"].(string); r != "" {
				role = r
			}
			if md, _ := msg["model"].(string); md != "" {
				model = md
			}
			content = msg["content"]
		} else if payload, ok := m["payload"].(map[string]any); ok {
			if r, _ := payload["role"].(string); r != "" {
				role = r
			}
			content = payload["content"]
		} else {
			content = m["content"]
		}
		if role == "" && (typ == "user" || typ == "assistant") {
			role = typ
		}
		if role != "user" && role != "assistant" && role != "system" {
			continue
		}
		var steps []ToolCallStep
		if arr, ok := content.([]any); ok {
			for _, item := range arr {
				block, ok := item.(map[string]any)
				if !ok {
					continue
				}
				btype, _ := block["type"].(string)
				switch btype {
				case "thinking":
					t, _ := block["thinking"].(string)
					if t != "" {
						steps = append(steps, ToolCallStep{Kind: "thinking", Summary: truncateText(t, 120), Output: t})
					}
				case "tool_use":
					name, _ := block["name"].(string)
					id, _ := block["id"].(string)
					steps = append(steps, ToolCallStep{ID: id, Kind: "tool", Name: name, Input: block["input"], Status: "ok"})
				}
			}
		}
		text := strings.TrimSpace(extractTextFromContent(content))
		if text == "" && len(steps) == 0 {
			continue
		}
		idx++
		id, _ := m["uuid"].(string)
		if id == "" {
			id = summary.SessionID + "-" + strconv.Itoa(idx)
		}
		detail.Messages = append(detail.Messages, MessageTurn{
			ID:        id,
			Role:      role,
			Text:      text,
			Timestamp: ts,
			Model:     model,
			Steps:     steps,
		})
	}
	detail.Total = len(detail.Messages)
	if len(detail.Messages) > limit {
		detail.Messages = detail.Messages[len(detail.Messages)-limit:]
	}
	return detail
}
