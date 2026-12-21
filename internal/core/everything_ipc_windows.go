//go:build windows

package core

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	everythingIPCWndClass      = "EVERYTHING_TASKBAR_NOTIFICATION"
	everythingCopyDataQuery2W  = 18
	everythingIPCQuery2ReplyID = 0x4C4D4350 // "LMCP"
	everythingRequestFileName  = 0x00000001
	everythingRequestPath      = 0x00000002
	wmCopyData                 = 0x004A
	wmDestroy                  = 0x0002
	smtoAbortIfHung            = 0x0002
	hwndMessage                = ^uintptr(2) // HWND_MESSAGE = (HWND)-3
)

type copyDataStruct struct {
	dwData uintptr
	cbData uint32
	lpData uintptr
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ x, y int32 }
}

var (
	evUser32               = syscall.NewLazyDLL("user32.dll")
	evKernel32             = syscall.NewLazyDLL("kernel32.dll")
	evFindWindowW          = evUser32.NewProc("FindWindowW")
	evRegisterClassExW     = evUser32.NewProc("RegisterClassExW")
	evCreateWindowExW      = evUser32.NewProc("CreateWindowExW")
	evDestroyWindow        = evUser32.NewProc("DestroyWindow")
	evDefWindowProcW       = evUser32.NewProc("DefWindowProcW")
	evSendMessageTimeoutW  = evUser32.NewProc("SendMessageTimeoutW")
	evPeekMessageW         = evUser32.NewProc("PeekMessageW")
	evTranslateMessage     = evUser32.NewProc("TranslateMessage")
	evDispatchMessageW     = evUser32.NewProc("DispatchMessageW")
	evGetModuleHandleW     = evKernel32.NewProc("GetModuleHandleW")

	evIPCMu         sync.Mutex
	evClassOnce     sync.Once
	evClassNameUTF16 *uint16
	evReplyResults  []string
	evReplyReceived bool
)

func everythingWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	if msg == wmCopyData && lParam != 0 {
		cdsPtr := *(*unsafe.Pointer)(unsafe.Pointer(&lParam))
		cds := (*copyDataStruct)(cdsPtr)
		if cds.dwData == everythingIPCQuery2ReplyID && cds.lpData != 0 && cds.cbData >= 24 {
			lpData := cds.lpData
			dataPtr := *(*unsafe.Pointer)(unsafe.Pointer(&lpData))
			buf := unsafe.Slice((*byte)(dataPtr), int(cds.cbData))
			evReplyResults = parseEverythingList2(buf)
			evReplyReceived = true
			return 1
		}
	}
	ret, _, _ := evDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func readUTF16Z(buf []byte, off int) string {
	if off < 0 || off+2 > len(buf) {
		return ""
	}
	var u16 []uint16
	for i := off; i+2 <= len(buf); i += 2 {
		v := binary.LittleEndian.Uint16(buf[i : i+2])
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

func parseEverythingList2(buf []byte) []string {
	if len(buf) < 24 {
		return nil
	}
	// EVERYTHING_IPC_LIST2:
	// 0: totfolders (u32), 4: totfiles (u32), 8: totitems (u32),
	// 12: numitems (u32), 16: offset (u32), 20: request_flags (u32)
	// followed by numitems * EVERYTHING_IPC_ITEM2 (12 bytes each: flags, filename_offset, path_offset)
	numItems := int(binary.LittleEndian.Uint32(buf[12:16]))
	if numItems <= 0 {
		return nil
	}
	headerEnd := 24
	if headerEnd+numItems*12 > len(buf) {
		numItems = (len(buf) - headerEnd) / 12
	}
	out := make([]string, 0, numItems)
	for i := 0; i < numItems; i++ {
		itemOff := headerEnd + i*12
		fnOff := int(binary.LittleEndian.Uint32(buf[itemOff+4 : itemOff+8]))
		pathOff := int(binary.LittleEndian.Uint32(buf[itemOff+8 : itemOff+12]))
		name := readUTF16Z(buf, fnOff)
		dir := readUTF16Z(buf, pathOff)
		if dir != "" && name != "" {
			out = append(out, filepath.Clean(filepath.Join(dir, name)))
		} else if name != "" {
			out = append(out, filepath.Clean(name))
		}
	}
	return out
}

func queryEverythingNativeIPC(ctx context.Context, rootDir, query string, maxResults int) ([]string, bool) {
	clsPtr, _ := syscall.UTF16PtrFromString(everythingIPCWndClass)
	targetHwnd, _, _ := evFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), 0)
	if targetHwnd == 0 {
		return nil, false
	}

	evIPCMu.Lock()
	defer evIPCMu.Unlock()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := evGetModuleHandleW.Call(0)
	evClassOnce.Do(func() {
		evClassNameUTF16, _ = syscall.UTF16PtrFromString("LocalMCPGoEverythingIPC")
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   syscall.NewCallback(everythingWndProc),
			hInstance:     hInst,
			lpszClassName: evClassNameUTF16,
		}
		evRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})

	replyHwnd, _, _ := evCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(evClassNameUTF16)),
		0, 0, 0, 0, 0, 0,
		hwndMessage, 0, hInst, 0,
	)
	if replyHwnd == 0 {
		return nil, false
	}
	defer evDestroyWindow.Call(replyHwnd)

	searchStr := strings.TrimSpace(query)
	if rootDir != "" {
		// If rootDir already starts with "<" it is a pre-built multi-root Everything expression.
		var rootExpr string
		if strings.HasPrefix(rootDir, "<") && strings.HasSuffix(rootDir, ">") {
			rootExpr = rootDir
		} else {
			rootExpr = `"` + strings.TrimRight(rootDir, `\`) + `\"`
		}
		if searchStr != "" {
			searchStr = rootExpr + " " + searchStr
		} else {
			searchStr = rootExpr
		}
	}
	if maxResults <= 0 || maxResults > 2000 {
		maxResults = 500
	}

	// Build EVERYTHING_IPC_QUERY2W:
	// 0: reply_hwnd (u32), 4: reply_copydata_message (u32), 8: search_flags (u32),
	// 12: offset (u32), 16: max_results (u32), 20: request_flags (u32), 24: sort_type (u32),
	// 28: UTF-16LE null-terminated search string
	u16 := utf16.Encode([]rune(searchStr + "\x00"))
	payload := make([]byte, 28+len(u16)*2)
	binary.LittleEndian.PutUint32(payload[0:4], uint32(replyHwnd))
	binary.LittleEndian.PutUint32(payload[4:8], everythingIPCQuery2ReplyID)
	binary.LittleEndian.PutUint32(payload[8:12], 0)
	binary.LittleEndian.PutUint32(payload[12:16], 0)
	binary.LittleEndian.PutUint32(payload[16:20], uint32(maxResults))
	binary.LittleEndian.PutUint32(payload[20:24], everythingRequestFileName|everythingRequestPath)
	binary.LittleEndian.PutUint32(payload[24:28], 1) // sort name asc
	for i, c := range u16 {
		binary.LittleEndian.PutUint16(payload[28+i*2:30+i*2], c)
	}

	cds := copyDataStruct{
		dwData: everythingCopyDataQuery2W,
		cbData: uint32(len(payload)),
		lpData: uintptr(unsafe.Pointer(&payload[0])),
	}

	evReplyResults = nil
	evReplyReceived = false

	var sendRes uintptr
	ok, _, _ := evSendMessageTimeoutW.Call(
		targetHwnd,
		wmCopyData,
		replyHwnd,
		uintptr(unsafe.Pointer(&cds)),
		smtoAbortIfHung,
		1500,
		uintptr(unsafe.Pointer(&sendRes)),
	)
	if ok == 0 {
		return nil, false
	}

	deadline := time.Now().Add(1500 * time.Millisecond)
	var m winMsg
	for !evReplyReceived && time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		hasMsg, _, _ := evPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), replyHwnd, 0, 0, 1)
		if hasMsg != 0 {
			evTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			evDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		} else {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !evReplyReceived {
		return nil, false
	}
	res := append([]string(nil), evReplyResults...)
	return res, true
}

