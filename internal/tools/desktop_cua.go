package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

func psBase64Literal(s string) string {
	return "[System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String('" + base64.StdEncoding.EncodeToString([]byte(s)) + "'))"
}

const maxCuaDelayMs = 5000

var (
	qtOrCustomAppRe     = regexp.MustCompile(`(?i)^(weixin|wechat|qq|tim|telegram|feishu|lark|dingtalk|obsidian|clash[-_a-z0-9]*|qbittorrent|vlc|obs64|wireshark|virtualbox)(\.exe)?$`)
	largeWindowAppRe    = regexp.MustCompile(`(?i)^(chrome|msedge|brave|firefox|code|antigravity|cursor|gemini|localmcp|weixin|wechat|feishu|lark|dingtalk|obsidian|electron)(\.exe)?$`)
	geminiDesktopAppRe  = regexp.MustCompile(`(?i)^(google\s+)?gemini(\.exe|\.app)?$`)
	qtTreeMarkerRe      = regexp.MustCompile(`(?i)qt_scrollarea|qt_splithandle|qwidget|qmainwindow|qscrollarea|qt[56]qwindow|mmuirendersubwindow`)
	chromiumMarkerRe    = regexp.MustCompile(`(?i)chrome_widgetwin|chrome_renderwidgethost`)
	webContentControlRe = regexp.MustCompile(`(?i)document|edit|textarea|textbox`)
	popupMenuControlRe  = regexp.MustCompile(`(?i)^(controltype\.)?(menu|menuitem|popupmenu)$`)
)

const (
	geminiDesktopCuaHint  = "Google Gemini desktop app exposes no CLI/CDP prompt API; use desktop_inspect (mode:'find' with query or mode:'tree') to locate the prompt Edit box, call desktop_act set_value (LocalMCP auto-restores prior foreground focus unless LOCAL_MCP_CUA_RESTORE_FOCUS=0), then re-inspect and click the Send button."
	chromiumPopupMenuHint = "Chromium/Electron popup menu (Menu/MenuItem) detected; background synthetic clicks are often ignored by transient menus. Retry with focusFirst:true and foreground delivery (or coordinate click)."
)

var popupMenuState sync.Map // key: lowercase appName -> bool

func rememberWindowPopupState(appName string, open bool) {
	k := strings.ToLower(strings.TrimSpace(appName))
	if k == "" {
		return
	}
	if open {
		popupMenuState.Store(k, true)
	} else {
		popupMenuState.Delete(k)
	}
}

func isWindowPopupMenuRemembered(appName string) bool {
	k := strings.ToLower(strings.TrimSpace(appName))
	if k == "" {
		return false
	}
	v, ok := popupMenuState.Load(k)
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

// WindowCompatProfile summarizes detected UI framework & sizing characteristics
// for Qt/custom-rendered or large windows so callers can adjust interaction strategy.
type WindowCompatProfile struct {
	AppName            string `json:"appName,omitempty"`
	Framework          string `json:"framework"`
	QtOrCustomScroll   bool   `json:"qtOrCustomScroll"`
	LargeWindow        bool   `json:"largeWindow"`
	ChromiumAxAwakened bool   `json:"chromiumAxAwakened,omitempty"`
	PopupMenuActive    bool   `json:"popupMenuActive,omitempty"`
	PopupMenuHint      string `json:"popupMenuHint,omitempty"`
	GeminiDesktop      bool   `json:"geminiDesktop,omitempty"`
	GeminiCuaHint      string `json:"geminiCuaHint,omitempty"`
	Suggestion         string `json:"suggestion,omitempty"`
}

func isGeminiDesktopWindow(appName string) bool {
	return geminiDesktopAppRe.MatchString(strings.TrimSpace(appName))
}

func shouldAutoRestoreCuaFocus(explicit *bool, envVal string) bool {
	if explicit != nil {
		return *explicit
	}
	raw := strings.ToLower(strings.TrimSpace(envVal))
	if raw == "" {
		return true
	}
	return raw != "0" && raw != "false" && raw != "off" && raw != "no"
}

func isUninitializedChromiumShellSnapshot(res any, prof *WindowCompatProfile, maxDepth int) bool {
	if prof == nil || prof.Framework != "chromium_or_electron" || maxDepth <= 2 {
		return false
	}
	m, ok := res.(map[string]any)
	if !ok {
		return false
	}
	nodes, _ := m["nodes"].([]any)
	if len(nodes) == 0 || len(nodes) > 5 {
		return false
	}
	for _, n := range nodes {
		nm, _ := n.(map[string]any)
		ct, _ := nm["controlType"].(string)
		if webContentControlRe.MatchString(ct) {
			return false
		}
	}
	return true
}

func normalizeInspectMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "windows", "list_windows", "desktop_state", "get_desktop_state":
		return "windows"
	case "tree", "window_state", "get_window_state":
		return "tree"
	case "find":
		return "find"
	case "interactive", "elements", "buttons":
		return "interactive"
	default:
		return strings.TrimSpace(mode)
	}
}

