package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

const (
	maxPerEngineSessions = 50
	maxTotalSessions     = 240
	sessionCacheIdleTTL  = 90 * time.Second
)

// Index caches and queries discovered sessions lazily across all supported local engines.
type Index struct {
	artifactDir string
	homeDir     string

	mu           sync.RWMutex
	refreshMu    sync.Mutex
	cached       []SessionSummary
	cachedAt     time.Time
	refreshing   bool
	counts       map[string]int
	countsAt     time.Time
	titlesLoaded bool
	customTitle  map[string]string
	lastUsedUnix atomic.Int64
	evictTimer   *time.Timer
}

// NewIndex creates a lazy multi-engine Session Index with zero startup disk I/O or background scans.
func NewIndex(artifactDir string) *Index {
	home, _ := os.UserHomeDir()
	return &Index{
		artifactDir: artifactDir,
		homeDir:     home,
	}
}

func (idx *Index) titlesPath() string {
	return filepath.Join(idx.artifactDir, "session-titles.json")
}

func (idx *Index) ensureCustomTitlesLocked() {
	if idx.titlesLoaded {
		return
	}
	idx.titlesLoaded = true
	if idx.artifactDir == "" {
		return
	}
	b, err := os.ReadFile(idx.titlesPath())
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(b, &m) == nil && len(m) > 0 {
		idx.customTitle = m
	}
}

func (idx *Index) touchAndScheduleEvict() {
	idx.lastUsedUnix.Store(time.Now().Unix())
	idx.mu.Lock()
	if idx.evictTimer == nil {
		idx.evictTimer = time.AfterFunc(sessionCacheIdleTTL, idx.evictIfIdle)
	} else {
		idx.evictTimer.Reset(sessionCacheIdleTTL)
	}
	idx.mu.Unlock()
}

func (idx *Index) evictIfIdle() {
	last := idx.lastUsedUnix.Load()
	if last > 0 && time.Since(time.Unix(last, 0)) < sessionCacheIdleTTL-time.Second {
		idx.mu.Lock()
		if idx.evictTimer != nil {
			idx.evictTimer.Reset(sessionCacheIdleTTL)
		}
		idx.mu.Unlock()
		return
	}
	freed := false
	idx.mu.Lock()
	if len(idx.cached) > 0 {
		idx.cached = nil
		idx.cachedAt = time.Time{}
		freed = true
	}
	idx.evictTimer = nil
	idx.mu.Unlock()
	if freed {
		core.ReclaimOSMemory()
	}
}

// Rename saves a custom display title for a session ID.
func (idx *Index) Rename(sessionKey, title string) error {
	idx.mu.Lock()
	idx.ensureCustomTitlesLocked()
	if idx.customTitle == nil {
		idx.customTitle = make(map[string]string)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		delete(idx.customTitle, sessionKey)
		idx.cachedAt = time.Time{}
	} else {
		idx.customTitle[sessionKey] = title
		for i := range idx.cached {
			if idx.cached[i].ID == sessionKey {
				idx.cached[i].Title = title
			}
		}
	}
	data, err := json.MarshalIndent(idx.customTitle, "", "  ")
	idx.mu.Unlock()
	if err != nil {
		return err
	}
	_ = os.MkdirAll(idx.artifactDir, 0o700)
	return os.WriteFile(idx.titlesPath(), data, 0o600)
}

// CountsByEngine returns per-engine session counts without parsing JSONL bodies or populating the session cache.
func (idx *Index) CountsByEngine() map[string]int {
	idx.mu.RLock()
	if !idx.countsAt.IsZero() && time.Since(idx.countsAt) < 60*time.Second && idx.counts != nil {
		out := make(map[string]int, len(idx.counts))
		for k, v := range idx.counts {
			out[k] = v
		}
		idx.mu.RUnlock()
		return out
	}
	idx.mu.RUnlock()

	counts := countAllEngineSessions(idx.homeDir)
	idx.mu.Lock()
	idx.counts = counts
	idx.countsAt = time.Now()
	out := make(map[string]int, len(counts))
	for k, v := range counts {
		out[k] = v
	}
	idx.mu.Unlock()
	return out
}

