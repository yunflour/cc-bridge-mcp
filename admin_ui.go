package main

import (
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"net/http"
	"strings"
)

type AdminServer struct {
	paths     *AppPaths
	cfgMgr    *ConfigManager
	oauth     *OAuthServer
	tsMgr     *TailscaleManager
	hub       *ClaudeHub
	submcp    *SubMCPManager
	logger    *Logger
	csrfToken string
	quitFn    func()
}

func NewAdminServer(
	paths *AppPaths,
	cfgMgr *ConfigManager,
	oauth *OAuthServer,
	tsMgr *TailscaleManager,
	hub *ClaudeHub,
	submcp *SubMCPManager,
	logger *Logger,
	quitFn func(),
) *AdminServer {
	return &AdminServer{
		paths:     paths,
		cfgMgr:    cfgMgr,
		oauth:     oauth,
		tsMgr:     tsMgr,
		hub:       hub,
		submcp:    submcp,
		logger:    logger,
		csrfToken: randomTokenHex(20),
		quitFn:    quitFn,
	}
}

func (a *AdminServer) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/admin", a.handleIndex)
	mux.HandleFunc("/admin/api/state", a.withGuard(false, a.handleState))
	mux.HandleFunc("/admin/api/save-config", a.withGuard(true, a.handleSaveConfig))
	mux.HandleFunc("/admin/api/pick-folder", a.withGuard(true, a.handlePickFolder))
	mux.HandleFunc("/admin/api/tailscale/enable", a.withGuard(true, a.handleTailscaleEnable))
	mux.HandleFunc("/admin/api/tailscale/disable", a.withGuard(true, a.handleTailscaleDisable))
	mux.HandleFunc("/admin/api/tailscale/login", a.withGuard(true, a.handleTailscaleLogin))
	mux.HandleFunc("/admin/api/oauth/rotate-pin", a.withGuard(true, a.handleRotatePIN))
	mux.HandleFunc("/admin/api/oauth/revoke", a.withGuard(true, a.handleRevokeTokens))
	mux.HandleFunc("/admin/api/console/toggle", a.withGuard(true, a.handleToggleConsole))
	mux.HandleFunc("/admin/api/app/quit", a.withGuard(true, a.handleQuit))
}

func (a *AdminServer) withGuard(requirePOSTAndCSRF bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !IsDirectLoopbackRequest(r) {
			http.Error(w, "403 Forbidden: Local loopback access only", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if requirePOSTAndCSRF {
			if r.Method != http.MethodPost {
				writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "Method not allowed"})
				return
			}
			got := strings.TrimSpace(r.Header.Get("X-Admin-Token"))
			if subtle.ConstantTimeCompare([]byte(got), []byte(a.csrfToken)) != 1 {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "Invalid CSRF token, please refresh the window"})
				return
			}
		}
		next(w, r)
	}
}

func (a *AdminServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !IsDirectLoopbackRequest(r) {
		http.Error(w, "403 Forbidden: Local loopback access only", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = adminGUITmpl.Execute(w, map[string]any{
		"CSRFToken": a.csrfToken,
	})
}

func (a *AdminServer) buildFullState(r *http.Request) map[string]any {
	cfg := a.cfgMgr.Get()
	ts := a.tsMgr.GetStatus(r.Context())

	effectiveMCPURL := ""
	if strings.TrimSpace(cfg.PublicURL) != "" {
		effectiveMCPURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/") + "/mcp"
	} else if ts.MCPURL != "" {
		effectiveMCPURL = ts.MCPURL
	} else if ts.DNSName != "" {
		portSuffix := ""
		if cfg.TailscaleFunnelPort == 8443 || cfg.TailscaleFunnelPort == 10000 {
			portSuffix = ":" + strings.TrimSpace(jsonNumber(cfg.TailscaleFunnelPort))
		}
		effectiveMCPURL = "https://" + ts.DNSName + portSuffix + "/mcp"
	}

	return map[string]any{
		"ok":              true,
		"base_dir":        a.paths.BaseDir,
		"config_file":     a.paths.ConfigFile,
		"log_dir":         a.paths.LogDir,
		"config":          cfg,
		"auto_open_gui":   cfg.ShouldAutoOpenGUI(),
		"console_visible": isConsoleVisible(),
		"pin":             a.oauth.PairingPIN(),
		"token_count":     a.oauth.ActiveTokenCount(),
		"tailscale":       ts,
		"effective_mcp":   effectiveMCPURL,
		"skills":          a.hub.ScanSkills(),
		"plugins":         a.hub.ScanPlugins(),
		"sub_mcps":        a.submcp.ListServersSummary(),
		"recent_audits":   a.logger.RecentAudits(30),
		"recent_logs":     a.logger.RecentLogs(60),
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (a *AdminServer) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.buildFullState(r))
}

func (a *AdminServer) handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WorkspaceDir             string `json:"workspace_dir"`
		PublicURL                string `json:"public_url"`
		ClaudeConfigDir          string `json:"claude_config_dir"`
		TailscalePath            string `json:"tailscale_path"`
		TailscaleFunnelPort      int    `json:"tailscale_funnel_port"`
		AllowReadonlyClaudeHome  bool   `json:"allow_readonly_claude_home"`
		IsolateTempDir           bool   `json:"isolate_temp_dir"`
		AutoOpenGUI              bool   `json:"auto_open_gui"`
		HideConsoleWindow        bool   `json:"hide_console_window"`
		AutoStartTailscaleFunnel bool   `json:"auto_start_tailscale_funnel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "解析配置 JSON 失败: " + err.Error()})
		return
	}
	cur := a.cfgMgr.Get()
	if strings.TrimSpace(req.WorkspaceDir) != "" {
		cur.WorkspaceDir = strings.TrimSpace(req.WorkspaceDir)
	}
	cur.PublicURL = strings.TrimRight(strings.TrimSpace(req.PublicURL), "/")
	cur.ClaudeConfigDir = strings.TrimSpace(req.ClaudeConfigDir)
	cur.TailscalePath = strings.TrimSpace(req.TailscalePath)
	cur.TailscaleFunnelPort = normalizeFunnelPort(req.TailscaleFunnelPort)
	cur.AllowReadonlyClaudeHome = req.AllowReadonlyClaudeHome
	cur.IsolateTempDir = req.IsolateTempDir
	autoGUI := req.AutoOpenGUI
	cur.AutoOpenGUI = &autoGUI
	cur.HideConsoleWindow = req.HideConsoleWindow
	cur.AutoStartTailscaleFunnel = req.AutoStartTailscaleFunnel

	if err := a.cfgMgr.Save(cur); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 config.json 失败: " + err.Error()})
		return
	}
	a.logger.Info("图形控制台已更新配置: workspace_dir=%s", cur.WorkspaceDir)
	state := a.buildFullState(r)
	state["message"] = "配置已保存至同目录 config.json 并立即生效！"
	writeJSON(w, http.StatusOK, state)
}

func (a *AdminServer) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title      string `json:"title"`
		InitialDir string `json:"initial_dir"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req)
	if req.Title == "" {
		req.Title = "选择文件夹"
	}
	chosen, err := pickFolderNative(req.Title, req.InitialDir)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": chosen})
}

