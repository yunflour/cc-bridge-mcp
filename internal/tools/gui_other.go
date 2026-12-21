//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

func runCmdTimeout(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func runCmdWithStdin(timeout time.Duration, stdin string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func darwinKeyCode(k string) (int, bool) {
	codes := map[string]int{
		"ENTER": 36, "RETURN": 36, "TAB": 48, "SPACE": 49,
		"BACKSPACE": 51, "DELETE": 117, "DEL": 117, "ESC": 53, "ESCAPE": 53,
		"LEFT": 123, "RIGHT": 124, "DOWN": 125, "UP": 126,
		"HOME": 115, "END": 119, "PGUP": 116, "PGDN": 121,
		"F1": 122, "F2": 120, "F3": 99, "F4": 118, "F5": 96, "F6": 97,
		"F7": 98, "F8": 100, "F9": 101, "F10": 109, "F11": 103, "F12": 111,
	}
	c, ok := codes[strings.ToUpper(strings.TrimSpace(k))]
	return c, ok
}

func linuxKeyName(k string) string {
	m := map[string]string{
		"CTRL": "ctrl", "CONTROL": "ctrl", "ALT": "alt", "OPTION": "alt",
		"SHIFT": "shift", "WIN": "super", "META": "super", "CMD": "super", "COMMAND": "super",
		"ENTER": "Return", "RETURN": "Return", "TAB": "Tab", "SPACE": "space",
		"BACKSPACE": "BackSpace", "DELETE": "Delete", "DEL": "Delete",
		"ESC": "Escape", "ESCAPE": "Escape",
		"UP": "Up", "DOWN": "Down", "LEFT": "Left", "RIGHT": "Right",
		"HOME": "Home", "END": "End", "PGUP": "Prior", "PGDN": "Next",
	}
	up := strings.ToUpper(strings.TrimSpace(k))
	if v, ok := m[up]; ok {
		return v
	}
	if strings.HasPrefix(up, "F") && len(up) <= 3 {
		return up
	}
	return strings.ToLower(strings.TrimSpace(k))
}

func buildWindowsGuiTools(cfg *core.RuntimeConfig, auth *core.AuthService) []ToolDef {
	return []ToolDef{
		{
			Name:        "get_cursor_position",
			Description: "Get current cursor screen coordinates (cross-platform: Windows, macOS, Linux).",
			ReadOnly:    true,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Handler: func(_ map[string]any, _ core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI tools are disabled (ALLOW_GUI=0)"))
				}
				switch runtime.GOOS {
				case "darwin":
					jxa := `ObjC.import('CoreGraphics'); var e = $.CGEventCreate(null); var p = $.CGEventGetLocation(e); JSON.stringify({ok:true, x:Math.round(p.x), y:Math.round(p.y)});`
					out, err := runCmdTimeout(8*time.Second, "osascript", "-l", "JavaScript", "-e", jxa)
					if err != nil {
						return core.ErrorResult(err)
					}
					var parsed map[string]any
					if json.Unmarshal([]byte(out), &parsed) == nil {
						return core.JSONResult(parsed)
					}
					return core.ErrorResult(fmt.Errorf("unexpected cursor output: %s", out))
				case "linux":
					out, err := runCmdTimeout(5*time.Second, "xdotool", "getmouselocation", "--shell")
					if err != nil {
						return core.ErrorResult(fmt.Errorf("xdotool required on Linux for get_cursor_position: %w", err))
					}
					var x, y int
					for _, line := range strings.Split(out, "\n") {
						if strings.HasPrefix(line, "X=") {
							x, _ = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(line), "X="))
						} else if strings.HasPrefix(line, "Y=") {
							y, _ = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(line), "Y="))
						}
					}
					return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y})
				default:
					return core.ErrorResult(fmt.Errorf("get_cursor_position is not supported on %s", runtime.GOOS))
				}
			},
		},
		{
			Name:        "move_mouse",
			Description: "Move cursor to screen coordinates (x, y) (cross-platform: Windows, macOS, Linux).",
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
				switch runtime.GOOS {
				case "darwin":
					jxa := fmt.Sprintf(`ObjC.import('CoreGraphics'); var pt = $.CGPointMake(%d, %d); var ev = $.CGEventCreateMouseEvent(null, $.kCGEventMouseMoved, pt, $.kCGMouseButtonLeft); $.CGEventPost($.kCGHIDEventTap, ev); "ok";`, x, y)
					if _, err := runCmdTimeout(8*time.Second, "osascript", "-l", "JavaScript", "-e", jxa); err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y})
				case "linux":
					if _, err := exec.LookPath("xdotool"); err == nil {
						if _, err := runCmdTimeout(5*time.Second, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y)); err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y})
					}
					if _, err := exec.LookPath("ydotool"); err == nil {
						if _, err := runCmdTimeout(5*time.Second, "ydotool", "mousemove", "--absolute", "-x", strconv.Itoa(x), "-y", strconv.Itoa(y)); err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y})
					}
					return core.ErrorResult(fmt.Errorf("xdotool or ydotool is required on Linux for move_mouse"))
				default:
					return core.ErrorResult(fmt.Errorf("move_mouse is not supported on %s", runtime.GOOS))
				}
			},
		},
		{
			Name:        "mouse_click",
			Description: "Click screen coordinates (x, y) (cross-platform: Windows, macOS, Linux).",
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
				btn := strings.ToLower(strArg(args, "button"))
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
				switch runtime.GOOS {
				case "darwin":
					downEv, upEv, cgBtn := "kCGEventLeftMouseDown", "kCGEventLeftMouseUp", "kCGMouseButtonLeft"
					if btn == "right" {
						downEv, upEv, cgBtn = "kCGEventRightMouseDown", "kCGEventRightMouseUp", "kCGMouseButtonRight"
					} else if btn == "middle" {
						downEv, upEv, cgBtn = "kCGEventOtherMouseDown", "kCGEventOtherMouseUp", "kCGMouseButtonCenter"
					}
					jxa := fmt.Sprintf(`ObjC.import('CoreGraphics'); var pt = $.CGPointMake(%d, %d); for (var i = 1; i <= %d; i++) { var d = $.CGEventCreateMouseEvent(null, $.%s, pt, $.%s); $.CGEventSetIntegerValueField(d, $.kCGMouseEventClickState, i); $.CGEventPost($.kCGHIDEventTap, d); var u = $.CGEventCreateMouseEvent(null, $.%s, pt, $.%s); $.CGEventSetIntegerValueField(u, $.kCGMouseEventClickState, i); $.CGEventPost($.kCGHIDEventTap, u); } "ok";`,
						x, y, clicks, downEv, cgBtn, upEv, cgBtn)
					if _, err := runCmdTimeout(8*time.Second, "osascript", "-l", "JavaScript", "-e", jxa); err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y, "button": btn, "clicks": clicks})
				case "linux":
					btnNum := "1"
					if btn == "middle" {
						btnNum = "2"
					} else if btn == "right" {
						btnNum = "3"
					}
					if _, err := exec.LookPath("xdotool"); err == nil {
						if _, err := runCmdTimeout(5*time.Second, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y), "click", "--repeat", strconv.Itoa(clicks), btnNum); err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(map[string]any{"ok": true, "x": x, "y": y, "button": btn, "clicks": clicks})
					}
					return core.ErrorResult(fmt.Errorf("xdotool is required on Linux for mouse_click"))
				default:
					return core.ErrorResult(fmt.Errorf("mouse_click is not supported on %s", runtime.GOOS))
				}
			},
		},
		{
			Name:        "press_keys",
			Description: "Send key chord to active window (cross-platform: Windows, macOS, Linux).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"keys"},
				"properties": map[string]any{
					"keys":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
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
					return core.ErrorResult(fmt.Errorf("keys must be non-empty"))
				}
				switch runtime.GOOS {
				case "darwin":
					var mods []string
					var primary string
					for _, k := range keys {
						switch strings.ToUpper(strings.TrimSpace(k)) {
						case "CTRL", "CONTROL":
							mods = append(mods, "control down")
						case "CMD", "COMMAND", "META", "WIN":
							mods = append(mods, "command down")
						case "ALT", "OPTION":
							mods = append(mods, "option down")
						case "SHIFT":
							mods = append(mods, "shift down")
						default:
							primary = strings.TrimSpace(k)
						}
					}
					if primary == "" {
						return core.ErrorResult(fmt.Errorf("keys must include a non-modifier key"))
					}
					usingClause := ""
					if len(mods) > 0 {
						usingClause = " using {" + strings.Join(mods, ", ") + "}"
					}
					var script string
					if code, ok := darwinKeyCode(primary); ok {
						script = fmt.Sprintf(`tell application "System Events" to key code %d%s`, code, usingClause)
					} else {
						esc := strings.ReplaceAll(strings.ToLower(primary), `"`, `\"`)
						script = fmt.Sprintf(`tell application "System Events" to keystroke "%s"%s`, esc, usingClause)
					}
					if _, err := runCmdTimeout(8*time.Second, "osascript", "-e", script); err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "keys": keys})
				case "linux":
					mapped := make([]string, 0, len(keys))
					for _, k := range keys {
						mapped = append(mapped, linuxKeyName(k))
					}
					chord := strings.Join(mapped, "+")
					if _, err := runCmdTimeout(5*time.Second, "xdotool", "key", "--clearmodifiers", chord); err != nil {
						return core.ErrorResult(fmt.Errorf("xdotool required on Linux for press_keys: %w", err))
					}
					return core.JSONResult(map[string]any{"ok": true, "keys": keys})
				default:
					return core.ErrorResult(fmt.Errorf("press_keys is not supported on %s", runtime.GOOS))
				}
			},
		},
		{
			Name:        "type_text",
			Description: "Type or paste UTF-8 text into active app (cross-platform: Windows, macOS, Linux).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"text"},
				"properties": map[string]any{
					"text":        map[string]any{"type": "string"},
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
				text := strArg(args, "text")
				switch runtime.GOOS {
				case "darwin":
					if _, err := runCmdWithStdin(5*time.Second, text, "pbcopy"); err != nil {
						return core.ErrorResult(err)
					}
					if _, err := runCmdTimeout(5*time.Second, "osascript", "-e", `tell application "System Events" to keystroke "v" using {command down}`); err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "length": len(text)})
				case "linux":
					if _, err := runCmdTimeout(8*time.Second, "xdotool", "type", "--clearmodifiers", "--delay", "12", "--", text); err != nil {
						return core.ErrorResult(fmt.Errorf("xdotool required on Linux for type_text: %w", err))
					}
					return core.JSONResult(map[string]any{"ok": true, "length": len(text)})
				default:
					return core.ErrorResult(fmt.Errorf("type_text is not supported on %s", runtime.GOOS))
				}
			},
		},
	}
}