// QueryEverythingMultiRoot runs a single Everything query across multiple root directories
// using Everything's `<"root1\"|"root2\">` OR-group syntax.
func QueryEverythingMultiRoot(ctx context.Context, roots []string, query string, maxResults int) ([]string, bool) {
	cleaned := make([]string, 0, len(roots))
	for _, r := range roots {
		r = strings.TrimSpace(StripWindowsVerbatimPrefix(r))
		if r == "" {
			continue
		}
		cleaned = append(cleaned, `"`+strings.TrimRight(r, `\`)+`\"`)
	}
	if len(cleaned) == 0 {
		return QueryEverything(ctx, "", query, maxResults)
	}
	if len(cleaned) == 1 {
		return QueryEverything(ctx, strings.TrimSpace(StripWindowsVerbatimPrefix(roots[0])), query, maxResults)
	}
	rootExpr := "<" + strings.Join(cleaned, "|") + ">"
	if res, ok := queryEverythingNativeIPC(ctx, rootExpr, query, maxResults); ok {
		return res, true
	}
	return nil, false
}

// QueryEverything searches via native Windows Everything WM_COPYDATA IPC first,
// falling back to es.exe CLI if available.
func QueryEverything(ctx context.Context, rootDir, query string, maxResults int) ([]string, bool) {
	if res, ok := queryEverythingNativeIPC(ctx, rootDir, query, maxResults); ok {
		return res, true
	}

	esPath, err := exec.LookPath("es.exe")
	if err != nil {
		for _, cand := range []string{
			`C:\Program Files\Everything\es.exe`,
			`C:\Program Files (x86)\Everything\es.exe`,
		} {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				esPath = cand
				break
			}
		}
	}
	if esPath == "" {
		return nil, false
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := []string{"-n", "500"}
	if rootDir != "" {
		args = append(args, "-path", rootDir)
	}
	if query != "" {
		args = append(args, query)
	}
	cmd := HideWindow(exec.CommandContext(tctx, esPath, args...))
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	res := make([]string, 0, len(lines))
	for _, line := range lines {
		p := strings.TrimSpace(line)
		if p != "" {
			res = append(res, filepath.Clean(p))
			if maxResults > 0 && len(res) >= maxResults {
				break
			}
		}
	}
	return res, true
}