// Refresh rescans recent engine sessions using a bounded transient peek cache.
func (idx *Index) Refresh() []SessionSummary {
	idx.refreshMu.Lock()
	defer idx.refreshMu.Unlock()

	idx.mu.RLock()
	if !idx.cachedAt.IsZero() && time.Since(idx.cachedAt) < 5*time.Second {
		snap := idx.cached
		idx.mu.RUnlock()
		return snap
	}
	idx.mu.RUnlock()

	cachePath := ""
	if idx.artifactDir != "" {
		cachePath = filepath.Join(idx.artifactDir, "session-peek-cache.json")
	}
	pc := newTransientPeekCache(cachePath)

	h := idx.homeDir
	jobs := []func() []SessionSummary{
		func() []SessionSummary { return scanClaudeSessions(h, pc) },
		func() []SessionSummary { return scanCodexSessions(h, pc) },
		func() []SessionSummary { return scanOpenCodeSessions(h, pc) },
		func() []SessionSummary { return scanCursorSessions(h, pc) },
		func() []SessionSummary { return scanDshSessions(h, pc) },
		func() []SessionSummary { return scanGenericDirSessions("doubao", "doubao_cli", filepath.Join(h, ".doubao"), true, pc) },
		func() []SessionSummary { return scanGenericDirSessions("zcode", "zcode_cli", filepath.Join(h, ".zcode", "sessions"), true, pc) },
		func() []SessionSummary { return scanGenericDirSessions("workbuddy", "codebuddy_cli", filepath.Join(h, ".workbuddy", "sessions"), true, pc) },
		func() []SessionSummary { return scanGenericDirSessions("codebuddy", "codebuddy_cli", filepath.Join(h, ".codebuddy", "sessions"), true, pc) },
		func() []SessionSummary { return scanGenericDirSessions("kimi", "kimi_cli", filepath.Join(h, ".kimi", "sessions"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("qoder", "qoder_cli", filepath.Join(h, ".qoder", "sessions"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("gemini", "gemini_cli", filepath.Join(h, ".gemini", "tmp"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("pi", "pi_rpc", filepath.Join(h, ".pi", "sessions"), true, pc) },
		func() []SessionSummary { return scanGenericDirSessions("antigravity", "antigravity", filepath.Join(h, ".gemini", "antigravity", "conversations"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("accio", "acp", filepath.Join(h, ".accio", "sessions"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("factory", "acp", filepath.Join(h, ".factory", "sessions"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("hermes", "acp", filepath.Join(h, ".hermes", "sessions"), false, pc) },
		func() []SessionSummary { return scanGenericDirSessions("openclaw", "acp", filepath.Join(h, ".openclaw", "sessions"), false, pc) },
	}

	var all []SessionSummary
	for _, fn := range jobs {
		if res := fn(); len(res) > 0 {
			all = append(all, res...)
		}
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].UpdatedAtUnixMs > all[j].UpdatedAtUnixMs
	})
	if len(all) > maxTotalSessions {
		trimmed := make([]SessionSummary, maxTotalSessions)
		copy(trimmed, all[:maxTotalSessions])
		all = trimmed
	}

	pc.savePruned(cachePath)

	idx.mu.Lock()
	idx.ensureCustomTitlesLocked()
	for i := range all {
		if custom, ok := idx.customTitle[all[i].ID]; ok && custom != "" {
			all[i].Title = custom
		}
	}
	idx.cached = all
	idx.cachedAt = time.Now()
	idx.mu.Unlock()

	idx.touchAndScheduleEvict()
	time.AfterFunc(2500*time.Millisecond, core.ReclaimOSMemory)
	return all
}

// List returns filtered sessions using lazy loading and stale-while-revalidate caching (30s TTL).
func (idx *Index) List(opts ListOptions) ([]SessionSummary, int) {
	idx.touchAndScheduleEvict()

	idx.mu.RLock()
	snap := idx.cached
	hasData := !idx.cachedAt.IsZero()
	stale := time.Since(idx.cachedAt) > 30*time.Second
	idx.mu.RUnlock()

	if !hasData {
		snap = idx.Refresh()
	} else if stale {
		idx.mu.Lock()
		if !idx.refreshing {
			idx.refreshing = true
			go func() {
				idx.Refresh()
				idx.mu.Lock()
				idx.refreshing = false
				idx.mu.Unlock()
			}()
		}
		idx.mu.Unlock()
	}

	q := strings.ToLower(strings.TrimSpace(opts.Query))
	eng := strings.ToLower(strings.TrimSpace(opts.Engine))
	proj := strings.ToLower(strings.TrimSpace(opts.Project))

	filtered := make([]SessionSummary, 0, min(len(snap), 64))
	for _, s := range snap {
		if _, disabled := opts.DisabledEngines[strings.ToLower(s.Engine)]; disabled {
			continue
		}
		if eng != "" && eng != "all" && strings.ToLower(s.Engine) != eng {
			continue
		}
		if proj != "" && !strings.Contains(strings.ToLower(s.Cwd), proj) && !strings.Contains(strings.ToLower(s.Project), proj) {
			continue
		}
		if q != "" {
			hay := strings.ToLower(s.Title + " " + s.Cwd + " " + s.Preview + " " + s.Engine + " " + s.SessionID)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		filtered = append(filtered, s)
	}
	total := len(filtered)
	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
	}
	return filtered, total
}

// Get finds a session by full ID ("engine:sid") or raw sessionId and returns its detail.
func (idx *Index) Get(id string, limit int) (SessionDetail, bool) {
	list, _ := idx.List(ListOptions{})
	for _, s := range list {
		if s.ID == id || s.SessionID == id {
			return ReadSessionDetail(s, limit), true
		}
	}
	return SessionDetail{}, false
}