func clampCuaDelayMs(ms int) int {
	if ms <= 0 {
		return 0
	}
	if ms > maxCuaDelayMs {
		return maxCuaDelayMs
	}
	return ms
}

func detectWindowProfile(appName, className string, nodes []any) *WindowCompatProfile {
	var b strings.Builder
	b.WriteString(className)
	limit := len(nodes)
	if limit > 60 {
		limit = 60
	}
	hasPopupMenu := false
	for i := 0; i < limit; i++ {
		if m, ok := nodes[i].(map[string]any); ok {
			if cn, _ := m["className"].(string); cn != "" {
				b.WriteByte(' ')
				b.WriteString(cn)
			}
			if aid, _ := m["automationId"].(string); aid != "" {
				b.WriteByte(' ')
				b.WriteString(aid)
			}
			if ct, _ := m["controlType"].(string); popupMenuControlRe.MatchString(strings.TrimSpace(ct)) {
				hasPopupMenu = true
			}
		}
	}
	blob := b.String()
	isQtTree := qtTreeMarkerRe.MatchString(blob)
	isChromium := chromiumMarkerRe.MatchString(blob)
	isQtApp := qtOrCustomAppRe.MatchString(strings.TrimSpace(appName))
	isGemini := isGeminiDesktopWindow(appName)
	large := len(nodes) >= 120 || largeWindowAppRe.MatchString(strings.TrimSpace(appName))

	framework := "native"
	if isQtTree || isQtApp {
		framework = "qt_or_custom"
	} else if isChromium || largeWindowAppRe.MatchString(strings.TrimSpace(appName)) {
		framework = "chromium_or_electron"
	}
	if framework == "chromium_or_electron" && len(nodes) > 0 {
		rememberWindowPopupState(appName, hasPopupMenu)
	}
	if framework == "native" && !large && !isGemini && !hasPopupMenu {
		return nil
	}
	suggestion := ""
	if hasPopupMenu && framework == "chromium_or_electron" {
		suggestion = chromiumPopupMenuHint
	} else if isQtTree || isQtApp {
		suggestion = "Qt/custom-rendered window detected; prefer focusFirst=true or coordinate click/keys if background UIA patterns do not respond."
	} else if large {
		suggestion = "Large window UI tree detected; prefer mode=find with query/controlType or smaller maxDepth."
	}
	prof := &WindowCompatProfile{
		AppName:          strings.TrimSpace(appName),
		Framework:        framework,
		QtOrCustomScroll: isQtTree || isQtApp,
		LargeWindow:      large,
		PopupMenuActive:  hasPopupMenu && framework == "chromium_or_electron",
		Suggestion:       suggestion,
	}
	if prof.PopupMenuActive {
		prof.PopupMenuHint = chromiumPopupMenuHint
	}
	if isGemini {
		prof.GeminiDesktop = true
		prof.GeminiCuaHint = geminiDesktopCuaHint
	}
	return prof
}

func attachCompatIfRelevant(res any, fallbackApp string, chromiumAxAwakened bool) any {
	m, ok := res.(map[string]any)
	if !ok {
		return res
	}
	appName := fallbackApp
	if p, _ := m["process"].(string); p != "" {
		appName = p
	}
	className, _ := m["className"].(string)
	nodes, _ := m["nodes"].([]any)
	prof := detectWindowProfile(appName, className, nodes)
	if prof == nil && chromiumAxAwakened {
		prof = &WindowCompatProfile{
			AppName:            strings.TrimSpace(appName),
			Framework:          "chromium_or_electron",
			ChromiumAxAwakened: true,
		}
	} else if prof != nil && chromiumAxAwakened {
		prof.ChromiumAxAwakened = true
	}
	if prof != nil {
		m["_localmcpCompat"] = prof
	}
	return m
}

func attachWindowsListCompat(res any) any {
	m, ok := res.(map[string]any)
	if !ok {
		return res
	}
	wins, _ := m["windows"].([]any)
	for _, w := range wins {
		wm, _ := w.(map[string]any)
		proc, _ := wm["process"].(string)
		if isGeminiDesktopWindow(proc) {
			m["_localmcpCompat"] = map[string]any{
				"geminiDesktopDetected": true,
				"geminiCuaHint":         geminiDesktopCuaHint,
			}
			break
		}
	}
	return m
}

func runWindowsPSJSON(ctx context.Context, script string) (any, error) {
	shell := "powershell.exe"
	if p, err := exec.LookPath("powershell.exe"); err == nil {
		shell = p
	}
	cmd := core.HideWindow(exec.CommandContext(ctx, shell, "-NoProfile", "-NonInteractive", "-STA", "-Command",
		"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; "+script))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return map[string]any{"ok": true}, nil
	}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		return parsed, nil
	}
	return map[string]any{"ok": true, "output": raw}, nil
}

