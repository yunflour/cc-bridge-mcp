package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func jsEscape(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func darwinDesktopInspect(ctx context.Context, mode, appFilter, titleFilter, queryFilter string, maxNodes int) (any, error) {
	if maxNodes <= 0 {
		maxNodes = 150
	}
	if mode == "windows" {
		jxa := fmt.Sprintf(`
var se = Application('System Events');
var appF = %s.toLowerCase();
var titleF = %s.toLowerCase();
var procs = se.applicationProcesses.whose({ backgroundOnly: false })();
var list = [];
for (var i = 0; i < procs.length; i++) {
  try {
    var p = procs[i];
    var pname = String(p.name() || '');
    var pid = p.unixId();
    if (appF && pname.toLowerCase().indexOf(appF) === -1) continue;
    var wins = p.windows();
    for (var j = 0; j < wins.length; j++) {
      try {
        var w = wins[j];
        var t = String(w.name() || '');
        if (titleF && t.toLowerCase().indexOf(titleF) === -1) continue;
        var pos = [0, 0], sz = [0, 0];
        try { pos = w.position(); sz = w.size(); } catch (e) {}
        list.push({
          hwnd: pid * 1000 + j,
          pid: pid,
          process: pname,
          title: t,
          isEnabled: true,
          bounds: { x: pos[0] || 0, y: pos[1] || 0, width: sz[0] || 0, height: sz[1] || 0 }
        });
      } catch (e) {}
    }
  } catch (e) {}
}
JSON.stringify({ ok: true, mode: 'windows', count: list.length, windows: list });
`, jsEscape(appFilter), jsEscape(titleFilter))
		out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("osascript failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		var parsed any
		if json.Unmarshal(out, &parsed) == nil {
			return parsed, nil
		}
		return map[string]any{"ok": true, "output": strings.TrimSpace(string(out))}, nil
	}

	// tree or find mode via System Events Accessibility entireContents
	jxa := fmt.Sprintf(`
var se = Application('System Events');
var appF = %s.toLowerCase();
var titleF = %s.toLowerCase();
var qF = %s.toLowerCase();
var maxN = %d;
var procs = se.applicationProcesses.whose({ backgroundOnly: false })();
var targetWin = null, targetProc = '';
for (var i = 0; i < procs.length && !targetWin; i++) {
  try {
    var p = procs[i];
    var pname = String(p.name() || '');
    if (appF && pname.toLowerCase().indexOf(appF) === -1) continue;
    var wins = p.windows();
    for (var j = 0; j < wins.length; j++) {
      var t = String(wins[j].name() || '');
      if (!titleF || t.toLowerCase().indexOf(titleF) !== -1) {
        targetWin = wins[j];
        targetProc = pname;
        break;
      }
    }
  } catch (e) {}
}
if (!targetWin) {
  JSON.stringify({ ok: false, error: 'Target window not found' });
} else {
  var nodes = [];
  var elems = targetWin.entireContents();
  for (var k = 0; k < elems.length && nodes.length < maxN; k++) {
    try {
      var el = elems[k];
      var role = String(el.role() || '');
      var nm = '';
      try { nm = String(el.name() || el.title() || el.description() || ''); } catch (e) {}
      var val = '';
      try { var v = el.value(); if (v !== null && v !== undefined) val = String(v).slice(0, 120); } catch (e) {}
      if (qF && nm.toLowerCase().indexOf(qF) === -1 && val.toLowerCase().indexOf(qF) === -1) continue;
      var pos = [0, 0], sz = [0, 0];
      try { pos = el.position(); sz = el.size(); } catch (e) {}
      nodes.push({
        controlType: role,
        name: nm,
        value: val,
        bounds: { x: pos[0] || 0, y: pos[1] || 0, width: sz[0] || 0, height: sz[1] || 0 }
      });
    } catch (e) {}
  }
  JSON.stringify({ ok: true, mode: %s, process: targetProc, title: String(targetWin.name() || ''), count: nodes.length, nodes: nodes });
}
`, jsEscape(appFilter), jsEscape(titleFilter), jsEscape(queryFilter), maxNodes, jsEscape(mode))
	out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("osascript failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	var parsed any
	if json.Unmarshal(out, &parsed) == nil {
		return parsed, nil
	}
	return map[string]any{"ok": true, "output": strings.TrimSpace(string(out))}, nil
}

func darwinDesktopAct(ctx context.Context, action, appFilter, titleFilter, elName, value string, x, y int) (any, error) {
	if action == "click" && x >= 0 && y >= 0 && elName == "" {
		jxa := fmt.Sprintf(`ObjC.import('CoreGraphics'); var pt = $.CGPointMake(%d, %d); var d = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseDown, pt, $.kCGMouseButtonLeft); $.CGEventPost($.kCGHIDEventTap, d); var u = $.CGEventCreateMouseEvent(null, $.kCGEventLeftMouseUp, pt, $.kCGMouseButtonLeft); $.CGEventPost($.kCGHIDEventTap, u); JSON.stringify({ok:true, action:'click', x:%d, y:%d});`, x, y, x, y)
		out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa).CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("osascript click failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		var parsed any
		if json.Unmarshal(out, &parsed) == nil {
			return parsed, nil
		}
		return map[string]any{"ok": true, "action": "click", "x": x, "y": y}, nil
	}

	jxa := fmt.Sprintf(`
var se = Application('System Events');
var act = %s;
var appF = %s.toLowerCase();
var titleF = %s.toLowerCase();
var elName = %s.toLowerCase();
var valStr = %s;
var procs = se.applicationProcesses.whose({ backgroundOnly: false })();
var proc = null, win = null;
for (var i = 0; i < procs.length && !proc; i++) {
  try {
    var p = procs[i];
    var pname = String(p.name() || '');
    if (appF && pname.toLowerCase().indexOf(appF) === -1) continue;
    var wins = p.windows();
    if (!titleF) { proc = p; win = wins.length ? wins[0] : null; break; }
    for (var j = 0; j < wins.length; j++) {
      if (String(wins[j].name() || '').toLowerCase().indexOf(titleF) !== -1) {
        proc = p; win = wins[j]; break;
      }
    }
  } catch (e) {}
}
if (!proc) {
  JSON.stringify({ ok: false, error: 'Target app/window not found' });
} else if (act === 'focus') {
  proc.frontmost = true;
  if (win) { try { win.actions.byName('AXRaise').perform(); } catch (e) {} }
  JSON.stringify({ ok: true, action: act, process: String(proc.name()) });
} else if (act === 'minimize' && win) {
  win.attributes.byName('AXMinimized').value = true;
  JSON.stringify({ ok: true, action: act, process: String(proc.name()) });
} else if (act === 'restore' && win) {
  win.attributes.byName('AXMinimized').value = false;
  JSON.stringify({ ok: true, action: act, process: String(proc.name()) });
} else if (act === 'maximize' && win) {
  win.attributes.byName('AXFullScreen').value = true;
  JSON.stringify({ ok: true, action: act, process: String(proc.name()) });
} else if (act === 'close' && win) {
  win.buttons.whose({ subrole: 'AXCloseButton' })[0].click();
  JSON.stringify({ ok: true, action: act, process: String(proc.name()) });
} else if ((act === 'invoke' || act === 'click' || act === 'toggle' || act === 'set_value') && win) {
  var elems = win.entireContents();
  var found = null;
  for (var k = 0; k < elems.length; k++) {
    try {
      var nm = String(elems[k].name() || elems[k].title() || elems[k].description() || '').toLowerCase();
      if (elName && nm.indexOf(elName) !== -1) { found = elems[k]; break; }
    } catch (e) {}
  }
  if (!found) {
    JSON.stringify({ ok: false, error: 'Element not found: ' + elName });
  } else if (act === 'set_value') {
    found.value = valStr;
    JSON.stringify({ ok: true, action: act, element: elName });
  } else {
    found.click();
    JSON.stringify({ ok: true, action: act, element: elName });
  }
} else {
  JSON.stringify({ ok: false, error: 'Unsupported action or missing window: ' + act });
}
`, jsEscape(action), jsEscape(appFilter), jsEscape(titleFilter), jsEscape(elName), jsEscape(value))
	out, err := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("osascript act failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	var parsed any
	if json.Unmarshal(out, &parsed) == nil {
		return parsed, nil
	}
	return map[string]any{"ok": true, "output": strings.TrimSpace(string(out))}, nil
}

func linuxDesktopInspect(ctx context.Context, mode, appFilter, titleFilter string, hwnd int) (any, error) {
	env := resolveLinuxDisplayEnv(ctx)
	backend := detectLinuxDesktopBackend(envSliceToMap(env))
	if backend == "hyprland" {
		return hyprlandDesktopInspect(ctx, env, mode, appFilter, titleFilter, hwnd)
	}
	if backend == "kde" || backend == "gnome" {
		return nil, fmt.Errorf("desktop_inspect window listing is not supported on %s Wayland (take_screenshot is supported)", backend)
	}
	if _, err := exec.LookPath("wmctrl"); err == nil {
		out, err := runLinuxEnvCmd(ctx, env, "wmctrl", "-lpG")
		if err != nil {
			return nil, fmt.Errorf("wmctrl failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		var windows []map[string]any
		appL := strings.ToLower(appFilter)
		titleL := strings.ToLower(titleFilter)
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 8 {
				continue
			}
			wid, _ := strconv.ParseInt(strings.TrimPrefix(fields[0], "0x"), 16, 64)
			pid, _ := strconv.Atoi(fields[2])
			x, _ := strconv.Atoi(fields[3])
			y, _ := strconv.Atoi(fields[4])
			w, _ := strconv.Atoi(fields[5])
			h, _ := strconv.Atoi(fields[6])
			title := strings.Join(fields[8:], " ")
			if hwnd > 0 && int(wid) != hwnd {
				continue
			}
			if titleL != "" && !strings.Contains(strings.ToLower(title), titleL) {
				continue
			}
			if appL != "" && !strings.Contains(strings.ToLower(title), appL) {
				continue
			}
			windows = append(windows, map[string]any{
				"hwnd":      wid,
				"pid":       pid,
				"title":     title,
				"isEnabled": true,
				"bounds":    map[string]int{"x": x, "y": y, "width": w, "height": h},
			})
		}
		return map[string]any{"ok": true, "mode": mode, "count": len(windows), "windows": windows}, nil
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		out, err := exec.CommandContext(ctx, "xdotool", "search", "--onlyvisible", "--name", ".").CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("xdotool search failed: %v", err)
		}
		var windows []map[string]any
		titleL := strings.ToLower(titleFilter)
		for _, idStr := range strings.Fields(string(out)) {
			wid, _ := strconv.ParseInt(idStr, 10, 64)
			if hwnd > 0 && int(wid) != hwnd {
				continue
			}
			nameOut, _ := exec.CommandContext(ctx, "xdotool", "getwindowname", idStr).Output()
			title := strings.TrimSpace(string(nameOut))
			if titleL != "" && !strings.Contains(strings.ToLower(title), titleL) {
				continue
			}
			windows = append(windows, map[string]any{"hwnd": wid, "title": title, "isEnabled": true})
		}
		return map[string]any{"ok": true, "mode": mode, "count": len(windows), "windows": windows}, nil
	}
	return nil, fmt.Errorf("wmctrl or xdotool is required on Linux for desktop_inspect")
}

func linuxResolveWindowID(ctx context.Context, hwnd int, appFilter, titleFilter string) (string, error) {
	if hwnd > 0 {
		return strconv.Itoa(hwnd), nil
	}
	q := titleFilter
	if q == "" {
		q = appFilter
	}
	if q == "" {
		return "", fmt.Errorf("hwnd, app, or title is required on Linux")
	}
	out, err := exec.CommandContext(ctx, "xdotool", "search", "--onlyvisible", "--name", q).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("window not found for %q: %v", q, err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return "", fmt.Errorf("no matching window for %q", q)
	}
	return ids[0], nil
}

func linuxDesktopAct(ctx context.Context, action string, hwnd int, appFilter, titleFilter, value string, x, y int) (any, error) {
	env := resolveLinuxDisplayEnv(ctx)
	backend := detectLinuxDesktopBackend(envSliceToMap(env))
	if backend == "hyprland" {
		return hyprlandDesktopAct(ctx, env, action, hwnd, appFilter, titleFilter, value)
	}
	if backend == "kde" || backend == "gnome" {
		return nil, fmt.Errorf("desktop_act is not supported on %s Wayland (take_screenshot is supported)", backend)
	}
	if action == "click" && x >= 0 && y >= 0 {
		out, err := runLinuxEnvCmd(ctx, env, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y), "click", "1")
		if err != nil {
			return nil, fmt.Errorf("xdotool click failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return map[string]any{"ok": true, "action": "click", "x": x, "y": y}, nil
	}
	wid, err := linuxResolveWindowID(ctx, hwnd, appFilter, titleFilter)
	if err != nil {
		return nil, err
	}
	switch action {
	case "focus":
		out, err := runLinuxEnvCmd(ctx, env, "xdotool", "windowactivate", "--", wid)
		if err != nil {
			return nil, fmt.Errorf("windowactivate failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "close":
		out, err := runLinuxEnvCmd(ctx, env, "xdotool", "windowclose", "--", wid)
		if err != nil {
			return nil, fmt.Errorf("windowclose failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "minimize":
		out, err := runLinuxEnvCmd(ctx, env, "xdotool", "windowminimize", "--", wid)
		if err != nil {
			return nil, fmt.Errorf("windowminimize failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "maximize":
		out, err := runLinuxEnvCmd(ctx, env, "wmctrl", "-i", "-r", wid, "-b", "add,maximized_vert,maximized_horz")
		if err != nil {
			return nil, fmt.Errorf("wmctrl maximize failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "restore":
		out, err := runLinuxEnvCmd(ctx, env, "wmctrl", "-i", "-r", wid, "-b", "remove,maximized_vert,maximized_horz")
		if err != nil {
			return nil, fmt.Errorf("wmctrl restore failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "set_value":
		if value == "" {
			return nil, fmt.Errorf("set_value requires non-empty value")
		}
		_, _ = runLinuxEnvCmd(ctx, env, "xdotool", "windowactivate", "--sync", "--", wid)
		if activeOut, aerr := runLinuxEnvCmd(ctx, env, "xdotool", "getactivewindow"); aerr == nil {
			activeID := strings.TrimSpace(string(activeOut))
			if activeID != "" && activeID != wid {
				return nil, fmt.Errorf("focus verification failed: active window %s != target %s", activeID, wid)
			}
		}
		out, err := runLinuxEnvCmd(ctx, env, "xdotool", "type", "--clearmodifiers", "--delay", "12", "--", value)
		if err != nil {
			return nil, fmt.Errorf("xdotool type failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	default:
		return nil, fmt.Errorf("unsupported Linux desktop_act action: %s", action)
	}
	return map[string]any{"ok": true, "backend": "x11", "action": action, "hwnd": wid}, nil
}
