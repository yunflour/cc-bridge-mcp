package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// AuditEvent records one MCP tool invocation or system audit event.
type AuditEvent struct {
	Time       string `json:"time"`
	Tool       string `json:"tool"`
	OK         bool   `json:"ok"`
	AuthKind   string `json:"authKind"`
	DurationMs int64  `json:"durationMs"`
	Caller     string `json:"caller,omitempty"`
}

// AuditStats summarizes aggregate tool invocation statistics.
type AuditStats struct {
	TotalCalls  int            `json:"totalCalls"`
	OKCalls     int            `json:"okCalls"`
	FailedCalls int            `json:"failedCalls"`
	ByTool      map[string]int `json:"byTool"`
}

// AuditLogger writes bounded JSONL audit logs and streams live SSE events.
type AuditLogger struct {
	auditDir string
	maxRing  int

	mu          sync.RWMutex
	ring        []AuditEvent
	stats       AuditStats
	subscribers map[chan []byte]struct{}
}

// NewAuditLogger initializes an AuditLogger writing to auditDir.
func NewAuditLogger(auditDir string) *AuditLogger {
	_ = os.MkdirAll(auditDir, 0o700)
	return &AuditLogger{
		auditDir: auditDir,
		maxRing:  200,
		ring:     make([]AuditEvent, 0, 16),
		stats: AuditStats{
			ByTool: make(map[string]int),
		},
		subscribers: make(map[chan []byte]struct{}),
	}
}

// Record stores an audit event in memory, appends to the daily JSONL log, and notifies SSE subscribers.
func (a *AuditLogger) Record(ev AuditEvent) {
	if ev.Time == "" {
		ev.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return
	}

	a.mu.Lock()
	if len(a.ring) >= a.maxRing {
		copy(a.ring, a.ring[1:])
		a.ring[len(a.ring)-1] = ev
	} else {
		a.ring = append(a.ring, ev)
	}
	a.stats.TotalCalls++
	if ev.OK {
		a.stats.OKCalls++
	} else {
		a.stats.FailedCalls++
	}
	if ev.Tool != "" {
		a.stats.ByTool[ev.Tool]++
	}
	subs := make([]chan []byte, 0, len(a.subscribers))
	for ch := range a.subscribers {
		subs = append(subs, ch)
	}
	a.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- line:
		default:
		}
	}

	if a.auditDir != "" {
		logFile := filepath.Join(a.auditDir, "audit-"+time.Now().Format("2006-01-02")+".jsonl")
		if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
}

// Recent returns up to limit most recent audit events (newest last).
func (a *AuditLogger) Recent(limit int) []AuditEvent {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if limit <= 0 || limit > len(a.ring) {
		limit = len(a.ring)
	}
	start := len(a.ring) - limit
	out := make([]AuditEvent, limit)
	copy(out, a.ring[start:])
	return out
}

// Stats returns a snapshot of aggregate call statistics.
func (a *AuditLogger) Stats() AuditStats {
	a.mu.RLock()
	defer a.mu.RUnlock()
	byTool := make(map[string]int, len(a.stats.ByTool))
	for k, v := range a.stats.ByTool {
		byTool[k] = v
	}
	return AuditStats{
		TotalCalls:  a.stats.TotalCalls,
		OKCalls:     a.stats.OKCalls,
		FailedCalls: a.stats.FailedCalls,
		ByTool:      byTool,
	}
}

// Subscribe registers a live SSE subscriber channel.
func (a *AuditLogger) Subscribe() chan []byte {
	ch := make(chan []byte, 64)
	a.mu.Lock()
	a.subscribers[ch] = struct{}{}
	a.mu.Unlock()
	return ch
}

// Unsubscribe removes a live SSE subscriber channel.
func (a *AuditLogger) Unsubscribe(ch chan []byte) {
	a.mu.Lock()
	delete(a.subscribers, ch)
	a.mu.Unlock()
}
