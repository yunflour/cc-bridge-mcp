//go:build windows

package tools

import (
	"fmt"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/x500x/local-mcp-go/internal/core"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	winKernel32          = syscall.NewLazyDLL("kernel32.dll")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procSetCursorPos     = user32.NewProc("SetCursorPos")
	procMouseEvent       = user32.NewProc("mouse_event")
	procKeybdEvent       = user32.NewProc("keybd_event")
	procOpenClipboard    = user32.NewProc("OpenClipboard")
	procCloseClipboard   = user32.NewProc("CloseClipboard")
	procEmptyClipboard   = user32.NewProc("EmptyClipboard")
	procGetClipboardData = user32.NewProc("GetClipboardData")
	procSetClipboardData = user32.NewProc("SetClipboardData")
	procGlobalAlloc      = winKernel32.NewProc("GlobalAlloc")
	procGlobalFree       = winKernel32.NewProc("GlobalFree")
	procGlobalLock       = winKernel32.NewProc("GlobalLock")
	procGlobalUnlock     = winKernel32.NewProc("GlobalUnlock")
	procGlobalSize       = winKernel32.NewProc("GlobalSize")
	procRtlMoveMemory    = winKernel32.NewProc("RtlMoveMemory")
)

const (
	mouseEventLeftDown   = 0x0002
	mouseEventLeftUp     = 0x0004
	mouseEventRightDown  = 0x0008
	mouseEventRightUp    = 0x0010
	mouseEventMiddleDown = 0x0020
	mouseEventMiddleUp   = 0x0040
	keyEventKeyUp        = 0x0002
	cfUnicodeText        = 13
	gmemMoveable         = 0x0002
)

func openWinClipboard() error {
	var lastErr error
	for i := 0; i < 5; i++ {
		ret, _, err := procOpenClipboard.Call(0)
		if ret != 0 {
			return nil
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("OpenClipboard failed: %v", lastErr)
}

func getWinClipboardText() (string, bool) {
	if openWinClipboard() != nil {
		return "", false
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		return "", false
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return "", false
	}
	defer procGlobalUnlock.Call(h)
	sz, _, _ := procGlobalSize.Call(h)
	maxUnits := int(sz / 2)
	if maxUnits <= 0 {
		return "", true
	}
	u16 := make([]uint16, maxUnits)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u16[0])), ptr, uintptr(maxUnits*2))
	for i, c := range u16 {
		if c == 0 {
			u16 = u16[:i]
			break
		}
	}
	return string(utf16.Decode(u16)), true
}

func setWinClipboardText(text string) error {
	u16 := append(utf16.Encode([]rune(text)), 0)
	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(len(u16)*2))
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc failed: %v", err)
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("GlobalLock failed: %v", err)
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)*2))
	procGlobalUnlock.Call(hMem)

	if oerr := openWinClipboard(); oerr != nil {
		procGlobalFree.Call(hMem)
		return oerr
	}
	defer procCloseClipboard.Call()
	procEmptyClipboard.Call()
	ret, _, err := procSetClipboardData.Call(cfUnicodeText, hMem)
	if ret == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData failed: %v", err)
	}
	return nil
}

type winPoint struct {
	X int32
	Y int32
}

var vkMap = map[string]byte{
	"CTRL": 0x11, "CONTROL": 0x11, "ALT": 0x12, "SHIFT": 0x10, "WIN": 0x5B, "META": 0x5B,
	"ENTER": 0x0D, "RETURN": 0x0D, "TAB": 0x09, "ESC": 0x1B, "ESCAPE": 0x1B,
	"SPACE": 0x20, "BACKSPACE": 0x08, "DELETE": 0x2E, "DEL": 0x2E,
	"UP": 0x26, "DOWN": 0x28, "LEFT": 0x25, "RIGHT": 0x27,
	"HOME": 0x24, "END": 0x23, "PGUP": 0x21, "PGDN": 0x22,
	"F1": 0x70, "F2": 0x71, "F3": 0x72, "F4": 0x73, "F5": 0x74, "F6": 0x75,
	"F7": 0x76, "F8": 0x77, "F9": 0x78, "F10": 0x79, "F11": 0x7A, "F12": 0x7B,
}

func resolveVK(key string) (byte, bool) {
	k := strings.ToUpper(strings.TrimSpace(key))
	if vk, ok := vkMap[k]; ok {
		return vk, true
	}
	if len(k) == 1 {
		ch := k[0]
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			return ch, true
		}
	}
	return 0, false
}