func buildDesktopCuaTools(cfg *core.RuntimeConfig, auth *core.AuthService) []ToolDef {
	return []ToolDef{
		{
			Name:        "desktop_inspect",
			Description: "Inspect apps, windows, and accessibility UI trees in background without stealing focus.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":         map[string]any{"type": "string", "enum": []string{"windows", "tree", "find", "interactive"}},
					"app":          map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"hwnd":         map[string]any{"type": "integer"},
					"query":        map[string]any{"type": "string"},
					"controlType":  map[string]any{"type": "string"},
					"maxDepth":     map[string]any{"type": "integer", "minimum": 1, "maximum": 32},
					"maxNodes":     map[string]any{"type": "integer", "minimum": 10, "maximum": 500},
					"includeEmpty": map[string]any{"type": "boolean"},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI/CUA tools are disabled (ALLOW_GUI=0)"))
				}
				mode := normalizeInspectMode(strArg(args, "mode"))
				switch mode {
				case "windows", "tree", "find", "interactive":
				default:
					return core.ErrorResult(fmt.Errorf("unsupported desktop_inspect mode %q", mode))
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()

				if runtime.GOOS == "windows" {
					appExpr := psBase64Literal(strArg(args, "app"))
					titleExpr := psBase64Literal(strArg(args, "title"))
					queryExpr := psBase64Literal(strArg(args, "query"))
					ctrlExpr := psBase64Literal(strArg(args, "controlType"))
					hwndArg := intArg(args, "hwnd", 0)
					maxDepth := intArg(args, "maxDepth", 4)
					maxNodes := intArg(args, "maxNodes", 150)

					if mode == "windows" {
						script := fmt.Sprintf(`
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$appFilter = %s
$titleFilter = %s
$root = [System.Windows.Automation.AutomationElement]::RootElement
$wins = $root.FindAll([System.Windows.Automation.TreeScope]::Children, [System.Windows.Automation.Condition]::TrueCondition)
$list = @()
foreach ($w in $wins) {
  try {
    $c = $w.Current
    $proc = try { (Get-Process -Id $c.ProcessId -ErrorAction SilentlyContinue).ProcessName } catch { '' }
    if ($appFilter -ne '' -and $proc -notlike ('*' + $appFilter + '*')) { continue }
    if ($titleFilter -ne '' -and $c.Name -notlike ('*' + $titleFilter + '*')) { continue }
    $r = $c.BoundingRectangle
    $list += [pscustomobject]@{
      hwnd = [int64]$c.NativeWindowHandle
      pid = $c.ProcessId
      process = $proc
      title = $c.Name
      className = $c.ClassName
      isEnabled = $c.IsEnabled
      isOffscreen = $c.IsOffscreen
      bounds = @{ x=[int]$r.X; y=[int]$r.Y; width=[int]$r.Width; height=[int]$r.Height }
    }
  } catch {}
}
@{ ok=$true; mode='windows'; count=$list.Count; windows=$list } | ConvertTo-Json -Depth 5 -Compress
`, appExpr, titleExpr)
						res, err := runWindowsPSJSON(ctx, script)
						if err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(attachWindowsListCompat(res))
					}

					// tree or find mode using UIAutomationClient
					script := fmt.Sprintf(`
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$appFilter = %s
$titleFilter = %s
$root = [System.Windows.Automation.AutomationElement]::RootElement
$target = $null
if (%d -gt 0) {
  try { $target = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr]%d) } catch {}
}
if ($null -eq $target) {
  $wins = $root.FindAll([System.Windows.Automation.TreeScope]::Children, [System.Windows.Automation.Condition]::TrueCondition)
  foreach ($w in $wins) {
    try {
      $c = $w.Current
      $proc = try { (Get-Process -Id $c.ProcessId -ErrorAction SilentlyContinue).ProcessName } catch { '' }
      if (($appFilter -ne '' -and $proc -like ('*' + $appFilter + '*')) -or ($titleFilter -ne '' -and $c.Name -like ('*' + $titleFilter + '*'))) { $target = $w; break }
    } catch {}
  }
}
if ($null -eq $target) { @{ ok=$false; error='Target window not found' } | ConvertTo-Json -Compress; exit 0 }
$walker = [System.Windows.Automation.TreeWalker]::ControlViewWalker
$nodes = New-Object System.Collections.ArrayList
$maxNodes = %d
$maxDepth = %d
$q = (%s).ToLower()
$ctFilter = (%s).ToLower()
$isFind = ('%s' -eq 'find')
function Walk($el, $depth) {
  if ($nodes.Count -ge $maxNodes -or $depth -gt $maxDepth) { return }
  try {
    $c = $el.Current
    $ct = $c.ControlType.ProgrammaticName -replace '^ControlType\.',''
    $val = ''
    $vp = $null
    if ($el.TryGetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern, [ref]$vp)) { $val = $vp.Current.Value }
    $r = $c.BoundingRectangle
    $match = $true
    if ($isFind) {
      if ($q -ne '' -and -not (($c.Name -and $c.Name.ToLower().Contains($q)) -or ($c.AutomationId -and $c.AutomationId.ToLower().Contains($q)) -or ($val -and $val.ToLower().Contains($q)))) { $match = $false }
      if ($ctFilter -ne '' -and -not $ct.ToLower().Contains($ctFilter)) { $match = $false }
    }
    if ($match) {
      [void]$nodes.Add([pscustomobject]@{
        depth = $depth
        name = $c.Name
        automationId = $c.AutomationId
        controlType = $ct
        className = $c.ClassName
        value = $val
        isEnabled = $c.IsEnabled
        isOffscreen = $c.IsOffscreen
        bounds = @{ x=[int]$r.X; y=[int]$r.Y; width=[int]$r.Width; height=[int]$r.Height }
      })
    }
    $child = $walker.GetFirstChild($el)
    while ($null -ne $child -and $nodes.Count -lt $maxNodes) {
      Walk $child ($depth + 1)
      $child = $walker.GetNextSibling($child)
    }
  } catch {}
}
Walk $target 0
$procName = try { (Get-Process -Id $target.Current.ProcessId -ErrorAction SilentlyContinue).ProcessName } catch { '' }
@{ ok=$true; mode='%s'; window=$target.Current.Name; process=$procName; className=$target.Current.ClassName; hwnd=[int64]$target.Current.NativeWindowHandle; count=$nodes.Count; nodes=$nodes } | ConvertTo-Json -Depth 5 -Compress
`, appExpr, titleExpr, hwndArg, hwndArg, maxNodes, maxDepth, queryExpr, ctrlExpr, mode, mode)
					res, err := runWindowsPSJSON(ctx, script)
					if err != nil {
						return core.ErrorResult(err)
					}
					chromiumAxAwakened := false
					if rm, ok := res.(map[string]any); ok {
						appName := strArg(args, "app")
						if p, _ := rm["process"].(string); p != "" {
							appName = p
						}
						className, _ := rm["className"].(string)
						nodes, _ := rm["nodes"].([]any)
						initProf := detectWindowProfile(appName, className, nodes)
						if isUninitializedChromiumShellSnapshot(rm, initProf, maxDepth) {
							time.Sleep(320 * time.Millisecond)
							if retryRes, rerr := runWindowsPSJSON(ctx, script); rerr == nil {
								if rrm, ok := retryRes.(map[string]any); ok {
									retryNodes, _ := rrm["nodes"].([]any)
									if len(retryNodes) > len(nodes) {
										res = retryRes
										chromiumAxAwakened = true
									}
								}
							}
						}
					}
					return core.JSONResult(attachCompatIfRelevant(res, strArg(args, "app"), chromiumAxAwakened))
				}

				if androidBridgeURL() != "" {
					res, err := callAndroidBridgeJSON(ctx, "/inspect", map[string]any{
						"mode":         mode,
						"app":          strArg(args, "app"),
						"title":        strArg(args, "title"),
						"query":        strArg(args, "query"),
						"controlType":  strArg(args, "controlType"),
						"maxDepth":     intArg(args, "maxDepth", 20),
						"maxNodes":     intArg(args, "maxNodes", 150),
						"includeEmpty": boolArg(args, "includeEmpty", false),
					})
					if err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(res)
				}
				if runtime.GOOS == "darwin" {
					res, err := darwinDesktopInspect(ctx, mode, strArg(args, "app"), strArg(args, "title"), strArg(args, "query"), intArg(args, "maxNodes", 150))
					if err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(res)
				}
				if runtime.GOOS == "linux" {
					res, err := linuxDesktopInspect(ctx, mode, strArg(args, "app"), strArg(args, "title"), intArg(args, "hwnd", 0))
					if err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(res)
				}
				return core.ErrorResult(fmt.Errorf("desktop_inspect is not supported on %s", runtime.GOOS))
			},
		},
		{
			Name:        "desktop_act",
			Description: "Execute single or batch (steps[]) UI action(s) on desktop/Android app without stealing focus (inspect target first).",
			Destructive: true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":       map[string]any{"type": "string", "enum": []string{"invoke", "click", "long_click", "swipe", "scroll", "set_value", "toggle", "select", "focus", "close", "minimize", "maximize", "restore", "back", "home", "recents", "notifications", "keyevent", "wait"}},
					"hwnd":         map[string]any{"type": "integer"},
					"app":          map[string]any{"type": "string"},
					"title":        map[string]any{"type": "string"},
					"name":         map[string]any{"type": "string"},
					"automationId": map[string]any{"type": "string"},
					"controlType":  map[string]any{"type": "string"},
					"value":        map[string]any{"type": "string"},
					"x":            map[string]any{"type": "integer"},
					"y":            map[string]any{"type": "integer"},
					"endX":         map[string]any{"type": "integer"},
					"endY":         map[string]any{"type": "integer"},
					"durationMs":   map[string]any{"type": "integer", "minimum": 50, "maximum": 5000},
					"direction":    map[string]any{"type": "string", "enum": []string{"up", "down", "left", "right"}},
					"focusFirst":   map[string]any{"type": "boolean"},
					"restoreFocus": map[string]any{"type": "boolean"},
					"delay_ms":     map[string]any{"type": "integer", "minimum": 0, "maximum": 5000},
					"wait_ms":      map[string]any{"type": "integer", "minimum": 0, "maximum": 5000},
					"steps": map[string]any{
						"type":        "array",
						"maxItems":    50,
						"description": "Batch of UI actions executed sequentially (replaces top-level action).",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"action"},
							"properties": map[string]any{
								"action":       map[string]any{"type": "string", "enum": []string{"invoke", "click", "long_click", "swipe", "scroll", "set_value", "toggle", "select", "focus", "close", "minimize", "maximize", "restore", "back", "home", "recents", "notifications", "keyevent", "wait"}},
								"hwnd":         map[string]any{"type": "integer"},
								"app":          map[string]any{"type": "string"},
								"title":        map[string]any{"type": "string"},
								"name":         map[string]any{"type": "string"},
								"automationId": map[string]any{"type": "string"},
								"controlType":  map[string]any{"type": "string"},
								"value":        map[string]any{"type": "string"},
								"x":            map[string]any{"type": "integer"},
								"y":            map[string]any{"type": "integer"},
								"endX":         map[string]any{"type": "integer"},
								"endY":         map[string]any{"type": "integer"},
								"durationMs":   map[string]any{"type": "integer", "minimum": 50, "maximum": 5000},
								"direction":    map[string]any{"type": "string", "enum": []string{"up", "down", "left", "right"}},
								"focusFirst":   map[string]any{"type": "boolean"},
								"restoreFocus": map[string]any{"type": "boolean"},
								"delay_ms":     map[string]any{"type": "integer", "minimum": 0, "maximum": 5000},
								"wait_ms":      map[string]any{"type": "integer", "minimum": 0, "maximum": 5000},
							},
						},
					},
					"stopOnError": map[string]any{"type": "boolean", "description": "Stop batch execution on first failed step (default true)."},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowGui {
					return core.ErrorResult(fmt.Errorf("GUI/CUA tools are disabled (ALLOW_GUI=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}

				if rawSteps, hasSteps := args["steps"]; hasSteps && rawSteps != nil {
					stepSlice, ok := rawSteps.([]any)
					if !ok || len(stepSlice) == 0 {
						return core.ErrorResult(fmt.Errorf("steps must be a non-empty array of action objects"))
					}
					if len(stepSlice) > 50 {
						return core.ErrorResult(fmt.Errorf("steps exceeds maximum of 50"))
					}
					stopOnError := boolArg(args, "stopOnError", true)
					defaultDelayMs := clampCuaDelayMs(intArg(args, "delay_ms", intArg(args, "wait_ms", 0)))

					if androidBridgeURL() != "" {
						stepsPayload := make([]map[string]any, 0, len(stepSlice))
						totalDelayMs := 0
						for i, raw := range stepSlice {
							sm, ok := raw.(map[string]any)
							if !ok {
								return core.ErrorResult(fmt.Errorf("steps[%d] must be an object", i))
							}
							stepAct := strings.TrimSpace(strArg(sm, "action"))
							if stepAct == "" {
								return core.ErrorResult(fmt.Errorf("steps[%d].action is required", i))
							}
							stepObj := map[string]any{
								"action":       stepAct,
								"app":          strArg(sm, "app"),
								"title":        strArg(sm, "title"),
								"name":         strArg(sm, "name"),
								"automationId": strArg(sm, "automationId"),
								"controlType":  strArg(sm, "controlType"),
								"value":        strArg(sm, "value"),
								"x":            intArg(sm, "x", -1),
								"y":            intArg(sm, "y", -1),
								"endX":         intArg(sm, "endX", -1),
								"endY":         intArg(sm, "endY", -1),
								"durationMs":   intArg(sm, "durationMs", 0),
								"direction":    strArg(sm, "direction"),
							}
							if _, hasD := sm["delay_ms"]; hasD {
								d := clampCuaDelayMs(intArg(sm, "delay_ms", 0))
								stepObj["delay_ms"] = d
								totalDelayMs += d
							} else if _, hasW := sm["wait_ms"]; hasW {
								d := clampCuaDelayMs(intArg(sm, "wait_ms", 0))
								stepObj["wait_ms"] = d
								totalDelayMs += d
							} else if defaultDelayMs > 0 {
								totalDelayMs += defaultDelayMs
							}
							if strings.EqualFold(stepAct, "wait") {
								totalDelayMs += clampCuaDelayMs(intArg(sm, "durationMs", intArg(sm, "delay_ms", intArg(sm, "wait_ms", 0))))
							}
							stepsPayload = append(stepsPayload, stepObj)
						}
						timeout := 15*time.Second + time.Duration(totalDelayMs)*time.Millisecond + time.Duration(len(stepsPayload))*2*time.Second
						if timeout > 120*time.Second {
							timeout = 120 * time.Second
						}
						ctx, cancel := context.WithTimeout(context.Background(), timeout)
						defer cancel()
						res, err := callAndroidBridgeJSON(ctx, "/act", map[string]any{
							"steps":       stepsPayload,
							"stopOnError": stopOnError,
							"delay_ms":    defaultDelayMs,
						})
						if err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(res)
					}

					// Desktop platforms: execute steps sequentially.
					results := make([]map[string]any, 0, len(stepSlice))
					succeeded, failed := 0, 0
					stoppedEarly := false
					for i, raw := range stepSlice {
						sm, ok := raw.(map[string]any)
						if !ok {
							failed++
							results = append(results, map[string]any{"index": i, "ok": false, "error": "step must be an object"})
							if stopOnError {
								stoppedEarly = true
								break
							}
							continue
						}
						stepArgs := make(map[string]any, len(sm)+1)
						for k, v := range sm {
							stepArgs[k] = v
						}
						if _, hasD := stepArgs["delay_ms"]; !hasD {
							if _, hasW := stepArgs["wait_ms"]; !hasW && defaultDelayMs > 0 && i < len(stepSlice)-1 {
								stepArgs["delay_ms"] = defaultDelayMs
							}
						}
						res := executeSingleDesktopAct(stepArgs)
						stepOK := !res.IsError
						entry := map[string]any{"index": i, "ok": stepOK}
						if len(res.Content) > 0 {
							var parsed map[string]any
							if json.Unmarshal([]byte(res.Content[0].Text), &parsed) == nil {
								for k, v := range parsed {
									entry[k] = v
								}
								if b, exists := parsed["ok"].(bool); exists {
									stepOK = b
								}
							} else if res.IsError {
								entry["error"] = res.Content[0].Text
							} else {
								entry["output"] = res.Content[0].Text
							}
						}
						entry["ok"] = stepOK
						results = append(results, entry)
						if stepOK {
							succeeded++
						} else {
							failed++
							if stopOnError {
								stoppedEarly = true
								break
							}
						}
					}
					return core.JSONResult(map[string]any{
						"ok":             failed == 0,
						"batch":          true,
						"total":          len(stepSlice),
						"executed":       len(results),
						"succeeded":      succeeded,
						"failed":         failed,
						"stoppedOnError": stoppedEarly,
						"results":        results,
					})
				}

				action := strings.TrimSpace(strArg(args, "action"))
				if action == "" {
					return core.ErrorResult(fmt.Errorf("action or steps is required"))
				}
				return executeSingleDesktopAct(args)
			},
		},
	}
}

