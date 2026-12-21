//go:build !windows

package core

import (
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

var (
	lastMemoryReclaimUnixNano atomic.Int64
	memCleanupMu              sync.Mutex
	memCleanupHooks           []func()
)

// RegisterMemoryCleanup registers a callback invoked before GC during ReclaimOSMemory to drop idle buffers.
func RegisterMemoryCleanup(fn func()) {
	if fn == nil {
		return
	}
	memCleanupMu.Lock()
	memCleanupHooks = append(memCleanupHooks, fn)
	memCleanupMu.Unlock()
}

// ConfigureMemoryProfile tunes Go's runtime/GC for minimal committed and resident footprint
// unless explicitly overridden by environment variables.
func ConfigureMemoryProfile() {
	if os.Getenv("GOMAXPROCS") == "" && runtime.GOMAXPROCS(0) > 2 {
		runtime.GOMAXPROCS(2)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(20)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(4 << 20)
	}
}

// ReclaimOSMemory returns idle Go heap spans to the OS.
func ReclaimOSMemory() {
	now := time.Now().UnixNano()
	prev := lastMemoryReclaimUnixNano.Load()
	if prev > 0 && now-prev < int64(2*time.Second) {
		return
	}
	if !lastMemoryReclaimUnixNano.CompareAndSwap(prev, now) {
		return
	}
	memCleanupMu.Lock()
	hooks := append([]func(){}, memCleanupHooks...)
	memCleanupMu.Unlock()
	for _, fn := range hooks {
		fn()
	}
	runtime.GC()
	debug.FreeOSMemory()
}
