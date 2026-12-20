package main

import (
	"html/template"
	"net/http"
	"strings"
)

var adminPageTmpl = template.Must(template.New("admin").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<title>Claude-Bridge MCP 本机控制台</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #0f172a; color: #e2e8f0; max-width: 880px; margin: 0 auto; padding: 28px 20px; }
  h1 { color: #38bdf8; font-size: 22px; margin-bottom: 4px; }
  .hint { color: #94a3b8; font-size: 13px; margin-bottom: 20px; }
  .card { background: #1e293b; border: 1px solid #334155; border-radius: 12px; padding: 20px; margin-bottom: 18px; }
  h2 { font-size: 16px; margin: 0 0 12px; color: #f8fafc; }
  .pin { font-size: 30px; font-weight: 700; letter-spacing: 6px; color: #38bdf8; background: #0f172a; display: inline-block; padding: 8px 18px; border-radius: 8px; border: 1px solid #334155; }
  label { display: block; font-size: 13px; color: #cbd5e1; margin: 10px 0 4px; }
  input[type="text"] { width: 100%; box-sizing: border-box; padding: 9px 12px; border-radius: 6px; border: 1px solid #475569; background: #0f172a; color: #f8fafc; font-size: 14px; }
  .btn { display: inline-block; padding: 8px 14px; border-radius: 6px; border: none; font-size: 13px; font-weight: 600; cursor: pointer; background: #0284c7; color: white; margin-top: 12px; margin-right: 8px; }
  .btn-danger { background: #b91c1c; }
  .btn-ok { background: #15803d; }
  .tag { display: inline-block; background: #0f172a; border: 1px solid #334155; border-radius: 6px; padding: 4px 10px; font-size: 12px; margin: 3px 4px 3px 0; }
  .msg { background: #064e3b; color: #a7f3d0; padding: 10px 14px; border-radius: 8px; margin-bottom: 16px; font-size: 13px; }
  .ticket { background: #0f172a; border-left: 4px solid #f59e0b; padding: 12px; border-radius: 6px; margin-bottom: 10px; font-size: 13px; }
</style>
</head>
<body>
  <h1>Claude-Bridge MCP 本机管理面板</h1>
  <div class="hint">仅限本机 (127.0.0.1) 访问，任何公网隧道流量均被强制拦截 (403)。所有配置与日志均保存在 .exe 同级目录：<code>{{.BaseDir}}</code></div>

  {{if .Flash}}<div class="msg">{{.Flash}}</div>{{end}}

  <div class="card">
    <h2>1. Gemini 配对信息 (OAuth 2.1)</h2>
    <div>本机 6 位配对码：<span class="pin">{{.PIN}}</span> &nbsp;（当前有效授权设备/刷新令牌数：<b>{{.TokenCount}}</b>）</div>
    <p style="font-size:13px;color:#94a3b8;margin:10px 0 6px;">在 Gemini 网页版打开 <b>设置 → 已连接的应用 (Connectors) → + 自定义 (+ Custom)</b>，填入您的 HTTPS 隧道地址 + <code>/mcp</code>（Client ID 与 Secret 留空），点击下一步并输入上方 6 位配对码即可。</p>
    <form method="POST" action="/admin" style="display:inline">
      <input type="hidden" name="action" value="rotate_pin">
      <button class="btn" type="submit">刷新配对码</button>
    </form>
    <form method="POST" action="/admin" style="display:inline">
      <input type="hidden" name="action" value="revoke_tokens">
      <button class="btn btn-danger" type="submit">断开并吊销全部授权</button>
    </form>
  </div>

  <div class="card">
    <h2>2. 待处理的越界审批请求 ({{len .PendingTickets}})</h2>
    {{if .PendingTickets}}
      {{range .PendingTickets}}
      <div class="ticket">
        <div><b>[{{.ID}}] 操作：</b>{{.Operation}}</div>
        <div><b>目标：</b><code>{{.Target}}</code></div>
        <div><b>原因：</b>{{.Reason}}</div>
        <form method="POST" action="/admin" style="display:inline">
          <input type="hidden" name="action" value="approve_ticket">
          <input type="hidden" name="ticket_id" value="{{.ID}}">
          <button class="btn btn-ok" type="submit">允许本次执行</button>
        </form>
        <form method="POST" action="/admin" style="display:inline">
          <input type="hidden" name="action" value="deny_ticket">
          <input type="hidden" name="ticket_id" value="{{.ID}}">
          <button class="btn btn-danger" type="submit">拒绝</button>
        </form>
      </div>
      {{end}}
    {{else}}
      <div style="color:#64748b;font-size:13px;">当前没有等待确认的工作区外操作。</div>
    {{end}}
  </div>

  <div class="card">
    <h2>3. 工作目录与连接设置 (自动写入同目录 config.json)</h2>
    <form method="POST" action="/admin">
      <input type="hidden" name="action" value="save_config">
      <label>安全工作目录 (workspace_dir) —— 此目录内一切操作免确认自动执行，目录外操作强制审批：</label>
      <input type="text" name="workspace_dir" value="{{.Config.WorkspaceDir}}" required>
      <label>公网 HTTPS 隧道根地址 (public_url，可选；留空则自动根据转发头识别，例如 https://mcp.yourdomain.com)：</label>
      <input type="text" name="public_url" value="{{.Config.PublicURL}}" placeholder="留空自动识别">
      <label>自定义 Claude 配置目录 (claude_config_dir，可选；留空则只读检测默认 ~/.claude)：</label>
      <input type="text" name="claude_config_dir" value="{{.Config.ClaudeConfigDir}}" placeholder="留空自动检测">
      <button class="btn" type="submit">保存设置（立即生效）</button>
    </form>
  </div>

  <div class="card">
    <h2>4. 实时发现的本地 Claude Code 生态资产（零配置热加载）</h2>
    <div style="margin-bottom:10px;font-size:13px;"><b>Skills ({{len .Skills}})：</b>
      {{if .Skills}}{{range .Skills}}<span class="tag">{{.Name}} ({{.Scope}})</span>{{end}}{{else}}<span style="color:#64748b">暂未检测到技能</span>{{end}}
    </div>
    <div style="margin-bottom:10px;font-size:13px;"><b>Plugins ({{len .Plugins}})：</b>
      {{if .Plugins}}{{range .Plugins}}<span class="tag">{{.Name}}</span>{{end}}{{else}}<span style="color:#64748b">暂未检测到插件</span>{{end}}
    </div>
    <div style="font-size:13px;"><b>嵌套子 MCP 服务 ({{len .SubMCPs}})：</b>
      {{if .SubMCPs}}{{range .SubMCPs}}<span class="tag">{{index . "name"}} [{{index . "transport"}}]</span>{{end}}{{else}}<span style="color:#64748b">暂未检测到子 MCP</span>{{end}}
    </div>
  </div>
</body>
</html>`))

func HandleLocalAdmin(
	paths *AppPaths,
	cfgMgr *ConfigManager,
	oauth *OAuthServer,
	guard *WorkspaceGuard,
	hub *ClaudeHub,
	submcp *SubMCPManager,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !IsDirectLoopbackRequest(r) {
			http.Error(w, "403 Forbidden: Local loopback access only", http.StatusForbidden)
			return
		}

		flash := ""
		if r.Method == http.MethodPost {
			_ = r.ParseForm()
			switch r.FormValue("action") {
			case "rotate_pin":
				oauth.RotatePIN()
				flash = "已生成新的 6 位配对码。"
			case "revoke_tokens":
				oauth.RevokeAllTokens()
				flash = "已吊销所有已连接设备的授权令牌。"
			case "approve_ticket":
				id := strings.TrimSpace(r.FormValue("ticket_id"))
				if guard.ResolveTicket(id, true) {
					flash = "已批准越界操作请求: " + id
				}
			case "deny_ticket":
				id := strings.TrimSpace(r.FormValue("ticket_id"))
				if guard.ResolveTicket(id, false) {
					flash = "已拒绝越界操作请求: " + id
				}
			case "save_config":
				cur := cfgMgr.Get()
				if ws := strings.TrimSpace(r.FormValue("workspace_dir")); ws != "" {
					cur.WorkspaceDir = ws
				}
				cur.PublicURL = strings.TrimRight(strings.TrimSpace(r.FormValue("public_url")), "/")
				cur.ClaudeConfigDir = strings.TrimSpace(r.FormValue("claude_config_dir"))
				if err := cfgMgr.Save(cur); err != nil {
					flash = "保存失败: " + err.Error()
				} else {
					flash = "配置已保存至同级目录 config.json 并立即生效！"
				}
			}
		}

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = adminPageTmpl.Execute(w, map[string]any{
			"BaseDir":        paths.BaseDir,
			"Flash":          flash,
			"PIN":            oauth.PairingPIN(),
			"TokenCount":     oauth.ActiveTokenCount(),
			"PendingTickets": guard.ListPendingTickets(),
			"Config":         cfgMgr.Get(),
			"Skills":         hub.ScanSkills(),
			"Plugins":        hub.ScanPlugins(),
			"SubMCPs":        submcp.ListServersSummary(),
		})
	}
}
