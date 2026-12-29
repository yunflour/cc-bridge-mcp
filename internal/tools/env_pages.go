package tools

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/x500x/local-mcp-go/internal/core"
)

// 分页发生在脱敏之后：既不缓存未脱敏的正文，也不把敏感值切开后再脱敏。
const (
	envPageTTL      = 5 * time.Minute
	envCacheBytes   = 16 << 20
	envCacheEntries = 16
)

type envSnapshot struct {
	id        string
	owner     [32]byte
	created   time.Time
	text      string
	rulesHash *string
	next      int // 只接受已交付过的偏移量，不能直接跳到最后一页确认同步。
}

type envPageCache struct {
	mu      sync.Mutex
	entries []*envSnapshot
}

func (r *Registry) envOwner(s core.ConfigState, auth core.AuthContext, args map[string]any) [32]byte {
	// 除游标外，调用身份、工作区、选项和隐私策略均须匹配。
	options := make(map[string]any, len(args))
	for k, v := range args {
		if k != "cursor" {
			options[k] = v
		}
	}
	data, _ := json.Marshal([]any{auth, sha256.Sum256([]byte(auth.Token)), core.PrimaryWorkspaceRoot(s), s.AllowedRoots, options, r.masking.Settings()})
	return sha256.Sum256(data)
}

func (c *envPageCache) start(owner [32]byte, res core.ToolResult) core.ToolResult {
	text := res.Content[0].Text
	if len(text) > envCacheBytes {
		return core.ErrorResult(fmt.Errorf("claude_env snapshot exceeds %d bytes; reduce scope or exclude prompts", envCacheBytes))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := &envSnapshot{id: rand.Text(), owner: owner, created: time.Now(), text: text, rulesHash: res.DeliveredRulesHash}
	total := len(text)
	for _, e := range c.entries {
		total += len(e.text)
	}
	for len(c.entries) > 0 && (len(c.entries) >= envCacheEntries || total > envCacheBytes || time.Since(c.entries[0].created) >= envPageTTL) {
		total -= len(c.entries[0].text)
		c.entries[0] = nil
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, snap)
	return snap.page(0)
}

func (c *envPageCache) resume(owner [32]byte, cursor string) core.ToolResult {
	id, raw, ok := strings.Cut(cursor, ":")
	offset, err := strconv.Atoi(raw)
	if ok && err == nil && offset > 0 {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, snap := range c.entries {
			if snap.id == id && snap.owner == owner && time.Since(snap.created) < envPageTTL && offset <= snap.next && offset < len(snap.text) && utf8.RuneStart(snap.text[offset]) {
				return snap.page(offset)
			}
		}
	}
	return core.ErrorResult(fmt.Errorf("invalid, expired or mismatched claude_env cursor; restart without cursor"))
}

func (s *envSnapshot) page(offset int) core.ToolResult {
	remaining := s.text[offset:]
	for budget := min(42000, len(remaining)); ; budget = budget * 4 / 5 {
		chunk, more := core.TruncateUTF8Bytes(remaining, budget)
		next := offset + len(chunk)
		cursor := ""
		if more {
			cursor = s.id + ":" + strconv.Itoa(next)
		}
		res := core.JSONResult(map[string]any{
			"ok": true, "paginated": true, "snapshotId": s.id,
			"budgetExceeded": len(s.text) > claudeEnvPageBytes, "budgetMaxBytes": claudeEnvPageBytes,
			"totalBytes": len(s.text), "offset": offset, "chunkBytes": len(chunk),
			"hasMore": more, "nextCursor": cursor, "chunk": chunk,
			"hint": "Repeat claude_env with identical options and cursor=nextCursor until hasMore=false. Concatenate chunks in order. Restart without cursor if the snapshot expires.",
		})
		if res.IsError {
			return res
		}
		if len(res.Content[0].Text) <= claudeEnvPageBytes {
			s.next = max(s.next, next)
			if !more {
				res.DeliveredRulesHash = s.rulesHash
			}
			return res
		}
	}
}