func buildWindowsGuiTools(cfg *core.RuntimeConfig, auth *core.AuthService) []ToolDef {
	return []ToolDef{
		{
			Name:        "get_cursor_position",
			Description: "Get Windows cursor coordinates.",
			ReadOnly:    true,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ map[string]any, _ core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				var pt winPoint
				ret, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
				if ret == 0 {
					return core.ErrorResult(err)
				}
				return core.JSONResult(map[string]any{"ok": true, "x": pt.X, "y": pt.Y})
			},
		},
		{
			Name:        "move_mouse",
			Description: "Move Windows cursor to (x, y).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"x", "y"},
				"properties": map[string]any{
					"x":           map[string]any{"type": "integer"},
					"y":           map[string]any{"type": "integer"},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				x, y := intArg(args, "x", 0), intArg(args, "y", 0)
				_, _, _ = procSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y)))
				return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y})
			},
		},
		{
			Name:        "mouse_click",
			Description: "Click Windows screen coordinates (x, y).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"x", "y"},
				"properties": map[string]any{
					"x":           map[string]any{"type": "integer"},
					"y":           map[string]any{"type": "integer"},
					"button":      map[string]any{"type": "string", "enum": []string{"left", "right", "middle"}},
					"clicks":      map[string]any{"type": "integer", "minimum": 1, "maximum": 3},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				x, y := intArg(args, "x", 0), intArg(args, "y", 0)
				btn := strArg(args, "button")
				if btn == "" {
					btn = "left"
				}
				clicks := intArg(args, "clicks", 1)
				if clicks < 1 {
					clicks = 1
				}
				if clicks > 3 {
					clicks = 3
				}
				var down, up uintptr = mouseEventLeftDown, mouseEventLeftUp
				if btn == "right" {
					down, up = mouseEventRightDown, mouseEventRightUp
				} else if btn == "middle" {
					down, up = mouseEventMiddleDown, mouseEventMiddleUp
				}
				_, _, _ = procSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y)))
				for i := 0; i < clicks; i++ {
					_, _, _ = procMouseEvent.Call(down, 0, 0, 0, 0)
					time.Sleep(25 * time.Millisecond)
					_, _, _ = procMouseEvent.Call(up, 0, 0, 0, 0)
					if i+1 < clicks {
						time.Sleep(60 * time.Millisecond)
					}
				}
				return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y, "button": btn, "clicks": clicks})
			},
		},
		{
			Name:        "press_keys",
			Description: "Send key chord to active Windows window (such as ['CTRL','L']).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"keys"},
				"properties": map[string]any{
					"keys":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
					"holdMs":      map[string]any{"type": "integer", "minimum": 10, "maximum": 2000},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				keys := strSliceArg(args, "keys")
				if len(keys) == 0 {
					return core.ErrorResult(fmt.Errorf("keys array is required"))
				}
				vks := make([]byte, 0, len(keys))
				for _, k := range keys {
					vk, ok := resolveVK(k)
					if !ok {
						return core.ErrorResult(fmt.Errorf("unsupported key: %s", k))
					}
					vks = append(vks, vk)
				}
				hold := time.Duration(intArg(args, "holdMs", 40)) * time.Millisecond
				for _, vk := range vks {
					_, _, _ = procKeybdEvent.Call(uintptr(vk), 0, 0, 0)
				}
				time.Sleep(hold)
				for i := len(vks) - 1; i >= 0; i-- {
					_, _, _ = procKeybdEvent.Call(uintptr(vks[i]), 0, keyEventKeyUp, 0)
				}
				return core.JSONResult(map[string]any{"ok": true, "keys": keys})
			},
		},
		{
			Name:        "type_text",
			Description: "Paste UTF-8 text into active Windows app.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"text"},
				"properties": map[string]any{
					"text":             map[string]any{"type": "string"},
					"restoreClipboard": map[string]any{"type": "boolean"},
					"control_pin":      map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				text := strArg(args, "text")
				restore := boolArg(args, "restoreClipboard", false)
				var prevText string
				var hadPrevText bool
				if restore {
					prevText, hadPrevText = getWinClipboardText()
				}
				if err := setWinClipboardText(text); err != nil {
					return core.ErrorResult(err)
				}
				_, _, _ = procKeybdEvent.Call(0x11, 0, 0, 0)
				_, _, _ = procKeybdEvent.Call('V', 0, 0, 0)
				time.Sleep(30 * time.Millisecond)
				_, _, _ = procKeybdEvent.Call('V', 0, keyEventKeyUp, 0)
				_, _, _ = procKeybdEvent.Call(0x11, 0, keyEventKeyUp, 0)
				if restore {
					time.Sleep(80 * time.Millisecond)
					if hadPrevText {
						_ = setWinClipboardText(prevText)
					} else if openWinClipboard() == nil {
						procEmptyClipboard.Call()
						procCloseClipboard.Call()
					}
				}
				return core.JSONResult(map[string]any{"ok": true, "chars": len([]rune(text)), "restoredClipboard": restore})
			},
		},
	}
}