func executeSingleDesktopAct(args map[string]any) core.ToolResult {
	action := strings.TrimSpace(strArg(args, "action"))
	delayMs := clampCuaDelayMs(intArg(args, "delay_ms", intArg(args, "wait_ms", 0)))
	focusFirst := boolArg(args, "focusFirst", false)
	var restoreFocusOpt *bool
	if rawRF, exists := args["restoreFocus"]; exists {
		if b, ok := rawRF.(bool); ok {
			restoreFocusOpt = &b
		}
	}
	autoRestoreFocus := action == "set_value" && !focusFirst && shouldAutoRestoreCuaFocus(restoreFocusOpt, os.Getenv("LOCAL_MCP_CUA_RESTORE_FOCUS"))
	applyDelay := func() {
		if delayMs > 0 {
			time.Sleep(time.Duration(delayMs) * time.Millisecond)
		}
	}
	if strings.EqualFold(action, "wait") {
		dur := clampCuaDelayMs(intArg(args, "durationMs", delayMs))
		if dur > 0 {
			time.Sleep(time.Duration(dur) * time.Millisecond)
		}
		return core.JSONResult(map[string]any{"ok": true, "action": "wait", "durationMs": dur})
	}
	if androidBridgeURL() != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := callAndroidBridgeJSON(ctx, "/act", map[string]any{
			"action":       action,
			"app":          strArg(args, "app"),
			"title":        strArg(args, "title"),
			"name":         strArg(args, "name"),
			"automationId": strArg(args, "automationId"),
			"controlType":  strArg(args, "controlType"),
			"value":        strArg(args, "value"),
			"x":            intArg(args, "x", -1),
			"y":            intArg(args, "y", -1),
			"endX":         intArg(args, "endX", -1),
			"endY":         intArg(args, "endY", -1),
			"durationMs":   intArg(args, "durationMs", 0),
			"direction":    strArg(args, "direction"),
		})
		if err != nil {
			return core.ErrorResult(err)
		}
		applyDelay()
		return core.JSONResult(res)
	}
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := darwinDesktopAct(ctx, action, strArg(args, "app"), strArg(args, "title"), strArg(args, "name"), strArg(args, "value"), intArg(args, "x", -1), intArg(args, "y", -1))
		if err != nil {
			return core.ErrorResult(err)
		}
		applyDelay()
		return core.JSONResult(res)
	}
	if runtime.GOOS == "linux" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := linuxDesktopAct(ctx, action, intArg(args, "hwnd", 0), strArg(args, "app"), strArg(args, "title"), strArg(args, "value"), intArg(args, "x", -1), intArg(args, "y", -1))
		if err != nil {
			return core.ErrorResult(err)
		}
		applyDelay()
		return core.JSONResult(res)
	}
	if runtime.GOOS != "windows" {
		return core.ErrorResult(fmt.Errorf("desktop_act is not supported on %s", runtime.GOOS))
	}

	if action == "click" && intArg(args, "x", -1) >= 0 && intArg(args, "y", -1) >= 0 && strArg(args, "name") == "" && strArg(args, "automationId") == "" {
		cx, cy := intArg(args, "x", 0), intArg(args, "y", 0)
		ctxClick, cancelClick := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancelClick()
		clickScript := fmt.Sprintf(`
Add-Type -TypeDefinition 'using System.Runtime.InteropServices; public class LmcpClick { [DllImport("user32.dll")] public static extern bool SetCursorPos(int X, int Y); [DllImport("user32.dll")] public static extern void mouse_event(uint f, uint dx, uint dy, uint d, int e); }'
[LmcpClick]::SetCursorPos(%d, %d) | Out-Null
[LmcpClick]::mouse_event(0x0002, 0, 0, 0, 0)
[LmcpClick]::mouse_event(0x0004, 0, 0, 0, 0)
@{ ok = $true; action = 'click'; x = %d; y = %d } | ConvertTo-Json -Compress
`, cx, cy, cx, cy)
		res, err := runWindowsPSJSON(ctxClick, clickScript)
		if err != nil {
			return core.ErrorResult(err)
		}
		applyDelay()
		return core.JSONResult(res)
	}

	switch action {
	case "click", "invoke", "set_value", "toggle", "select", "focus", "close", "minimize", "maximize", "restore":
	default:
		return core.ErrorResult(fmt.Errorf("unsupported desktop_act action %q", action))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	hwndArg := intArg(args, "hwnd", 0)
	appExpr := psBase64Literal(strArg(args, "app"))
	titleExpr := psBase64Literal(strArg(args, "title"))
	elNameExpr := psBase64Literal(strArg(args, "name"))
	autoIDExpr := psBase64Literal(strArg(args, "automationId"))
	valExpr := psBase64Literal(strArg(args, "value"))

	script := fmt.Sprintf(`
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$appFilter = %s
$titleFilter = %s
$autoID = %s
$elName = %s
$valStr = %s
$root = [System.Windows.Automation.AutomationElement]::RootElement
$win = $null
if (%d -gt 0) { try { $win = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr]%d) } catch {} }
if ($null -eq $win) {
  $wins = $root.FindAll([System.Windows.Automation.TreeScope]::Children, [System.Windows.Automation.Condition]::TrueCondition)
  foreach ($w in $wins) {
    try {
      $c = $w.Current
      $proc = try { (Get-Process -Id $c.ProcessId -ErrorAction SilentlyContinue).ProcessName } catch { '' }
      if (($appFilter -ne '' -and $proc -like ('*' + $appFilter + '*')) -or ($titleFilter -ne '' -and $c.Name -like ('*' + $titleFilter + '*'))) { $win = $w; break }
    } catch {}
  }
}
if ($null -eq $win) { @{ ok=$false; error='Target window not found' } | ConvertTo-Json -Compress; exit 0 }

$act = '%s'
$focusFirst = %s
if ($focusFirst -and $act -notin @('close','minimize','maximize','restore','focus')) {
  try { $win.SetFocus() } catch {}
}
if ($act -in @('close','minimize','maximize','restore')) {
  $wp = $null
  if (-not $win.TryGetCurrentPattern([System.Windows.Automation.WindowPattern]::Pattern, [ref]$wp)) {
    @{ ok=$false; error='WindowPattern not supported' } | ConvertTo-Json -Compress; exit 0
  }
  if ($act -eq 'close') { $wp.Close() }
  elseif ($act -eq 'minimize') { $wp.SetWindowVisualState([System.Windows.Automation.WindowVisualState]::Minimized) }
  elseif ($act -eq 'maximize') { $wp.SetWindowVisualState([System.Windows.Automation.WindowVisualState]::Maximized) }
  elseif ($act -eq 'restore') { $wp.SetWindowVisualState([System.Windows.Automation.WindowVisualState]::Normal) }
  @{ ok=$true; action=$act; window=$win.Current.Name } | ConvertTo-Json -Compress; exit 0
}

$el = $win
if ($autoID -ne '' -or $elName -ne '') {
  $conds = @()
  if ($autoID -ne '') { $conds += New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::AutomationIdProperty, $autoID) }
  if ($elName -ne '') { $conds += New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::NameProperty, $elName) }
  $cond = if ($conds.Count -gt 1) { New-Object System.Windows.Automation.AndCondition($conds) } else { $conds[0] }
  $el = $win.FindFirst([System.Windows.Automation.TreeScope]::Descendants, $cond)
  if ($null -eq $el) { @{ ok=$false; error='Target UI element not found' } | ConvertTo-Json -Compress; exit 0 }
}

$p = $null
if ($act -eq 'invoke' -or $act -eq 'click') {
  if ($el.TryGetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern, [ref]$p)) { $p.Invoke(); @{ ok=$true; action=$act; pattern='InvokePattern'; element=$el.Current.Name } | ConvertTo-Json -Compress; exit 0 }
  if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$p)) { $p.Select(); @{ ok=$true; action=$act; pattern='SelectionItemPattern'; element=$el.Current.Name } | ConvertTo-Json -Compress; exit 0 }
  if ($el.TryGetCurrentPattern([System.Windows.Automation.TogglePattern]::Pattern, [ref]$p)) { $p.Toggle(); @{ ok=$true; action=$act; pattern='TogglePattern'; element=$el.Current.Name } | ConvertTo-Json -Compress; exit 0 }
  @{ ok=$false; error='Element does not support background Invoke/Select/Toggle pattern' } | ConvertTo-Json -Compress; exit 0
} elseif ($act -eq 'set_value') {
  if ($el.TryGetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern, [ref]$p)) {
    $autoRestore = %s
    $priorFg = [IntPtr]::Zero
    if ($autoRestore) {
      Add-Type -TypeDefinition 'using System; using System.Runtime.InteropServices; public class LmcpFocus { [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow(); [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr hWnd); }' -ErrorAction SilentlyContinue
      try { $priorFg = [LmcpFocus]::GetForegroundWindow() } catch {}
    }
    $p.SetValue($valStr)
    $restored = $false
    if ($autoRestore -and $priorFg -ne [IntPtr]::Zero -and $priorFg -ne [IntPtr]$win.Current.NativeWindowHandle) {
      try {
        $afterFg = [LmcpFocus]::GetForegroundWindow()
        if ($afterFg -ne $priorFg) {
          $restored = [LmcpFocus]::SetForegroundWindow($priorFg)
        }
      } catch {}
    }
    @{ ok=$true; action=$act; element=$el.Current.Name; focusRestored=$restored } | ConvertTo-Json -Compress; exit 0
  }
  @{ ok=$false; error='ValuePattern not supported on element' } | ConvertTo-Json -Compress; exit 0
} elseif ($act -eq 'toggle') {
  if ($el.TryGetCurrentPattern([System.Windows.Automation.TogglePattern]::Pattern, [ref]$p)) { $p.Toggle(); @{ ok=$true; action=$act; state=$p.Current.ToggleState.ToString() } | ConvertTo-Json -Compress; exit 0 }
  @{ ok=$false; error='TogglePattern not supported on element' } | ConvertTo-Json -Compress; exit 0
} elseif ($act -eq 'select') {
  if ($el.TryGetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern, [ref]$p)) { $p.Select(); @{ ok=$true; action=$act; element=$el.Current.Name } | ConvertTo-Json -Compress; exit 0 }
  @{ ok=$false; error='SelectionItemPattern not supported on element' } | ConvertTo-Json -Compress; exit 0
} elseif ($act -eq 'focus') {
  $el.SetFocus()
  @{ ok=$true; action='focus'; element=$el.Current.Name } | ConvertTo-Json -Compress; exit 0
}
@{ ok=$false; error='Unsupported action' } | ConvertTo-Json -Compress
`, appExpr, titleExpr, autoIDExpr, elNameExpr, valExpr, hwndArg, hwndArg, action,
		map[bool]string{true: "$true", false: "$false"}[focusFirst],
		map[bool]string{true: "$true", false: "$false"}[autoRestoreFocus])

	res, err := runWindowsPSJSON(ctx, script)
	if err != nil {
		return core.ErrorResult(err)
	}
	applyDelay()
	return core.JSONResult(res)
}
