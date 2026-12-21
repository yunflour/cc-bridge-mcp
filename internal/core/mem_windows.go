//go:build windows

package core

import (
	"crypto/fips140"
	"encoding/binary"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	memKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcess        = memKernel32.NewProc("GetCurrentProcess")
	procGetModuleHandleW         = memKernel32.NewProc("GetModuleHandleW")
	procVirtualProtect           = memKernel32.NewProc("VirtualProtect")
	procSetProcessWorkingSetSize = memKernel32.NewProc("SetProcessWorkingSetSize")
	procK32EmptyWorkingSet       = memKernel32.NewProc("K32EmptyWorkingSet")
	releaseFIPSScratchOnce       sync.Once
	lastMemoryReclaimUnixNano    atomic.Int64
	memCleanupMu                 sync.Mutex
	memCleanupHooks              []func()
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
// unless explicitly overridden by environment variables, and releases unused PE CoW commit pages.
func ConfigureMemoryProfile() {
	releaseFIPSScratchOnce.Do(func() {
		if fips140.Enabled() || (len(os.Args) > 0 && strings.HasSuffix(strings.ToLower(os.Args[0]), ".test.exe")) {
			return
		}
		modBase, _, _ := procGetModuleHandleW.Call(0)
		if modBase == 0 {
			return
		}
		// HMODULE points to the OS-mapped PE header (non-Go memory); slice the first 4 KiB page safely.
		hdr := unsafe.Slice(*(**byte)(unsafe.Pointer(&modBase)), 4096)
		if hdr[0] != 'M' || hdr[1] != 'Z' {
			return
		}
		peOff := int(binary.LittleEndian.Uint32(hdr[0x3C:0x40]))
		if peOff <= 0 || peOff+24 > len(hdr) {
			return
		}
		if binary.LittleEndian.Uint32(hdr[peOff:peOff+4]) != 0x00004550 {
			return
		}
		numSections := int(binary.LittleEndian.Uint16(hdr[peOff+6 : peOff+8]))
		optHdrSize := int(binary.LittleEndian.Uint16(hdr[peOff+20 : peOff+22]))
		secBase := peOff + 24 + optHdrSize
		if numSections <= 0 || numSections > 64 || optHdrSize < 96 || secBase+numSections*40 > len(hdr) {
			return
		}
		const (
			fipsScratchBytes = uintptr(32 << 20) // Go 1.26 crypto/internal/fips140/drbg.memory (last symbol in .noptrbss)
			pageSize         = uintptr(4096)
		)
		for i := 0; i < numSections; i++ {
			sec := hdr[secBase+i*40 : secBase+(i+1)*40]
			if string(sec[0:6]) != ".data\x00" {
				continue
			}
			vSize := binary.LittleEndian.Uint32(sec[8:12])
			vAddr := binary.LittleEndian.Uint32(sec[12:16])
			rawSize := binary.LittleEndian.Uint32(sec[16:20])
			chars := binary.LittleEndian.Uint32(sec[36:40])
			if (chars&0x80000000) == 0 || vSize <= rawSize {
				break
			}
			bssBytes := uintptr(vSize - rawSize)
			if bssBytes < fipsScratchBytes || bssBytes >= fipsScratchBytes+(2<<20) {
				break
			}
			rawEnd := modBase + uintptr(vAddr) + uintptr(vSize)
			rawStart := rawEnd - fipsScratchBytes
			start := (rawStart + pageSize - 1) &^ (pageSize - 1)
			end := rawEnd &^ (pageSize - 1)
			if start > modBase+uintptr(vAddr)+uintptr(rawSize) && end > start {
				var oldProt uint32
				_, _, _ = procVirtualProtect.Call(start, end-start, 0x02 /* PAGE_READONLY */, uintptr(unsafe.Pointer(&oldProt)))
			}
			break
		}
	})
	if os.Getenv("GOMAXPROCS") == "" && runtime.GOMAXPROCS(0) > 2 {
		runtime.GOMAXPROCS(2)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(20)
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(4 << 20) // 4 MiB soft target (never hard-fails larger bursts)
	}
}

// ReclaimOSMemory returns idle Go heap spans to the OS and trims cold PE/DLL pages from the Windows working set.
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
	hProc, _, _ := procGetCurrentProcess.Call()
	if hProc != 0 {
		if procK32EmptyWorkingSet.Find() == nil {
			_, _, _ = procK32EmptyWorkingSet.Call(hProc)
		} else if procSetProcessWorkingSetSize.Find() == nil {
			minusOne := ^uintptr(0)
			_, _, _ = procSetProcessWorkingSetSize.Call(hProc, minusOne, minusOne)
		}
	}
}
