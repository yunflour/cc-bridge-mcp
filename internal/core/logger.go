package core

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RuntimeLogEntry represents one timestamped runtime log line stored in the in-memory ring buffer.
type RuntimeLogEntry struct {
	Time      string `json:"time"`
	Level     string `json:"level"`
	Component string `json:"component"`
	Message   string `json:"message"`
}

const runtimeLogRingCapacity = 500

var (
	debugModeEnabled atomic.Bool

	runtimeLogMu  sync.Mutex
	runtimeLogBuf []RuntimeLogEntry

	runtimeLogStdout io.Writer = os.Stdout
	runtimeLogStderr io.Writer = os.Stderr

	secretKeyParamRe  = regexp.MustCompile(`(?i)([?&](?:secret-key|secret_key|token|auth|api_key)=)([^\s&"'<>]+)`)
	tunnelTokenFlagRe = regexp.MustCompile(`(?i)(--token(?:=|\s+)|TUNNEL_TOKEN=)([^\s"'<>]+)`)
	bearerTokenRe     = regexp.MustCompile(`(?i)(Bearer\s+)([A-Za-z0-9._~+/=-]{8,})`)
	jwtLikeTokenRe    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{20,}(?:\.[A-Za-z0-9_-]+)*=*\b`)
)

// SetDebugMode enables or disables verbose runtime debug logging immediately.
func SetDebugMode(enabled bool) {
	debugModeEnabled.Store(enabled)
}

// IsDebugMode reports whether verbose runtime debug logging is currently enabled.
func IsDebugMode() bool {
	return debugModeEnabled.Load()
}

// RedactSensitiveLog scrubs secrets (secret-key query params, tunnel tokens,
// Bearer tokens, JWT/Cloudflare tokens, and proxy credentials) before storing
// or displaying diagnostic logs.
func RedactSensitiveLog(s string) string {
	if s == "" {
		return ""
	}
	out := RedactProxyURL(s)
	out = secretKeyParamRe.ReplaceAllString(out, "${1}***")
	out = tunnelTokenFlagRe.ReplaceAllString(out, "${1}***")
	out = bearerTokenRe.ReplaceAllString(out, "${1}***")
	out = jwtLikeTokenRe.ReplaceAllString(out, "eyJ***")
	return out
}

func appendRuntimeLog(level, component, msg string, toStderr bool) {
	cleanMsg := RedactSensitiveLog(strings.TrimSpace(msg))
	if cleanMsg == "" {
		return
	}
	now := time.Now()
	entry := RuntimeLogEntry{
		Time:      now.UTC().Format(time.RFC3339),
		Level:     level,
		Component: component,
		Message:   cleanMsg,
	}

	runtimeLogMu.Lock()
	runtimeLogBuf = append(runtimeLogBuf, entry)
	if len(runtimeLogBuf) > runtimeLogRingCapacity {
		runtimeLogBuf = append([]RuntimeLogEntry(nil), runtimeLogBuf[len(runtimeLogBuf)-runtimeLogRingCapacity:]...)
	}
	w := runtimeLogStdout
	if toStderr {
		w = runtimeLogStderr
	}
	runtimeLogMu.Unlock()

	if w != nil {
		_, _ = fmt.Fprintf(w, "%s [%s] [%s] %s\n", now.Format("2006-01-02 15:04:05"), level, component, cleanMsg)
	}
}

// LogInfo emits an informational runtime event to stdout (captured by systemd/journalctl)
// and appends a redacted copy to the in-memory diagnostic ring buffer.
func LogInfo(component, format string, args ...any) {
	appendRuntimeLog("INFO", component, fmt.Sprintf(format, args...), false)
}

// LogWarn emits a warning runtime event to stderr and the diagnostic ring buffer.
func LogWarn(component, format string, args ...any) {
	appendRuntimeLog("WARN", component, fmt.Sprintf(format, args...), true)
}

// LogError emits an error runtime event to stderr and the diagnostic ring buffer.
func LogError(component, format string, args ...any) {
	appendRuntimeLog("ERROR", component, fmt.Sprintf(format, args...), true)
}

// LogDebug emits a verbose diagnostic event when debug mode is enabled.
func LogDebug(component, format string, args ...any) {
	if !debugModeEnabled.Load() {
		return
	}
	appendRuntimeLog("DEBUG", component, fmt.Sprintf(format, args...), true)
}

// RecentRuntimeLogs returns up to limit most recent runtime log entries in chronological order.
func RecentRuntimeLogs(limit int) []RuntimeLogEntry {
	runtimeLogMu.Lock()
	defer runtimeLogMu.Unlock()
	if len(runtimeLogBuf) == 0 {
		return []RuntimeLogEntry{}
	}
	if limit <= 0 || limit >= len(runtimeLogBuf) {
		out := make([]RuntimeLogEntry, len(runtimeLogBuf))
		copy(out, runtimeLogBuf)
		return out
	}
	start := len(runtimeLogBuf) - limit
	out := make([]RuntimeLogEntry, limit)
	copy(out, runtimeLogBuf[start:])
	return out
}

// ClearRuntimeLogs empties the in-memory runtime log ring buffer.
func ClearRuntimeLogs() {
	runtimeLogMu.Lock()
	runtimeLogBuf = nil
	runtimeLogMu.Unlock()
}