func (a *AdminServer) handleTailscaleEnable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Port int `json:"port"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req)
	if req.Port > 0 {
		cur := a.cfgMgr.Get()
		cur.TailscaleFunnelPort = normalizeFunnelPort(req.Port)
		_ = a.cfgMgr.Save(cur)
	}

	ts, err := a.tsMgr.EnableFunnel(r.Context())
	state := a.buildFullState(r)
	state["tailscale"] = ts
	if err != nil {
		state["ok"] = false
		state["error"] = err.Error()
		writeJSON(w, http.StatusOK, state)
		return
	}
	if ts.NeedsEnableURL != "" {
		state["message"] = "请在弹出的授权链接中点击开启 Tailscale Funnel，完成后再点一次「一键开启 Funnel」即可。"
	} else if ts.FunnelActive {
		state["message"] = "Tailscale Funnel 已成功开启！现在可直接复制下方 MCP 地址填入 Gemini。"
	}
	writeJSON(w, http.StatusOK, state)
}

func (a *AdminServer) handleTailscaleDisable(w http.ResponseWriter, r *http.Request) {
	ts, err := a.tsMgr.DisableFunnel(r.Context())
	state := a.buildFullState(r)
	state["tailscale"] = ts
	if err != nil {
		state["ok"] = false
		state["error"] = err.Error()
		writeJSON(w, http.StatusOK, state)
		return
	}
	state["message"] = "已关闭 Tailscale Funnel 公网穿透。"
	writeJSON(w, http.StatusOK, state)
}

func (a *AdminServer) handleTailscaleLogin(w http.ResponseWriter, r *http.Request) {
	authURL, err := a.tsMgr.StartLogin(r.Context())
	state := a.buildFullState(r)
	if err != nil {
		state["ok"] = false
		state["error"] = err.Error()
		writeJSON(w, http.StatusOK, state)
		return
	}
	state["auth_url"] = authURL
	if authURL != "" {
		state["message"] = "已在浏览器拉起 Tailscale 登录授权页面。"
	} else {
		state["message"] = "已发送 Tailscale 连接指令，请稍候刷新状态。"
	}
	writeJSON(w, http.StatusOK, state)
}

func (a *AdminServer) handleRotatePIN(w http.ResponseWriter, r *http.Request) {
	pin := a.oauth.RotatePIN()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pin":     pin,
		"message": "已生成新的 6 位配对码！",
	})
}

func (a *AdminServer) handleRevokeTokens(w http.ResponseWriter, r *http.Request) {
	a.oauth.RevokeAllTokens()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"token_count": a.oauth.ActiveTokenCount(),
		"message":     "已吊销全部已授权设备的令牌。",
	})
}

func (a *AdminServer) handleToggleConsole(w http.ResponseWriter, r *http.Request) {
	nextVis := !isConsoleVisible()
	nowVis := setConsoleVisible(nextVis)
	cur := a.cfgMgr.Get()
	cur.HideConsoleWindow = !nowVis
	_ = a.cfgMgr.Save(cur)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"console_visible": nowVis,
		"message":         map[bool]string{true: "已显示后台黑框终端窗口", false: "已隐藏后台黑框终端（双击 .exe 可随时重新唤出本界面）"}[nowVis],
	})
}

func (a *AdminServer) handleQuit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "正在安全停止网关与所有子 MCP 进程...",
	})
	if a.quitFn != nil {
		go a.quitFn()
	}
}

var adminGUITmpl = template.Must(template.New("gui").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Claude-Bridge MCP 图形控制台</title>
<style>
  :root {
    --bg: #0b1120;
    --panel: #131c31;
    --panel-2: #0f172a;
    --border: #263449;
    --text: #f1f5f9;
    --muted: #94a3b8;
    --accent: #38bdf8;
    --accent-hover: #0284c7;
    --ok: #22c55e;
    --warn: #f59e0b;
    --err: #ef4444;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    font-family: -apple-system, BlinkMacSystemFont, "Microsoft YaHei UI", "Segoe UI", sans-serif;
    background: var(--bg);
    color: var(--text);
    line-height: 1.5;
  }
  .topbar {
    position: sticky; top: 0; z-index: 20;
    background: rgba(15, 23, 42, 0.92);
    backdrop-filter: blur(10px);
    border-bottom: 1px solid var(--border);
    padding: 14px 24px;
    display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
  }
  .brand { display: flex; align-items: center; gap: 12px; }
  .logo {
    width: 36px; height: 36px; border-radius: 10px;
    background: linear-gradient(135deg, #0284c7, #6366f1);
    display: flex; align-items: center; justify-content: center;
    font-weight: 800; font-size: 16px; color: #fff;
  }
  .brand h1 { font-size: 17px; margin: 0; font-weight: 700; }
  .brand .sub { font-size: 12px; color: var(--muted); }
  .pill {
    display: inline-flex; align-items: center; gap: 6px;
    padding: 4px 10px; border-radius: 999px; font-size: 12px; font-weight: 600;
    background: #052e16; color: #86efac; border: 1px solid #166534;
  }
  .pill.warn { background: #451a03; color: #fde68a; border-color: #b45309; }
  .pill.off { background: #1e293b; color: #cbd5e1; border-color: #475569; }
  .container { max-width: 980px; margin: 0 auto; padding: 20px 24px 48px; }
  .nav-tabs {
    display: flex; gap: 8px; margin-bottom: 18px; border-bottom: 1px solid var(--border); padding-bottom: 10px; flex-wrap: wrap;
  }
  .tab-btn {
    background: transparent; color: var(--muted); border: 1px solid transparent;
    padding: 8px 16px; border-radius: 8px; font-size: 14px; font-weight: 600; cursor: pointer;
  }
  .tab-btn:hover { color: var(--text); background: var(--panel); }
  .tab-btn.active { color: #0f172a; background: var(--accent); }
  .tab-pane { display: none; }
  .tab-pane.active { display: block; }
  .card {
    background: var(--panel); border: 1px solid var(--border);
    border-radius: 14px; padding: 20px; margin-bottom: 16px;
  }
  .card-title {
    display: flex; align-items: center; justify-content: space-between; gap: 10px;
    margin: 0 0 14px; font-size: 16px; font-weight: 700;
  }
  .step-grid { display: grid; grid-template-columns: 1fr; gap: 14px; }
  .step-box {
    background: var(--panel-2); border: 1px solid var(--border);
    border-radius: 12px; padding: 16px;
  }
  .step-hdr { display: flex; align-items: center; justify-content: space-between; margin-bottom: 8px; gap: 8px; flex-wrap: wrap; }
  .step-num {
    display: inline-flex; align-items: center; justify-content: center;
    width: 24px; height: 24px; border-radius: 50%; background: #0284c7; color: #fff;
    font-size: 12px; font-weight: 700; margin-right: 8px;
  }
  .url-box {
    display: flex; align-items: center; gap: 8px; margin-top: 10px;
    background: #070d19; border: 1px solid #334155; border-radius: 8px; padding: 8px 12px;
  }
  .url-box code {
    flex: 1; font-size: 14px; color: #38bdf8; word-break: break-all; font-family: Consolas, monospace;
  }
  .pin-row { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; margin-top: 10px; }
  .pin-code {
    font-family: Consolas, monospace; font-size: 30px; font-weight: 800;
    letter-spacing: 8px; color: #38bdf8; background: #070d19;
    padding: 8px 20px; border-radius: 10px; border: 1px solid #334155;
  }
  .btn {
    display: inline-flex; align-items: center; gap: 6px;
    padding: 8px 14px; border-radius: 8px; border: 1px solid transparent;
    font-size: 13px; font-weight: 600; cursor: pointer;
    background: #0284c7; color: #fff; text-decoration: none; transition: 0.15s;
  }
  .btn:hover { background: #0369a1; }
  .btn:disabled { opacity: 0.55; cursor: not-allowed; }
  .btn-ghost { background: #1e293b; border-color: #334155; color: #e2e8f0; }
  .btn-ghost:hover { background: #334155; }
  .btn-ok { background: #16a34a; }
  .btn-ok:hover { background: #15803d; }
  .btn-warn { background: #d97706; color: #fff; }
  .btn-warn:hover { background: #b45309; }
  .btn-danger { background: #dc2626; }
  .btn-danger:hover { background: #b91c1c; }
  .field { margin-bottom: 14px; }
  .field label { display: block; font-size: 13px; font-weight: 600; color: #cbd5e1; margin-bottom: 6px; }
  .input-row { display: flex; gap: 8px; }
  input[type="text"], select {
    flex: 1; width: 100%; padding: 9px 12px; border-radius: 8px;
    border: 1px solid #334155; background: #070d19; color: var(--text); font-size: 13px;
  }
  input[type="text"]:focus, select:focus { outline: none; border-color: var(--accent); }
  .checks { display: grid; grid-template-columns: repeat(auto-fit, minmax(260px, 1fr)); gap: 10px; margin: 14px 0; }
  .check-item {
    display: flex; align-items: center; gap: 8px; font-size: 13px; color: #cbd5e1;
    background: var(--panel-2); padding: 10px 12px; border-radius: 8px; border: 1px solid var(--border); cursor: pointer;
  }
  .perm-cols { display: grid; grid-template-columns: repeat(auto-fit, minmax(300px, 1fr)); gap: 14px; }
  .perm-box { background: var(--panel-2); border: 1px solid var(--border); border-radius: 10px; padding: 14px; }
  .tag {
    display: inline-block; padding: 4px 10px; border-radius: 6px; font-size: 12px;
    background: #070d19; border: 1px solid #334155; margin: 3px 4px 3px 0; font-family: Consolas, monospace;
  }
  .tag.allow { border-color: #166534; color: #86efac; }
  .tag.ask { border-color: #b45309; color: #fde68a; }
  .asset-item {
    background: var(--panel-2); border: 1px solid var(--border); border-radius: 8px;
    padding: 10px 12px; margin-bottom: 8px; font-size: 13px;
  }
  .log-box {
    background: #050811; border: 1px solid #1e293b; border-radius: 10px;
    padding: 12px; font-family: Consolas, monospace; font-size: 12px; color: #cbd5e1;
    max-height: 360px; overflow-y: auto; white-space: pre-wrap; word-break: break-all;
  }
  .toast {
    position: fixed; right: 24px; bottom: 24px; z-index: 99;
    background: #0f172a; border: 1px solid var(--accent); color: #f8fafc;
    padding: 12px 18px; border-radius: 10px; box-shadow: 0 12px 30px rgba(0,0,0,0.5);
    font-size: 13px; display: none; max-width: 420px;
  }
  .muted { color: var(--muted); font-size: 12px; }
</style>
</head>
<body>

<div class="topbar">
  <div class="brand">
    <div class="logo">CB</div>
    <div>
      <h1>Claude-Bridge MCP 图形控制台</h1>
      <div class="sub" id="portableDirText">正在加载便携目录...</div>
    </div>
  </div>
  <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
    <span class="pill" id="serverStatusPill">● 本地网关运行中</span>
    <button class="btn btn-ghost" id="btnToggleConsole" onclick="toggleConsole()">🖥 隐藏后台黑框</button>
    <button class="btn btn-ghost" onclick="refreshState(true)">🔄 刷新</button>
    <button class="btn btn-danger" onclick="quitApp()">⏹ 退出程序</button>
  </div>
</div>

<div class="container">
  <div class="nav-tabs">
    <button class="tab-btn active" onclick="switchTab('wizard', this)">🚀 一键配对与 Tailscale 穿透</button>
    <button class="tab-btn" onclick="switchTab('settings', this)">📂 工作目录与系统设置</button>
    <button class="tab-btn" onclick="switchTab('assets', this)">🧩 Claude 技能与子 MCP (<span id="assetCountBadge">0</span>)</button>
    <button class="tab-btn" onclick="switchTab('logs', this)">📜 实时审计与运行日志</button>
  </div>

  <!-- TAB 1: WIZARD & TAILSCALE -->
  <div id="tab-wizard" class="tab-pane active">
    <div class="card">
      <div class="card-title">
        <span>三步接入 Google Gemini（内置 Tailscale Funnel 自动穿透流程）</span>
        <span class="pill off" id="tsBadge">检测中...</span>
      </div>

      <div class="step-grid">
        <!-- STEP 1: TAILSCALE FUNNEL -->
        <div class="step-box">
          <div class="step-hdr">
            <div><span class="step-num">1</span><b>开启公网 HTTPS 隧道（自带 Tailscale Funnel 托管）</b></div>
            <div style="display:flex;align-items:center;gap:8px;">
              <span class="muted">Funnel 端口:</span>
              <select id="tsPortSelect" style="width:auto;padding:5px 10px;">
                <option value="443">443 (默认推荐)</option>
                <option value="8443">8443</option>
                <option value="10000">10000</option>
              </select>
            </div>
          </div>
          <div class="muted" id="tsStatusMsg" style="margin-bottom:10px;">正在读取本机 Tailscale 状态...</div>

          <div id="tsEnableUrlAlert" style="display:none;background:#451a03;border:1px solid #d97706;padding:12px;border-radius:8px;margin-bottom:10px;font-size:13px;">
            <div style="color:#fde68a;font-weight:700;margin-bottom:6px;">🔑 首次使用需在 Tailscale 网页开启 Funnel 权限（仅需点 1 次）：</div>
            <a id="tsEnableUrlLink" href="#" target="_blank" class="btn btn-warn">👉 点此打开 Tailscale 授权页开启 Funnel</a>
            <span class="muted" style="display:block;margin-top:6px;">网页提示开启成功后，回到本窗口再点一次下方「一键开启 Tailscale Funnel」即可。</span>
          </div>

          <div style="display:flex;gap:8px;flex-wrap:wrap;">
            <button class="btn btn-ok" id="btnTsEnable" onclick="enableFunnel()">⚡ 一键开启 Tailscale Funnel 穿透</button>
            <button class="btn btn-ghost" id="btnTsDisable" onclick="disableFunnel()" style="display:none;">⏹ 关闭 Funnel 穿透</button>
            <button class="btn btn-warn" id="btnTsLogin" onclick="loginTailscale()" style="display:none;">🔑 一键登录 Tailscale</button>
            <a class="btn btn-ghost" id="btnTsDownload" href="https://tailscale.com/download/windows" target="_blank" style="display:none;">⬇ 下载安装 Tailscale</a>
          </div>
        </div>

        <!-- STEP 2: MCP URL -->
        <div class="step-box">
          <div class="step-hdr">
            <div><span class="step-num">2</span><b>复制专属 MCP 地址填入 Google Gemini</b></div>
          </div>
          <div class="muted">打开 Gemini 网页端：<b>自定义 → 关联应用 (Connected Apps) → + 自定义</b>，粘贴下方地址（Client ID / Secret 留空）：</div>
          <div class="url-box">
            <code id="mcpUrlDisplay">等待开启 Tailscale Funnel 或在设置页填写自定义隧道域名...</code>
            <button class="btn btn-ghost" onclick="copyText('mcpUrlDisplay', '已复制 MCP 地址！')">📋 复制地址</button>
          </div>
        </div>

        <!-- STEP 3: PAIRING PIN -->
        <div class="step-box">
          <div class="step-hdr">
            <div><span class="step-num">3</span><b>输入 6 位配对码 & 确认 Gemini 原生审批分组</b></div>
            <span class="muted">当前有效授权连接数：<b id="tokenCountText" style="color:#38bdf8;">0</b></span>
          </div>
          <div class="muted">点击下一步跳转到配对页时，输入下方 6 位数字即可永久绑定（刷新令牌不轮换，重启不断连）：</div>
          <div class="pin-row">
            <span class="pin-code" id="pinDisplay">------</span>
            <button class="btn btn-ghost" onclick="copyText('pinDisplay', '已复制 6 位配对码！')">📋 复制配对码</button>
            <button class="btn btn-ghost" onclick="rotatePin()">🎲 刷新配对码</button>
            <button class="btn btn-danger" onclick="revokeTokens()">断开全部已配对设备</button>
          </div>
        </div>
      </div>
    </div>

    <!-- GEMINI PERMISSION MATRIX -->
    <div class="card">
      <div class="card-title"><span>🛡 Google Gemini「关联应用 → 可执行的操作」原生审批对照</span></div>
      <div class="muted" style="margin-bottom:12px;">无需任何 Windows 桌面弹窗！所有越界审批直接在你的 Gemini 网页端或手机 App 聊天框内完成：</div>
      <div class="perm-cols">
        <div class="perm-box">
          <div style="font-weight:700;color:#86efac;margin-bottom:6px;">✅ 工作目录内免确认组（在 Gemini 设为「允许」）</div>
          <div class="muted" style="margin-bottom:8px;">仅限当前 <code id="currentWsInline">workspace_dir</code> 内部运行，0 弹窗秒级执行；一旦试图越界由服务端硬性拦截：</div>
          <span class="tag allow">env_bootstrap</span>
          <span class="tag allow">workspace_fs</span>
          <span class="tag allow">workspace_shell</span>
          <span class="tag allow">skill_hub</span>
          <span class="tag allow">sub_mcp</span>
          <span class="tag allow">batch_run</span>
        </div>
        <div class="perm-box">
          <div style="font-weight:700;color:#fde68a;margin-bottom:6px;">🔒 工作目录外审批组（在 Gemini 保持「始终询问」）</div>
          <div class="muted" style="margin-bottom:8px;">触及工作区外任何文件、命令或切换工作目录时调用，自动在 Gemini 聊天框弹出确认卡：</div>
          <span class="tag ask">external_fs</span>
          <span class="tag ask">external_shell</span>
          <span class="tag ask">external_sub_mcp</span>
          <span class="tag ask">workspace_switch</span>
        </div>
      </div>
    </div>
  </div>

  <!-- TAB 2: SETTINGS -->
  <div id="tab-settings" class="tab-pane">
    <div class="card">
      <div class="card-title"><span>📂 安全工作目录与便携运行设置（保存在同目录 config.json）</span></div>

      <div class="field">
        <label>免确认安全工作目录 (workspace_dir) —— 此目录内一切操作自动放行，目录外强制走 Gemini 聊天框审批：</label>
        <div class="input-row">
          <input type="text" id="cfgWorkspaceDir" placeholder="例如 D:\Projects\MyRepo">
          <button class="btn btn-ghost" onclick="pickFolder('cfgWorkspaceDir', '选择免确认安全工作目录')">📁 浏览选择文件夹...</button>
        </div>
      </div>

      <div class="field">
        <label>自定义公网 HTTPS 根域名 (public_url，可选) —— 使用内置 Tailscale Funnel 时留空即可自动识别；若改用 Cloudflare Tunnel / ngrok 可在此填入：</label>
        <input type="text" id="cfgPublicUrl" placeholder="留空则自动使用 Tailscale Funnel 域名或反向代理头">
      </div>

      <div class="field">
        <label>Claude Code 全局配置目录 (claude_config_dir，可选) —— 留空默认只读扫描 ~/.claude 与 ~/.claude.json：</label>
        <div class="input-row">
          <input type="text" id="cfgClaudeDir" placeholder="留空自动检测">
          <button class="btn btn-ghost" onclick="pickFolder('cfgClaudeDir', '选择 Claude 配置目录 (.claude)')">📁 浏览...</button>
        </div>
      </div>

      <div class="field">
        <label>自定义 tailscale.exe 路径 (可选，默认自动从 PATH 与 Program Files\Tailscale 检测)：</label>
        <input type="text" id="cfgTailscalePath" placeholder="留空自动检测">
      </div>

      <div class="checks">
        <label class="check-item"><input type="checkbox" id="chkAutoStartFunnel"> 启动 .exe 时自动开启 Tailscale Funnel</label>
        <label class="check-item"><input type="checkbox" id="chkAutoOpenGui"> 启动 .exe 时自动弹出本图形控制台</label>
        <label class="check-item"><input type="checkbox" id="chkReadonlyClaude"> 允许只读加载全局 ~/.claude 提示词与技能</label>
        <label class="check-item"><input type="checkbox" id="chkIsolateTemp"> 强制将子进程 TEMP 隔离在同目录 temp\（零 C 盘污染）</label>
      </div>

      <button class="btn btn-ok" onclick="saveSettings()">💾 保存全部设置（立即生效）</button>
    </div>
  </div>

  <!-- TAB 3: CLAUDE ASSETS -->
  <div id="tab-assets" class="tab-pane">
    <div class="card">
      <div class="card-title">
        <span>🧩 实时热发现的本地 Claude Code 生态资产</span>
        <button class="btn btn-ghost" onclick="refreshState(true)">🔄 重新扫描本地硬盘</button>
      </div>
      <div class="muted" style="margin-bottom:14px;">你在本地 Claude Code 中新增或修改任何 Skill、Plugin 或 .mcp.json / ~/.claude.json 服务，无需重启本程序即刻生效：</div>

      <h3 style="font-size:14px;margin:12px 0 8px;color:#38bdf8;">本地私有 Skills（平时仅暴露标题简介，按需加载防泄露）</h3>
      <div id="skillsList"></div>

      <h3 style="font-size:14px;margin:16px 0 8px;color:#38bdf8;">嵌套子 MCP 服务（通过 sub_mcp 动态代理调用）</h3>
      <div id="subMcpList"></div>

      <h3 style="font-size:14px;margin:16px 0 8px;color:#38bdf8;">已安装 Plugins</h3>
      <div id="pluginsList"></div>
    </div>
  </div>

  <!-- TAB 4: LOGS & AUDIT -->
  <div id="tab-logs" class="tab-pane">
    <div class="card">
      <div class="card-title">
        <span>🛡 最近安全边界审计记录 (logs/audit.jsonl)</span>
        <button class="btn btn-ghost" onclick="refreshState(true)">🔄 刷新日志</button>
      </div>
      <div id="auditList" class="log-box" style="max-height:220px;margin-bottom:16px;">暂无审计记录</div>

      <div class="card-title"><span>📜 实时服务运行日志 (logs/mcp-*.log)</span></div>
      <div id="serverLogsBox" class="log-box">正在加载日志...</div>
    </div>
  </div>
</div>

<div class="toast" id="toastBox"></div>

<script>
const ADMIN_TOKEN = "{{.CSRFToken}}";
let initializedForm = false;

function showToast(msg, isErr) {
  const el = document.getElementById('toastBox');
  el.textContent = msg;
  el.style.borderColor = isErr ? '#ef4444' : '#38bdf8';
  el.style.display = 'block';
  clearTimeout(window.__toastTimer);
  window.__toastTimer = setTimeout(() => { el.style.display = 'none'; }, 3600);
}

function switchTab(name, btn) {
  document.querySelectorAll('.tab-pane').forEach(p => p.classList.remove('active'));
  document.querySelectorAll('.tab-btn').forEach(b => b.classList.remove('active'));
  document.getElementById('tab-' + name).classList.add('active');
  if (btn) btn.classList.add('active');
}

async function apiPost(url, bodyObj) {
  const res = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Admin-Token': ADMIN_TOKEN },
    body: JSON.stringify(bodyObj || {})
  });
  return await res.json();
}

function copyText(elemId, okMsg) {
  const txt = document.getElementById(elemId).textContent.trim();
  if (!txt || txt.startsWith('等待') || txt === '------') {
    showToast('当前还没有可复制的内容', true);
    return;
  }
  navigator.clipboard.writeText(txt).then(() => showToast(okMsg));
}

function renderState(d) {
  if (!d) return;
  document.getElementById('portableDirText').textContent = '便携零污染目录: ' + d.base_dir;
  document.getElementById('pinDisplay').textContent = d.pin || '------';
  document.getElementById('tokenCountText').textContent = d.token_count || 0;
  document.getElementById('currentWsInline').textContent = (d.config && d.config.workspace_dir) || '';

  const btnCon = document.getElementById('btnToggleConsole');
  btnCon.textContent = d.console_visible ? '🖥 隐藏后台黑框' : '🖥 显示后台黑框';

  // Tailscale section
  const ts = d.tailscale || {};
  const badge = document.getElementById('tsBadge');
  document.getElementById('tsStatusMsg').textContent = ts.status_message || '';

  const btnEn = document.getElementById('btnTsEnable');
  const btnDis = document.getElementById('btnTsDisable');
  const btnLogin = document.getElementById('btnTsLogin');
  const btnDl = document.getElementById('btnTsDownload');
  const alertBox = document.getElementById('tsEnableUrlAlert');

  btnEn.style.display = 'none';
  btnDis.style.display = 'none';
  btnLogin.style.display = 'none';
  btnDl.style.display = 'none';
  alertBox.style.display = 'none';

  if (!ts.installed) {
    badge.className = 'pill off';
    badge.textContent = '未安装 Tailscale';
    btnDl.style.display = 'inline-flex';
  } else if (!ts.logged_in) {
    badge.className = 'pill warn';
    badge.textContent = 'Tailscale 待登录 (' + ts.backend_state + ')';
    btnLogin.style.display = 'inline-flex';
  } else if (ts.funnel_active) {
    badge.className = 'pill';
    badge.textContent = '🟢 Funnel 穿透已开启 (:' + ts.funnel_port + ')';
    btnDis.style.display = 'inline-flex';
  } else {
    badge.className = 'pill warn';
    badge.textContent = 'Tailscale 在线 (Funnel 未开启)';
    btnEn.style.display = 'inline-flex';
    if (ts.needs_enable_url) {
      alertBox.style.display = 'block';
      document.getElementById('tsEnableUrlLink').href = ts.needs_enable_url;
    }
  }

  const mcpEl = document.getElementById('mcpUrlDisplay');
  if (d.effective_mcp) {
    mcpEl.textContent = d.effective_mcp;
  } else {
    mcpEl.textContent = '等待开启 Tailscale Funnel 或在设置页填写自定义隧道域名...';
  }

  if (!initializedForm && d.config) {
    initializedForm = true;
    document.getElementById('cfgWorkspaceDir').value = d.config.workspace_dir || '';
    document.getElementById('cfgPublicUrl').value = d.config.public_url || '';
    document.getElementById('cfgClaudeDir').value = d.config.claude_config_dir || '';
    document.getElementById('cfgTailscalePath').value = d.config.tailscale_path || '';
    document.getElementById('tsPortSelect').value = String(d.config.tailscale_funnel_port || 443);
    document.getElementById('chkAutoStartFunnel').checked = !!d.config.auto_start_tailscale_funnel;
    document.getElementById('chkAutoOpenGui').checked = !!d.auto_open_gui;
    document.getElementById('chkReadonlyClaude').checked = !!d.config.allow_readonly_claude_home;
    document.getElementById('chkIsolateTemp').checked = !!d.config.isolate_temp_dir;
  }

  // Assets
  const skills = d.skills || [];
  const subs = d.sub_mcps || [];
  const plugins = d.plugins || [];
  document.getElementById('assetCountBadge').textContent = skills.length + subs.length + plugins.length;

  document.getElementById('skillsList').innerHTML = skills.length
    ? skills.map(s => '<div class="asset-item"><b>' + esc(s.name) + '</b> <span class="tag">' + esc(s.scope) + '</span><div class="muted">' + esc(s.description || '') + '</div></div>').join('')
    : '<div class="muted">暂未检测到本地 Skill</div>';

  document.getElementById('subMcpList').innerHTML = subs.length
    ? subs.map(m => '<div class="asset-item"><b>' + esc(m.name) + '</b> <span class="tag">' + esc(m.transport) + '</span> <span class="muted">来源: ' + esc(m.source) + '</span></div>').join('')
    : '<div class="muted">暂未检测到子 MCP 服务</div>';

  document.getElementById('pluginsList').innerHTML = plugins.length
    ? plugins.map(p => '<div class="asset-item"><b>' + esc(p.name) + '</b> <span class="tag">' + esc(p.scope) + '</span> <span class="muted">' + esc(p.description || '') + '</span></div>').join('')
    : '<div class="muted">暂未检测到插件</div>';

  // Audits & Logs
  const audits = d.recent_audits || [];
  document.getElementById('auditList').textContent = audits.length
    ? audits.map(a => '[' + a.timestamp + '] [' + a.approval_state + '] ' + a.tool + ' -> ' + a.target_summary + (a.error ? ' (ERR: ' + a.error + ')' : '')).join('\n')
    : '暂无工具调用审计记录';

  const logs = d.recent_logs || [];
  document.getElementById('serverLogsBox').textContent = logs.length ? logs.join('\n') : '暂无运行日志';
}

function esc(s) {
  return String(s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

async function refreshState(manual) {
  try {
    const res = await fetch('/admin/api/state');
    const d = await res.json();
    renderState(d);
    if (manual) showToast('状态已刷新');
  } catch (e) {
    document.getElementById('serverStatusPill').className = 'pill warn';
    document.getElementById('serverStatusPill').textContent = '● 服务连接已断开';
  }
}

async function enableFunnel() {
  const btn = document.getElementById('btnTsEnable');
  btn.disabled = true;
  btn.textContent = '⏳ 正在配置 Tailscale Funnel...';
  try {
    const port = parseInt(document.getElementById('tsPortSelect').value, 10) || 443;
    const d = await apiPost('/admin/api/tailscale/enable', { port });
    renderState(d);
    if (!d.ok && d.error) showToast(d.error, true);
    else if (d.message) showToast(d.message, false);
  } finally {
    btn.disabled = false;
    btn.textContent = '⚡ 一键开启 Tailscale Funnel 穿透';
  }
}

async function disableFunnel() {
  const d = await apiPost('/admin/api/tailscale/disable', {});
  renderState(d);
  showToast(d.message || '已关闭 Funnel', !d.ok);
}

async function loginTailscale() {
  const d = await apiPost('/admin/api/tailscale/login', {});
  renderState(d);
  showToast(d.message || d.error || '已触发登录', !d.ok);
}

async function rotatePin() {
  const d = await apiPost('/admin/api/oauth/rotate-pin', {});
  if (d.pin) document.getElementById('pinDisplay').textContent = d.pin;
  showToast(d.message || '已刷新配对码');
}

async function revokeTokens() {
  if (!confirm('确定要断开并吊销所有已配对的 Gemini 设备授权吗？')) return;
  const d = await apiPost('/admin/api/oauth/revoke', {});
  document.getElementById('tokenCountText').textContent = d.token_count || 0;
  showToast(d.message || '已吊销全部令牌');
}

async function pickFolder(inputId, title) {
  const cur = document.getElementById(inputId).value;
  showToast('正在打开 Windows 原生文件夹选择器...');
  const d = await apiPost('/admin/api/pick-folder', { title, initial_dir: cur });
  if (d.ok && d.path) {
    document.getElementById(inputId).value = d.path;
    showToast('已选择目录: ' + d.path);
  } else if (d.error) {
    showToast(d.error, true);
  }
}

async function saveSettings() {
  const payload = {
    workspace_dir: document.getElementById('cfgWorkspaceDir').value,
    public_url: document.getElementById('cfgPublicUrl').value,
    claude_config_dir: document.getElementById('cfgClaudeDir').value,
    tailscale_path: document.getElementById('cfgTailscalePath').value,
    tailscale_funnel_port: parseInt(document.getElementById('tsPortSelect').value, 10) || 443,
    auto_start_tailscale_funnel: document.getElementById('chkAutoStartFunnel').checked,
    auto_open_gui: document.getElementById('chkAutoOpenGui').checked,
    allow_readonly_claude_home: document.getElementById('chkReadonlyClaude').checked,
    isolate_temp_dir: document.getElementById('chkIsolateTemp').checked,
    hide_console_window: false
  };
  const d = await apiPost('/admin/api/save-config', payload);
  initializedForm = false;
  renderState(d);
  showToast(d.message || d.error || '保存完成', !d.ok);
}

async function toggleConsole() {
  const d = await apiPost('/admin/api/console/toggle', {});
  if (d.ok) {
    document.getElementById('btnToggleConsole').textContent = d.console_visible ? '🖥 隐藏后台黑框' : '🖥 显示后台黑框';
    showToast(d.message);
  }
}

async function quitApp() {
  if (!confirm('确定要停止 Claude-Bridge MCP 网关并退出程序吗？')) return;
  const d = await apiPost('/admin/api/app/quit', {});
  showToast(d.message || '已退出');
  setTimeout(() => { window.close(); }, 800);
}

refreshState(false);
setInterval(() => refreshState(false), 6000);
</script>
</body>
</html>`))
