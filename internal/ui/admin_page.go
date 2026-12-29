package ui

import (
	"encoding/json"
	"html"
	"io"
	"strings"

	"github.com/x500x/local-mcp-go/internal/i18n"
)

// RenderAdminConsoleHTML renders the modern browser management console (/admin)
// that replaces the heavy Electron desktop app alongside the lightweight system tray.
func RenderAdminConsoleHTML(serverName, version, configuredLang, resolvedLang string) string {
	var sb strings.Builder
	sb.Grow(len(adminConsoleTemplate) + 4096)
	WriteAdminConsoleHTML(&sb, serverName, version, configuredLang, resolvedLang)
	return sb.String()
}

// WriteAdminConsoleHTML streams the /admin HTML directly to w without intermediate full-page string/[]byte copies.
func WriteAdminConsoleHTML(w io.Writer, serverName, version, configuredLang, resolvedLang string) {
	initJSON, _ := json.Marshal(i18n.InitPayload(configuredLang, resolvedLang))
	safeInitJSON := strings.ReplaceAll(string(initJSON), "</", `<\/`)
	replacer := strings.NewReplacer(
		"__HTML_LANG__", html.EscapeString(i18n.HTMLTag(resolvedLang)),
		"__PAGE_TITLE__", html.EscapeString(i18n.TLang(resolvedLang, "admin.page_title", serverName)),
		"__SERVER_NAME__", html.EscapeString(serverName),
		"__VERSION__", html.EscapeString(version),
		"__I18N_INIT__", safeInitJSON,
	)
	_, _ = replacer.WriteString(w, adminConsoleTemplate)
}

const adminConsoleTemplate = `<!doctype html>
<html lang="__HTML_LANG__">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>__PAGE_TITLE__</title>
<link rel="icon" type="image/png" id="pageFavicon" href="/favicon.png" />
<link rel="apple-touch-icon" href="/apple-touch-icon.png" />
<script>
window.localMcpI18n=__I18N_INIT__;
(function(){
  const saved = localStorage.getItem('localmcp-admin-theme') || localStorage.getItem('lmcp_ui_theme') || 'auto';
  if (saved === 'dark' || saved === 'light') document.documentElement.setAttribute('data-theme', saved);
  const base = location.pathname.replace(/\/admin\/?$/, '');
  window.__LMCP_BASE__ = base;
  if (!base) return;
  const rewrite = (u) => {
    if (typeof u !== 'string') return u;
    if (u.startsWith('/api/ui/') || u.startsWith('/assets/') || u === '/favicon.png' || u === '/apple-touch-icon.png' || u === '/icon.svg' || u === '/health') {
      return base + u;
    }
    return u;
  };
  const fav = document.getElementById('pageFavicon');
  if (fav) fav.href = base + '/favicon.png';
  const origFetch = window.fetch.bind(window);
  window.fetch = (input, init) => {
    if (typeof input === 'string') return origFetch(rewrite(input), init);
    return origFetch(input, init);
  };
  const OrigES = window.EventSource;
  if (typeof OrigES === 'function') {
    window.EventSource = function(url, cfg) {
      return new OrigES(rewrite(url), cfg);
    };
    window.EventSource.prototype = OrigES.prototype;
  }
})();
</script>
<style>
:root{
  color-scheme:light dark;
  --bg:#f8f9fa;--surface:#ffffff;--surface-2:#f1f3f5;--surface-3:#e2e8f0;
  --border:rgba(15,23,42,.08);--border-strong:rgba(15,23,42,.15);
  --text:#0f172a;--text-2:#475569;--text-3:#64748b;
  --accent:#0f172a;--accent-hover:#1e293b;--accent-fg:#ffffff;
  --focus:#2563eb;--ring:rgba(37,99,235,.22);--focus-soft:rgba(37,99,235,.09);
  --ok:#15803d;--ok-bg:rgba(22,163,74,.10);
  --warn:#b45309;--warn-bg:rgba(217,119,6,.11);
  --err:#dc2626;--err-bg:rgba(220,38,38,.09);--err-border:rgba(220,38,38,.24);
  --code-bg:#f1f5f9;
  --shadow-sm:0 1px 2px rgba(15,23,42,.04);
  --shadow-lg:0 14px 36px -10px rgba(15,23,42,.14),0 2px 6px rgba(15,23,42,.05);
  --radius:12px;--radius-sm:8px;
  --mono:"JetBrains Mono","Cascadia Code","SFMono-Regular",ui-monospace,Consolas,monospace;
  --sans:"Inter","Segoe UI Variable","SF Pro Text","PingFang SC","Hiragino Sans GB","Microsoft YaHei UI",-apple-system,BlinkMacSystemFont,sans-serif;
}
@media(prefers-color-scheme:dark){
  :root:not([data-theme="light"]){
    --bg:#0b0d10;--surface:#12161c;--surface-2:#191f28;--surface-3:#262f3d;
    --border:rgba(241,245,249,.08);--border-strong:rgba(241,245,249,.15);
    --text:#f1f5f9;--text-2:#94a3b8;--text-3:#64748b;
    --accent:#f8fafc;--accent-hover:#e2e8f0;--accent-fg:#0f172a;
    --focus:#3b82f6;--ring:rgba(59,130,246,.28);--focus-soft:rgba(59,130,246,.14);
    --ok:#4ade80;--ok-bg:rgba(34,197,94,.14);
    --warn:#fbbf24;--warn-bg:rgba(245,158,11,.15);
    --err:#f87171;--err-bg:rgba(248,113,113,.13);--err-border:rgba(248,113,113,.28);
    --code-bg:#0d1117;
    --shadow-sm:0 1px 2px rgba(0,0,0,.32);
    --shadow-lg:0 18px 44px -12px rgba(0,0,0,.64);
  }
}
:root[data-theme="dark"]{
  color-scheme:dark;
  --bg:#0b0d10;--surface:#12161c;--surface-2:#191f28;--surface-3:#262f3d;
  --border:rgba(241,245,249,.08);--border-strong:rgba(241,245,249,.15);
  --text:#f1f5f9;--text-2:#94a3b8;--text-3:#64748b;
  --accent:#f8fafc;--accent-hover:#e2e8f0;--accent-fg:#0f172a;
  --focus:#3b82f6;--ring:rgba(59,130,246,.28);--focus-soft:rgba(59,130,246,.14);
  --ok:#4ade80;--ok-bg:rgba(34,197,94,.14);
  --warn:#fbbf24;--warn-bg:rgba(245,158,11,.15);
  --err:#f87171;--err-bg:rgba(248,113,113,.13);--err-border:rgba(248,113,113,.28);
  --code-bg:#0d1117;
  --shadow-sm:0 1px 2px rgba(0,0,0,.32);
  --shadow-lg:0 18px 44px -12px rgba(0,0,0,.64);
}
:root[data-theme="light"]{color-scheme:light}
:is(button,a,input,textarea,.switch):focus-visible{outline:2px solid var(--focus);outline-offset:2px}
.input:focus-visible,.textarea:focus-visible{outline:none}

*{box-sizing:border-box}
html,body{height:100%}
body{
  margin:0;background:var(--bg);color:var(--text);
  font:14px/1.55 var(--sans);
  -webkit-font-smoothing:antialiased;text-rendering:optimizeLegibility;
}
.mono{font-family:var(--mono)}
.tnum{font-variant-numeric:tabular-nums}

/* App Shell */
.app{display:grid;grid-template-columns:236px minmax(0,1fr);min-height:100vh}
.sidebar{
  position:sticky;top:0;height:100vh;display:flex;flex-direction:column;
  background:var(--surface);border-right:1px solid var(--border);padding:16px 12px;
}
.brand{display:flex;align-items:center;gap:10px;padding:4px 8px 16px}
.mark{
  width:30px;height:30px;border-radius:8px;background:var(--accent);color:var(--accent-fg);
  display:grid;place-items:center;flex:none;
}
.brand-title{font-size:14px;font-weight:600;letter-spacing:-.015em;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.brand-ver{font-size:11.5px;color:var(--text-3);font-family:var(--mono)}
.nav{display:flex;flex-direction:column;gap:2px;flex:1;overflow-y:auto}
.nav-group{font-size:11px;font-weight:600;color:var(--text-3);padding:12px 10px 4px;letter-spacing:.03em;user-select:none}
.nav-group:first-child{padding-top:2px}
.nav-btn{
  position:relative;display:flex;align-items:center;gap:10px;width:100%;height:36px;padding:0 10px;
  border:0;border-radius:var(--radius-sm);background:transparent;color:var(--text-2);
  font:500 13.5px/1 var(--sans);cursor:pointer;text-align:left;transition:background .12s,color .12s;
}
.nav-btn:hover{background:var(--surface-2);color:var(--text)}
.nav-btn.active{background:var(--surface-2);color:var(--text);font-weight:600}
.nav-btn.active::before{content:"";position:absolute;left:0;top:8px;bottom:8px;width:3px;border-radius:0 3px 3px 0;background:var(--focus)}
.nav-btn svg{flex:none;opacity:.75}
.nav-btn.active svg{opacity:1}
.nav-badge{
  margin-left:auto;padding:1px 7px;border-radius:999px;font-size:11px;font-family:var(--mono);
  background:var(--surface-3);color:var(--text-2);
}
.side-foot{
  margin-top:auto;padding-top:12px;border-top:1px solid var(--border);
  display:flex;flex-direction:column;gap:8px;
}
.theme-seg{
  display:grid;grid-template-columns:repeat(3,1fr);gap:2px;padding:3px;
  background:var(--surface-2);border-radius:var(--radius-sm);border:1px solid var(--border);
}
.theme-seg button{
  height:26px;border:0;border-radius:6px;background:transparent;color:var(--text-3);
  font:500 12px var(--sans);cursor:pointer;transition:background .12s,color .12s;
}
.theme-seg button.active{background:var(--surface);color:var(--text);box-shadow:var(--shadow-sm)}
.lang-select{
  width:100%;height:30px;padding:0 8px;margin-bottom:8px;
  background:var(--surface-2);color:var(--text-2);
  border:1px solid var(--border);border-radius:var(--radius-sm);
  font:500 12px var(--sans);cursor:pointer;outline:none;
}
.lang-select:hover,.lang-select:focus{border-color:var(--border-strong);color:var(--text)}

/* Main Area */
.main-wrap{display:flex;flex-direction:column;min-width:0}
.topbar{
  position:sticky;top:0;z-index:20;height:56px;padding:0 28px;
  display:flex;align-items:center;justify-content:space-between;gap:16px;
  background:color-mix(in srgb, var(--bg) 86%, transparent);
  backdrop-filter:blur(10px);-webkit-backdrop-filter:blur(10px);
  border-bottom:1px solid var(--border);
}
.topbar-left{display:flex;align-items:center;gap:12px;min-width:0}
.page-title{font-size:15px;font-weight:600;letter-spacing:-.015em;margin:0}
.status-pill{
  display:inline-flex;align-items:center;gap:6px;padding:3px 9px;border-radius:999px;
  font-size:12px;font-weight:500;background:var(--ok-bg);color:var(--ok);white-space:nowrap;
}
.status-pill.offline{background:var(--err-bg);color:var(--err);border:1px solid var(--err-border)}
.status-dot{width:6px;height:6px;border-radius:50%;background:currentColor}
.shutdown-banner{
  display:none;align-items:center;gap:12px;padding:12px 16px;margin-bottom:16px;
  border-radius:var(--radius);background:var(--err-bg);border:1px solid var(--err-border);
  color:var(--err);font-size:13.5px;font-weight:500;
}
.shutdown-banner.show{display:flex}
.shutdown-banner svg{flex:none}
.shutdown-banner .sub{font-weight:400;color:var(--text-2);font-size:12.5px;margin-top:2px}
.topbar-right{display:flex;align-items:center;gap:8px;flex:none}

.content{width:100%;max-width:960px;margin:0 auto;padding:24px 28px 56px}
.section{display:none}
.section.active{display:block}
.sec-head{display:flex;align-items:flex-end;justify-content:space-between;gap:16px;margin-bottom:18px;flex-wrap:wrap}
.sec-head h2{margin:0;font-size:20px;font-weight:600;letter-spacing:-.025em}
.sec-head p{margin:4px 0 0;font-size:13.5px;color:var(--text-2)}

/* Metrics */
.metrics{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px;margin-bottom:20px}
.metric{
  background:var(--surface);border:1px solid var(--border);border-radius:var(--radius);
  padding:14px 16px;box-shadow:var(--shadow-sm);text-align:left;width:100%;color:inherit;font:inherit;
  transition:border-color .14s,transform .14s,box-shadow .14s;
}
.metric.clickable{cursor:pointer}
.metric.clickable:hover{border-color:var(--border-strong);transform:translateY(-1px);box-shadow:var(--shadow-lg)}
.metric-k{font-size:12px;color:var(--text-3);margin-bottom:6px;display:flex;align-items:center;justify-content:space-between}
.metric-k .arr{opacity:.45;transition:transform .14s,opacity .14s}
.metric.clickable:hover .arr{opacity:1;transform:translateX(2px)}
.metric-v{font-size:19px;font-weight:600;letter-spacing:-.02em;line-height:1.2}
.metric-s{font-size:12px;color:var(--text-3);margin-top:4px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}

/* Cards & Helpers */
.card{
  background:var(--surface);border:1px solid var(--border);border-radius:var(--radius);
  box-shadow:var(--shadow-sm);overflow:hidden;margin-bottom:16px;
}
.card.danger{border-color:var(--err-border)}
.card-h{
  padding:14px 18px;border-bottom:1px solid var(--border);
  display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;
}
.card-h h3{margin:0;font-size:14.5px;font-weight:600;letter-spacing:-.01em}
.card-h .sub{font-size:12.5px;color:var(--text-3)}
.card-b{padding:18px}
.hint-bar{
  margin-top:12px;padding:9px 12px;border-radius:var(--radius-sm);
  background:var(--surface-2);border:1px solid var(--border);
  display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;
  font-size:12.5px;color:var(--text-2);
}
.side-hint{font-size:11.5px;color:var(--text-3);display:flex;align-items:center;justify-content:center;gap:10px;padding:2px 4px}
.kbd{
  display:inline-block;padding:0 5px;border-radius:4px;border:1px solid var(--border-strong);
  background:var(--surface-2);font:500 11px/1.5 var(--mono);color:var(--text-2);
}

/* Buttons & Inputs */
.btn{
  height:34px;padding:0 13px;border:1px solid var(--border-strong);border-radius:var(--radius-sm);
  background:var(--surface);color:var(--text);font:500 13px/1 var(--sans);
  cursor:pointer;display:inline-flex;align-items:center;justify-content:center;gap:6px;
  text-decoration:none;white-space:nowrap;transition:background .12s,border-color .12s,opacity .12s;
}
.btn:hover{background:var(--surface-2)}
.btn:disabled{opacity:.48;cursor:not-allowed}
.btn.primary{background:var(--accent);color:var(--accent-fg);border-color:transparent}
.btn.primary:hover{background:var(--accent-hover)}
.btn.danger{color:var(--err);border-color:var(--err-border);background:transparent}
.btn.danger:hover{background:var(--err-bg)}
.btn.danger-solid{
  background:#dc2626;color:#ffffff;border-color:#b91c1c;
  box-shadow:0 1px 2px rgba(220,38,38,.22);
}
.btn.danger-solid:hover{background:#b91c1c;border-color:#991b1b}
.btn.danger-solid:focus-visible{outline:2px solid #ef4444;outline-offset:2px}
@media(prefers-color-scheme:dark){
  :root:not([data-theme="light"]) .btn.danger-solid{background:#dc2626;border-color:#ef4444;color:#ffffff}
  :root:not([data-theme="light"]) .btn.danger-solid:hover{background:#ef4444;border-color:#f87171}
}
:root[data-theme="dark"] .btn.danger-solid{background:#dc2626;border-color:#ef4444;color:#ffffff}
:root[data-theme="dark"] .btn.danger-solid:hover{background:#ef4444;border-color:#f87171}
.btn.copied{color:var(--ok);border-color:var(--ok);background:var(--ok-bg)}
.btn.sm{height:28px;padding:0 10px;font-size:12px}
.btn.icon{width:32px;padding:0}
.btn-group{display:flex;flex-wrap:wrap;gap:8px;align-items:center}

.input{
  width:100%;height:36px;padding:0 12px;border:1px solid var(--border-strong);border-radius:var(--radius-sm);
  background:var(--bg);color:var(--text);font:13.5px var(--sans);outline:none;
  transition:border-color .15s,box-shadow .15s;
}
.input.mono{font-family:var(--mono);font-size:13px}
.input:focus{border-color:var(--focus);box-shadow:0 0 0 3px var(--ring)}
.input-row{display:flex;gap:8px;align-items:center}

/* Endpoint Box */
.endpoint-box{
  display:flex;align-items:center;gap:8px;padding:10px 12px;
  background:var(--code-bg);border:1px solid var(--border);border-radius:var(--radius-sm);
  font:13px/1.4 var(--mono);word-break:break-all;
}
.endpoint-text{flex:1;min-width:0;user-select:all}

/* Segmented Tabs */
.tabs{
  display:inline-flex;gap:2px;padding:3px;background:var(--surface-2);
  border:1px solid var(--border);border-radius:var(--radius-sm);flex-wrap:wrap;
}
.tab{
  height:26px;padding:0 10px;border:0;border-radius:6px;background:transparent;color:var(--text-2);
  font:500 12px var(--sans);cursor:pointer;transition:background .12s,color .12s;
}
.tab.active{background:var(--surface);color:var(--text);box-shadow:var(--shadow-sm)}
.code-block{
  margin:12px 0 0;padding:14px;background:var(--code-bg);border:1px solid var(--border);
  border-radius:var(--radius-sm);font:12.5px/1.6 var(--mono);color:var(--text);
  overflow:auto;max-height:240px;white-space:pre;
}

/* QR */
.qr-wrap{
  display:flex;flex-direction:column;align-items:center;text-align:center;gap:12px;
}
.qr-frame{
  padding:10px;background:#ffffff;border-radius:10px;border:1px solid var(--border);
  display:inline-block;
}
.qr-frame img{display:block;width:152px;height:152px}

/* List Rows & Switches */
.row{
  display:flex;align-items:center;justify-content:space-between;gap:16px;
  padding:13px 0;border-bottom:1px solid var(--border);
}
.row:first-child{padding-top:2px}
.row:last-child{border-bottom:0;padding-bottom:2px}
.row-title{font-size:13.5px;font-weight:500;display:flex;align-items:center;gap:8px;flex-wrap:wrap}
.row-desc{font-size:12.5px;color:var(--text-3);margin-top:2px}
.tag{
  display:inline-flex;align-items:center;padding:1px 7px;border-radius:5px;
  font:500 11px var(--mono);background:var(--surface-2);color:var(--text-2);border:1px solid var(--border);
}
.tag.warn{background:var(--warn-bg);color:var(--warn);border-color:transparent}
.tag.ok{background:var(--ok-bg);color:var(--ok);border-color:transparent}
.tag.err{background:var(--err-bg);color:var(--err);border-color:transparent}
.tag.rec{background:var(--focus-soft);color:var(--focus);border-color:transparent}

.switch{
  position:relative;width:40px;height:22px;border-radius:999px;border:0;padding:0;flex:none;
  background:var(--surface-3);cursor:pointer;transition:background .18s;
}
.switch::after{
  content:"";position:absolute;top:2px;left:2px;width:18px;height:18px;border-radius:50%;
  background:#ffffff;box-shadow:0 1px 3px rgba(0,0,0,.22);transition:transform .18s;
}
.switch[aria-checked="true"]{background:var(--ok)}
.switch[aria-checked="true"]::after{transform:translateX(18px)}

/* Multi-node Skill Context Depth Slider (Thinking-Effort style) */
.depth-slider{
  --ds-color:var(--text-3);--ds-ring:rgba(100,116,139,.18);
  position:relative;width:188px;padding:4px 4px 3px;border-radius:var(--radius-sm);
  background:var(--surface-2);border:1px solid var(--border);
  user-select:none;-webkit-user-select:none;touch-action:none;cursor:pointer;flex:none;
  transition:border-color .15s,box-shadow .15s,background .15s;
}
.depth-slider:hover{border-color:var(--border-strong);background:var(--surface)}
.depth-slider:focus-visible{outline:2px solid var(--focus);outline-offset:2px}
.depth-slider.dragging{border-color:var(--ds-color);box-shadow:0 0 0 3px var(--ds-ring);background:var(--surface)}
.depth-slider[data-mode="disabled"]{--ds-color:var(--text-3);--ds-ring:rgba(100,116,139,.18)}
.depth-slider[data-mode="manual-only"]{--ds-color:var(--focus);--ds-ring:var(--ring)}
.depth-slider[data-mode="folded"],.depth-slider[data-mode="summary"]{--ds-color:var(--warn);--ds-ring:var(--warn-bg)}
.depth-slider[data-mode="expanded"]{--ds-color:var(--ok);--ds-ring:var(--ok-bg)}
.depth-track-wrap{position:relative;height:18px;margin:0}
.depth-rail{
  position:absolute;left:12.5%;right:12.5%;top:50%;height:3px;transform:translateY(-50%);
  border-radius:999px;background:var(--surface-3);overflow:hidden;
}
.depth-fill{
  height:100%;width:0%;background:var(--ds-color);border-radius:999px;
  transition:width .16s cubic-bezier(.2,.8,.2,1),background-color .16s;
}
.depth-slider[data-step="0"] .depth-fill{width:0%}
.depth-slider[data-step="1"] .depth-fill{width:33.333%}
.depth-slider[data-step="2"] .depth-fill{width:66.667%}
.depth-slider[data-step="2.5"] .depth-fill{width:83.333%}
.depth-slider[data-step="3"] .depth-fill{width:100%}
.depth-nodes{
  display:grid;grid-template-columns:repeat(4,1fr);height:100%;
  align-items:center;justify-items:center;position:relative;z-index:1;
}
.depth-dot{
  width:7px;height:7px;border-radius:50%;background:var(--surface);
  border:1.75px solid var(--border-strong);
  transition:background-color .15s,border-color .15s,transform .15s;
}
.depth-dot.lit{background:var(--ds-color);border-color:var(--ds-color)}
.depth-thumb{
  position:absolute;top:50%;left:12.5%;width:14px;height:14px;border-radius:50%;
  background:var(--surface);border:2.5px solid var(--ds-color);
  box-shadow:0 1px 3px rgba(0,0,0,.24);transform:translate(-50%,-50%);
  z-index:2;pointer-events:none;
  transition:left .16s cubic-bezier(.2,.8,.2,1),border-color .16s,transform .14s,box-shadow .14s;
}
.depth-slider[data-step="0"] .depth-thumb{left:12.5%}
.depth-slider[data-step="1"] .depth-thumb{left:37.5%}
.depth-slider[data-step="2"] .depth-thumb{left:62.5%}
.depth-slider[data-step="2.5"] .depth-thumb{left:75%;border-style:dashed}
.depth-slider[data-step="3"] .depth-thumb{left:87.5%}
.depth-slider:hover .depth-thumb,.depth-slider.dragging .depth-thumb{
  transform:translate(-50%,-50%) scale(1.14);
  box-shadow:0 0 0 4px var(--ds-ring),0 1px 3px rgba(0,0,0,.24);
}
.depth-slider.dragging .depth-fill,.depth-slider.dragging .depth-thumb{
  transition:width .06s linear,left .06s linear,border-color .12s,background-color .12s;
}
.depth-labels{
  display:grid;grid-template-columns:repeat(4,1fr);text-align:center;
  font-size:10.5px;line-height:1.15;color:var(--text-3);margin-top:1px;
}
.depth-lbl{padding:1px 0;white-space:nowrap;transition:color .14s}
.depth-lbl.active{color:var(--ds-color);font-weight:600}
.depth-slider[data-mode="disabled"] .depth-lbl.active{color:var(--text-2)}
.tag-reset{
  cursor:pointer;font-family:var(--mono);padding:1px 7px;line-height:1.4;
  transition:background .12s,border-color .12s,color .12s;
}
.tag-reset:hover{border-color:var(--focus);background:var(--focus-soft)}

/* Engines Grid */
.engines-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(175px,1fr));gap:10px}
.engine-item{
  padding:10px 12px;border:1px solid var(--border);border-radius:var(--radius-sm);
  background:var(--bg);display:flex;align-items:center;justify-content:space-between;gap:8px;
}
.engine-name{font-size:13px;font-weight:500}

/* Tunnel Providers Grid */
.provider-grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:10px}
@media(max-width:640px){.provider-grid{grid-template-columns:1fr}}
.provider-card{
  text-align:left;width:100%;padding:13px 14px;border:1px solid var(--border);border-radius:var(--radius-sm);
  background:var(--bg);color:var(--text);cursor:pointer;display:flex;flex-direction:column;gap:5px;
  transition:border-color .14s,background .14s,box-shadow .14s;
}
.provider-card:hover{border-color:var(--border-strong);background:var(--surface-2)}
.provider-card.selected{border-color:var(--focus);box-shadow:0 0 0 2px var(--ring);background:var(--surface)}
.provider-top{display:flex;align-items:center;justify-content:space-between;gap:8px}
.provider-name{font-size:13.5px;font-weight:600}
.provider-desc{font-size:12px;color:var(--text-3);line-height:1.45}
.form-grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px;margin-top:14px}
@media(max-width:640px){.form-grid{grid-template-columns:1fr}}
.plan-grid-2{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:14px}
.plan-state-grid{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px;margin-top:12px}
.plan-state-item{padding:8px 10px;border-radius:var(--radius-sm);border:1px solid var(--border);background:var(--bg);font-size:12px;line-height:1.45}
.plan-state-item .st-k{font-family:var(--mono);font-size:11.5px;font-weight:600;color:var(--text);margin-bottom:2px}
.plan-state-item .st-v{color:var(--text-3)}
.plan-var-chip{display:inline-flex;align-items:center;gap:5px;padding:3px 9px;border-radius:6px;border:1px solid var(--border-strong);background:var(--surface-2);color:var(--text-2);font:500 11.5px var(--mono);cursor:pointer;transition:all .12s}
.plan-var-chip:hover{border-color:var(--focus);color:var(--focus);background:var(--focus-soft)}
.plan-pill-wrap{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}
.plan-pill{display:inline-flex;align-items:center;gap:4px;padding:3px 9px;border-radius:999px;border:1px solid var(--border);background:var(--surface-2);color:var(--text-2);font:500 11.5px var(--mono);cursor:pointer;transition:all .12s}
.plan-pill:hover{border-color:var(--border-strong);color:var(--text)}
.plan-pill.active{background:var(--focus-soft);color:var(--focus);border-color:var(--focus)}
@media(max-width:760px){.plan-grid-2{grid-template-columns:1fr}.plan-state-grid{grid-template-columns:repeat(2,minmax(0,1fr))}}
@media(max-width:520px){.plan-state-grid{grid-template-columns:1fr}}
.field-label{display:block;font-size:12.5px;font-weight:500;color:var(--text-2);margin-bottom:5px}
.spin{width:13px;height:13px;border:2px solid currentColor;border-right-color:transparent;border-radius:50%;animation:sp .6s linear infinite;display:inline-block}
@keyframes sp{to{transform:rotate(360deg)}}
.textarea{
  width:100%;min-height:180px;padding:12px;border:1px solid var(--border-strong);border-radius:var(--radius-sm);
  background:var(--bg);color:var(--text);font:13px/1.6 var(--mono);resize:vertical;outline:none;
}
.textarea:focus{border-color:var(--focus);box-shadow:0 0 0 3px var(--ring)}
.preset-icons{display:flex;gap:10px;flex-wrap:wrap}
.preset-icon{
  padding:8px 12px;border:1px solid var(--border);border-radius:var(--radius-sm);background:var(--bg);
  color:var(--text);cursor:pointer;display:flex;align-items:center;gap:8px;font:500 12.5px var(--sans);
}
.preset-icon:hover{background:var(--surface-2)}
.preset-icon.active{border-color:var(--focus);box-shadow:0 0 0 2px var(--ring)}
.preset-icon img{width:20px;height:20px;border-radius:4px}
.skill-scroll{max-height:520px;overflow:auto}
.chip-bar{display:flex;gap:6px;flex-wrap:wrap;margin-bottom:12px}
.chip{
  display:inline-flex;align-items:center;gap:5px;padding:4px 10px;border-radius:999px;
  border:1px solid var(--border);background:var(--bg);color:var(--text-2);
  font:500 12px var(--sans);cursor:pointer;transition:all .12s;
}
.chip:hover{background:var(--surface-2);color:var(--text)}
.chip.active{background:var(--accent);color:var(--accent-fg);border-color:var(--accent)}
.mcp-card{
  padding:12px 14px;border:1px solid var(--border);border-left:3px solid var(--border-strong);
  border-radius:var(--radius-sm);margin-bottom:10px;background:var(--surface);transition:border-color .15s;
}
.mcp-card.st-connected{border-left-color:var(--ok)}
.mcp-card.st-error{border-left-color:var(--err)}
.mcp-card.st-connecting{border-left-color:var(--warn)}
.mcp-card.st-offline{border-left-color:var(--text-3);opacity:.92}
.mcp-card.st-disabled{border-left-color:var(--text-3);opacity:.82}
.dropzone{
  border:1.5px dashed var(--border-strong);border-radius:var(--radius-sm);
  padding:24px 16px;text-align:center;background:var(--bg);cursor:pointer;
  transition:border-color .15s,background .15s;
}
.dropzone:hover,.dropzone.dragover{border-color:var(--focus);background:var(--surface-2)}
.dropzone.disabled{opacity:.65;cursor:default;border-style:solid}
.dropzone.disabled:hover{border-color:var(--border-strong);background:var(--bg)}
.file-row{
  display:flex;align-items:center;justify-content:space-between;gap:10px;
  padding:9px 10px;border-bottom:1px solid var(--border);font-size:13px;
}
.file-row:last-child{border-bottom:0}
.file-row:hover{background:var(--surface-2)}
.file-main{display:flex;align-items:center;gap:9px;min-width:0;flex:1}
.file-name{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.file-meta{font-size:12px;color:var(--text-3);flex:none;white-space:nowrap}
.skill-preview-pre{
  margin:0;padding:12px;border:1px solid var(--border);border-radius:var(--radius-sm);
  background:var(--bg);font:12.5px/1.6 var(--mono);white-space:pre-wrap;word-break:break-word;
  max-height:60vh;overflow:auto;
}

/* Audit Table */
.toolbar{display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:14px}
.toolbar .input{flex:1;min-width:180px;max-width:300px;height:32px}
.table-wrap{border:1px solid var(--border);border-radius:var(--radius-sm);overflow:auto;max-height:460px}
table{width:100%;border-collapse:collapse;font-size:13px}
th{
  position:sticky;top:0;background:var(--surface-2);color:var(--text-3);
  font-weight:500;font-size:12px;text-align:left;padding:9px 12px;border-bottom:1px solid var(--border);
}
td{padding:9px 12px;border-bottom:1px solid var(--border);vertical-align:middle}
tr:last-child td{border-bottom:0}
tr:hover td{background:var(--surface-2)}
.empty{padding:36px 16px;text-align:center;color:var(--text-3);font-size:13px}

/* Toast */
.toasts{position:fixed;right:20px;bottom:20px;z-index:100;display:flex;flex-direction:column;gap:8px;pointer-events:none}
.toast{
  pointer-events:auto;padding:10px 14px;border-radius:var(--radius-sm);
  background:var(--accent);color:var(--accent-fg);font-size:13px;font-weight:500;
  box-shadow:var(--shadow-lg);display:flex;align-items:center;gap:8px;
  animation:fadeUp .18s ease-out;
}
.toast.err{background:var(--err);color:#fff}
@keyframes fadeUp{from{opacity:0;transform:translateY(8px)}to{opacity:1;transform:translateY(0)}}

/* Modal */
.modal-backdrop{
  position:fixed;inset:0;z-index:90;background:rgba(9,9,11,.55);
  backdrop-filter:blur(4px);display:none;align-items:center;justify-content:center;padding:20px;
}
.modal-backdrop.open{display:flex}
.modal{
  width:min(440px,100%);background:var(--surface);border:1px solid var(--border-strong);
  border-radius:var(--radius);box-shadow:var(--shadow-lg);overflow:hidden;
  animation:modalIn .16s cubic-bezier(.16,1,.3,1);
}
@keyframes modalIn{from{opacity:0;transform:scale(.97) translateY(4px)}to{opacity:1;transform:none}}
.modal.wide{width:min(600px,100%)}
.dir-list{
  border:1px solid var(--border);border-radius:var(--radius-sm);background:var(--bg);
  max-height:290px;overflow-y:auto;margin-top:10px;
}
.dir-row{
  display:flex;align-items:center;gap:10px;width:100%;padding:9px 12px;border:0;border-bottom:1px solid var(--border);
  background:transparent;color:var(--text);font:13px var(--sans);text-align:left;cursor:pointer;transition:background .1s;
}
.dir-row:last-child{border-bottom:0}
.dir-row:hover{background:var(--surface-2)}
.dir-row .dir-name{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.dir-row .dir-hint{font-size:11.5px;color:var(--text-3);flex:none}
.kv-label{font-size:12px;font-weight:500;color:var(--text-3);margin:0 0 6px}
.modal-b{padding:20px}
.modal-head{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:8px}
.modal-head h3{margin:0}
.modal-close{
  width:28px;height:28px;border:0;border-radius:6px;background:transparent;color:var(--text-3);
  font-size:18px;line-height:1;cursor:pointer;display:grid;place-items:center;flex:none;
}
.modal-close:hover{background:var(--surface-2);color:var(--text)}
.modal-b h3{margin:0 0 8px;font-size:16px;font-weight:600}
.modal-b p{margin:0;font-size:13.5px;color:var(--text-2);line-height:1.55}
.modal-f{
  padding:12px 20px;background:var(--surface-2);border-top:1px solid var(--border);
  display:flex;justify-content:flex-end;gap:8px;
}

/* Mobile */
.mobile-nav{display:none}
.mobile-only{display:none}
@media(max-width:860px){
  .app{grid-template-columns:1fr}
  .sidebar{display:none}
  .mobile-only{display:inline-flex}
  .topbar{padding:0 14px;gap:8px}
  .content{padding:16px 14px 48px}
  .metrics{grid-template-columns:repeat(2,minmax(0,1fr))}
  .grid-2{grid-template-columns:1fr}
  .mobile-nav{
    display:flex;gap:4px;overflow-x:auto;padding:8px 14px;
    background:var(--surface);border-bottom:1px solid var(--border);
    -webkit-overflow-scrolling:touch;
  }
  .mobile-nav .nav-btn{width:auto;flex:none;height:32px;padding:0 12px;font-size:13px}
}
@media(max-width:560px){
  .status-pill,.hide-sm{display:none!important}
  .input-row{flex-wrap:wrap}
  .input-row .input{min-width:0;flex:1 1 180px}
  .endpoint-box{flex-wrap:wrap}
  .endpoint-text{flex:1 1 100%}
  .row{flex-wrap:wrap;gap:10px}
  .depth-slider{width:168px}
}
</style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand">
      <div class="mark">
        <img id="brandIcon" src="/favicon.png" alt="LocalMCP" style="width:100%;height:100%;border-radius:inherit;display:block" />
      </div>
      <div style="min-width:0">
        <div class="brand-title" id="sideName">__SERVER_NAME__</div>
        <div class="brand-ver">v__VERSION__</div>
      </div>
    </div>
    <nav class="nav" id="sideNav">
      <div class="nav-group">核心</div>
      <button class="nav-btn active" data-sec="overview">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="7" height="9" x="3" y="3" rx="1"/><rect width="7" height="5" x="14" y="3" rx="1"/><rect width="7" height="9" x="14" y="12" rx="1"/><rect width="7" height="5" x="3" y="16" rx="1"/></svg>
        <span>概览与接入</span>
      </button>
      <button class="nav-btn" data-sec="tunnel">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/></svg>
        <span>公网隧道</span>
        <span class="nav-badge" id="navTunnelBadge">本地</span>
      </button>
      <button class="nav-btn" data-sec="files">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="17 8 12 3 7 8"/><line x1="12" y1="3" x2="12" y2="15"/></svg>
        <span>文件传输</span>
        <span class="nav-badge tnum" id="navFilesCount">0</span>
      </button>
      <div class="nav-group">安全与边界</div>
      <button class="nav-btn" data-sec="roots">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>
        <span>授权目录</span>
        <span class="nav-badge tnum" id="navRootCount">-</span>
      </button>
      <button class="nav-btn" data-sec="permissions">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10"/></svg>
        <span>权限控制</span>
        <span class="nav-badge tnum" id="navPermCount">-</span>
      </button>
      <button class="nav-btn" data-sec="masking">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="11" width="18" height="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg>
        <span>隐私脱敏</span>
        <span class="nav-badge" id="navMaskBadge">关</span>
      </button>
      <button class="nav-btn" data-sec="settings">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>
        <span>服务与安全</span>
      </button>
      <div class="nav-group">扩展与监控</div>
      <button class="nav-btn" data-sec="mcp">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2v4"/><path d="M12 18v4"/><path d="M4.93 4.93l2.83 2.83"/><path d="M16.24 16.24l2.83 2.83"/><path d="M2 12h4"/><path d="M18 12h4"/><path d="M4.93 19.07l2.83-2.83"/><path d="M16.24 7.76l2.83-2.83"/><circle cx="12" cy="12" r="3"/></svg>
        <span>外部 MCP</span>
        <span class="nav-badge tnum" id="navMcpCount">0</span>
      </button>
      <button class="nav-btn" data-sec="skills">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="12 2 2 7 12 12 22 7 12 2"/><polyline points="2 17 12 22 22 17"/><polyline points="2 12 12 17 22 12"/></svg>
        <span>技能与规则</span>
        <span class="nav-badge tnum" id="navSkillCount">0</span>
      </button>
      <button class="nav-btn" data-sec="planmode">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 11l3 3L22 4"/><path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11"/></svg>
        <span>规划门禁</span>
        <span class="nav-badge" id="navPlanBadge">关</span>
      </button>
      <button class="nav-btn" data-sec="logs">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6"/><path d="M16 13H8"/><path d="M16 17H8"/><path d="M10 9H8"/></svg>
        <span>审计日志</span>
        <span class="nav-badge tnum" id="navLogCount">0</span>
      </button>
    </nav>
    <div class="side-foot">
      <select id="langSelect" class="lang-select" aria-label="界面语言" onchange="setUILanguage(this.value)"></select>
      <div class="theme-seg" id="themeSeg">
        <button data-theme="light">浅色</button>
        <button data-theme="auto">自动</button>
        <button data-theme="dark">深色</button>
      </div>
      <div class="side-hint"><span><span class="kbd">/</span> 搜索</span><span><span class="kbd">Esc</span> 关闭弹窗</span></div>
    </div>
  </aside>

  <div class="main-wrap">
    <header class="topbar">
      <div class="topbar-left">
        <h1 class="page-title" id="topTitle">概览与接入</h1>
        <span class="status-pill" id="serverStatusPill"><span class="status-dot"></span><span id="serverStatusText">运行中</span></span>
      </div>
      <div class="topbar-right">
        <span class="tag hide-sm" id="saveStatusTag" title="所有修改会自动持久化到 .env，按 Ctrl+S 可立即强制保存">自动保存</span>
        <button class="btn sm" id="topToggleWindowBtn" style="display:none" onclick="toggleHideWindow()" title="隐藏或显示 Windows 运行窗口">
          <span id="topToggleWindowText">隐藏窗口</span>
        </button>
        <button class="btn icon sm mobile-only" id="mobileThemeBtn" onclick="cycleTheme()" title="切换浅色 / 深色主题">◐</button>
        <button class="btn sm hide-sm" onclick="reloadCfg()" title="从磁盘 .env 重新加载配置">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 0 0-9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M3 12a9 9 0 0 0 9 9 9.75 9.75 0 0 0 6.74-2.74L21 16"/><path d="M16 16h5v5"/></svg>
          <span>热重载</span>
        </button>
        <button class="btn sm danger-solid" id="topShutdownBtn" onclick="confirmShutdownClient()" title="立即关闭 LocalMCP 客户端并停止服务">
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M18.36 6.64a9 9 0 1 1-12.73 0"/><line x1="12" y1="2" x2="12" y2="12"/></svg>
          <span id="topShutdownText">关闭客户端</span>
        </button>
      </div>
    </header>

    <div id="adminSyncLostBanner" style="display:none;padding:10px 18px;background:var(--err-bg);border-bottom:1px solid var(--err-border);color:var(--err);font-size:13px;line-height:1.5">
      <strong id="adminSyncLostTitle">与管理服务的连接已中断</strong>
      <span id="adminSyncLostDetail" style="margin-left:8px">正在尝试恢复连接，隧道当前状态未知。</span>
    </div>

    <div class="mobile-nav" id="mobileNav">
      <button class="nav-btn active" data-sec="overview">概览</button>
      <button class="nav-btn" data-sec="tunnel">公网隧道</button>
      <button class="nav-btn" data-sec="files">文件传输</button>
      <button class="nav-btn" data-sec="roots">目录</button>
      <button class="nav-btn" data-sec="permissions">权限</button>
      <button class="nav-btn" data-sec="masking">脱敏</button>
      <button class="nav-btn" data-sec="settings">安全</button>
      <button class="nav-btn" data-sec="mcp">外部 MCP</button>
      <button class="nav-btn" data-sec="skills">技能</button>
      <button class="nav-btn" data-sec="planmode">规划门禁</button>
      <button class="nav-btn" data-sec="logs">日志</button>
    </div>

    <main class="content">
      <div class="shutdown-banner" id="shutdownBanner" role="alert">
        <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="M18.36 6.64a9 9 0 1 1-12.73 0"/><line x1="12" y1="2" x2="12" y2="12"/></svg>
        <div>
          <div id="shutdownBannerTitle">LocalMCP 客户端已关闭</div>
          <div class="sub" id="shutdownBannerDesc">本地 MCP 服务与公网隧道已停止。如需继续使用，请重新点击应用图标启动。</div>
        </div>
      </div>
      <!-- 1. Overview -->
      <section class="section active" id="sec-overview">
        <div class="sec-head">
          <div>
            <h2>概览与接入</h2>
            <p>管理 MCP 接入地址、鉴权密钥与客户端配置。</p>
          </div>
          <span class="tag mono" id="deviceIdTag">device: ...</span>
        </div>

        <div class="metrics">
          <button type="button" class="metric clickable" onclick="switchSection('tunnel')">
            <div class="metric-k"><span>接入模式</span><span class="arr">→</span></div>
            <div class="metric-v tnum" id="mPort">--</div>
            <div class="metric-s" id="mMode">--</div>
          </button>
          <button type="button" class="metric clickable" onclick="switchSection('permissions')">
            <div class="metric-k"><span>权限级别</span><span class="arr">→</span></div>
            <div class="metric-v tnum" id="mPerms">--</div>
            <div class="metric-s" id="mPermLevel">点击切换只读 / 开发 / 全控</div>
          </button>
          <button type="button" class="metric clickable" onclick="switchSection('roots')">
            <div class="metric-k"><span>授权目录</span><span class="arr">→</span></div>
            <div class="metric-v tnum" id="mRoots">--</div>
            <div class="metric-s">文件与终端访问范围</div>
          </button>
          <button type="button" class="metric clickable" onclick="switchSection('logs')">
            <div class="metric-k"><span>运行时长</span><span class="arr">→</span></div>
            <div class="metric-v tnum" id="mUptime">--</div>
            <div class="metric-s" id="mPlatform">Go Runtime</div>
          </button>
        </div>

        <div>
          <div class="card">
            <div class="card-h">
              <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                <h3>快速接入</h3>
                <span class="tag" id="overviewModeBadge">仅本地</span>
              </div>
              <span class="sub">Streamable HTTP · JSON-RPC 2.0</span>
            </div>
            <div class="card-b">
              <div class="kv-label">MCP 接入地址</div>
              <div class="endpoint-box">
                <div class="endpoint-text" id="mcpUrlText">加载中...</div>
                <button class="btn icon sm reveal-eye-btn" id="revealBtn" onclick="toggleReveal()" title="显示或隐藏密钥" aria-pressed="false">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>
                </button>
                <button class="btn sm primary" id="copyUrlBtn" onclick="copyMcpUrl(this)">复制地址</button>
              </div>
              <div class="kv-label" style="margin-top:12px">连接鉴权密钥 (Secret Key)</div>
              <div class="endpoint-box">
                <div class="endpoint-text" id="overviewSecretText">••••••••••••••••</div>
                <button class="btn sm" onclick="copyText(state.data?.secretKey || '', '已复制连接鉴权密钥', this)">复制</button>
                <button class="btn sm" onclick="openSecretModal()">修改 / 重置</button>
              </div>
              <div class="hint-bar" id="overviewLocalHint" style="display:none">
                <span>当前仅允许本机回环访问。需要从手机、云端或远程客户端接入？</span>
                <button type="button" class="btn sm primary" onclick="switchSection('tunnel')">开启公网隧道 →</button>
              </div>
            </div>
          </div>

          <div class="card">
            <div class="card-h">
              <h3>客户端配置片段</h3>
              <div class="tabs" id="snippetTabs">
                <button class="tab active" data-snip="gemini">Google Gemini (推荐)</button>
                <button class="tab" data-snip="claude">Claude / Cursor</button>
                <button class="tab" data-snip="stdio">本地 stdio</button>
                <button class="tab" data-snip="generic">通用 MCP</button>
                <button class="tab" data-snip="curl">curl 测试</button>
              </div>
            </div>
            <div class="card-b">
              <pre class="code-block" id="snippetCode">加载中...</pre>
              <div class="btn-group" style="margin-top:12px">
                <button class="btn sm primary" onclick="copySnippet(this)">复制配置（自动含完整密钥）</button>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 1.5 Public Tunnel -->
      <section class="section" id="sec-tunnel">
        <div class="sec-head">
          <div>
            <h2>公网隧道</h2>
            <p>将本机 MCP 服务安全暴露到公网 HTTPS，支持 8 种隧道模式在线切换。</p>
          </div>
          <span class="tag" id="tunnelStatusTag">仅本地模式</span>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>当前隧道状态</h3>
            <span class="sub" id="tunnelProviderSub">未启用公网穿透</span>
          </div>
          <div class="card-b">
            <div id="tunnelConnectedBox" style="display:none">
              <div class="field-label">公网访问地址</div>
              <div class="endpoint-box">
                <div class="endpoint-text" id="tunnelPublicUrl">-</div>
                <button class="btn sm" onclick="copyText(state.data?.tunnel?.publicUrl || '', '已复制公网地址', this)">复制</button>
              </div>
              <div class="btn-group" style="margin-top:12px">
                <button class="btn primary" onclick="copyMcpUrl(this)">复制公网 MCP 地址</button>
                <button class="btn danger" id="tunnelStopBtn" onclick="stopTunnel()">断开隧道</button>
              </div>
            </div>
            <div id="tunnelLocalHint" style="font-size:13.5px;color:var(--text-2);line-height:1.55">
              当前仅监听本机回环地址（127.0.0.1）。在下方选择任意隧道方式并点击「开启公网隧道」，即可获取 HTTPS 公网地址。
            </div>
            <div id="tunnelLiveMeta" style="display:none;margin-top:10px;padding:8px 10px;border-radius:var(--radius-sm);background:var(--surface-2);border:1px solid var(--border);font-size:12.5px;color:var(--text-2);display:none;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap">
              <span id="tunnelLiveMetaText"></span>
              <button type="button" class="btn sm primary" id="tunnelRetryNowBtn" style="display:none" onclick="retryTunnelNow()">立即重试</button>
            </div>
            <div id="tunnelDownloadWrap" style="display:none;margin-top:12px">
              <div style="height:6px;border-radius:999px;background:var(--border);overflow:hidden">
                <div id="tunnelDownloadBar" style="height:100%;width:0%;background:var(--focus);transition:width .2s"></div>
              </div>
              <div id="tunnelDownloadText" class="row-desc mono" style="margin-top:6px;font-size:12.5px"></div>
            </div>
            <div id="tunnelErrorBox" style="display:none;margin-top:12px;padding:10px 12px;border-radius:var(--radius-sm);border:1px solid var(--err-border);background:var(--err-bg);color:var(--err);font-size:13px;white-space:pre-wrap;word-break:break-word;line-height:1.55"></div>
            <div id="tunnelWarningBox" style="display:none;margin-top:12px;padding:10px 12px;border-radius:var(--radius-sm);border:1px solid rgba(217,119,6,.32);background:var(--warn-bg);color:var(--warn);font-size:13px;white-space:pre-wrap;word-break:break-word;line-height:1.55"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>选择隧道提供方</h3>
            <span class="sub">自动检测本机已安装的客户端</span>
          </div>
          <div class="card-b">
            <div class="provider-grid" id="tunnelProviderGrid"></div>

            <div id="tunnelParamsCF" class="form-grid" style="display:none">
              <div>
                <label class="field-label" for="cfTokenInput">Cloudflare Tunnel Token <span class="tag ok" id="cfTokenSavedTag" style="display:none;margin-left:6px">已保存</span></label>
                <input id="cfTokenInput" class="input mono tunnel-auto-input" type="password" placeholder="粘贴 eyJ... 或完整 cloudflared service install 命令（留空保持已保存值）" autocomplete="off" />
              </div>
              <div>
                <label class="field-label" for="cfHostInput">自定义域名 (Hostname)</label>
                <input id="cfHostInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 mcp.example.com" />
              </div>
              <div style="grid-column:1/-1;font-size:12.5px;color:var(--text-2);line-height:1.6;padding:8px 10px;border-radius:var(--radius-sm);background:var(--surface-2);border:1px solid var(--border)">
                Token 模式由 Cloudflare Zero Trust 后台远程管理路由：请在对应隧道的 <strong>Public Hostname（已发布的应用程序）</strong> 中添加该自定义域名，并将服务地址设为 <code id="cfOriginHint" class="mono">http://127.0.0.1:8787</code>（支持直接粘贴完整安装命令，程序会自动提取 Token）。
              </div>
            </div>

            <div id="tunnelParamsFRP" class="form-grid" style="display:none">
              <div>
                <label class="field-label" for="frpServerInput">FRP 服务器地址</label>
                <input id="frpServerInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 frp.example.com" />
              </div>
              <div>
                <label class="field-label" for="frpPortInput">FRP 服务端口</label>
                <input id="frpPortInput" class="input mono tunnel-auto-input" type="number" value="7000" />
              </div>
              <div>
                <label class="field-label" for="frpTokenInput">FRP 认证 Token <span class="tag ok" id="frpTokenSavedTag" style="display:none;margin-left:6px">已保存</span></label>
                <input id="frpTokenInput" class="input mono tunnel-auto-input" type="password" placeholder="自动保存，留空保持已保存值" autocomplete="off" />
              </div>
              <div>
                <label class="field-label" for="frpDomainInput">绑定公网域名</label>
                <input id="frpDomainInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 mcp.example.com 或 mcp.example.com/pc1" />
              </div>
            </div>

            <div id="tunnelParamsTS" class="form-grid" style="display:none">
              <div>
                <label class="field-label" for="tsAuthKeyInput">Tailscale Auth Key（可选） <span class="tag ok" id="tsKeySavedTag" style="display:none;margin-left:6px">已保存</span></label>
                <input id="tsAuthKeyInput" class="input mono tunnel-auto-input" type="password" placeholder="tskey-auth-...（本机已登录可留空）" autocomplete="off" />
              </div>
              <div>
                <label class="field-label" for="tsHostInput">Tailscale 设备名（可选）</label>
                <input id="tsHostInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 my-workstation" />
              </div>
            </div>

            <div id="tunnelParamsP2P" style="display:none">
              <div class="form-grid">
                <div>
                  <label class="field-label" for="p2pSignalInput">信令服务器地址（可选，用于跨公网 NAT 打洞）</label>
                  <input id="p2pSignalInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 http://vps:8790（留空则仅 IP/LAN/UPnP 直连）" />
                </div>
                <div>
                  <label class="field-label" for="p2pPortInput">本机 P2P UDP 监听端口（默认 18787）</label>
                  <input id="p2pPortInput" class="input mono tunnel-auto-input" type="number" min="0" max="65535" placeholder="18787" />
                </div>
                <div>
                  <label class="field-label" for="p2pExtHostInput">自定义外网 IP / DDNS 域名（可选）</label>
                  <input id="p2pExtHostInput" class="input mono tunnel-auto-input" type="text" placeholder="例如 ddns.example.com" />
                </div>
                <div>
                  <label class="field-label" for="p2pExtPortInput">外网映射 UDP 端口（可选）</label>
                  <input id="p2pExtPortInput" class="input mono tunnel-auto-input" type="number" min="0" max="65535" placeholder="同本机端口" />
                </div>
                <div>
                  <label class="field-label" for="p2pStunInput">自定义 STUN 服务器（逗号分隔，可选）</label>
                  <input id="p2pStunInput" class="input mono tunnel-auto-input" type="text" placeholder="默认 stun.miwifi.com:3478, stun.qq.com:3478..." />
                </div>
                <div style="display:flex;align-items:center;padding-top:22px">
                  <label style="display:flex;align-items:center;gap:8px;cursor:pointer;font-size:13px">
                    <input id="p2pUpnpInput" class="tunnel-auto-input" type="checkbox" />
                    <span>自动尝试 UPnP-IGD / NAT-PMP 路由器端口映射</span>
                  </label>
                </div>
              </div>
              <div id="p2pStatusBox" class="mono" style="display:none;margin-top:12px;padding:10px 12px;border-radius:8px;background:var(--bg-2);border:1px solid var(--border);font-size:12px;line-height:1.6;word-break:break-all"></div>
            </div>

            <div id="tunnelParamsLocal" style="display:none;margin-top:12px;padding:14px;border-radius:var(--radius-sm);border:1px solid var(--border);background:var(--bg-2)">
              <div class="row" style="padding:0 0 10px;border-bottom:1px solid var(--border)">
                <div style="flex:1;min-width:180px">
                  <div class="row-title">启用本地 HTTPS（同端口双协议复用）</div>
                  <div class="row-desc">在同一监听端口同时支持 HTTP 与 HTTPS，实时生效无需重启；未指定证书时自动在 .mcp-artifacts/tls/ 生成本地 CA 与服务器证书。</div>
                </div>
                <button type="button" class="switch" id="localHttpsSwitch" role="switch" aria-checked="false" onclick="toggleLocalHttps()"></button>
              </div>
              <div class="form-grid" style="margin-top:12px">
                <div>
                  <label class="field-label" for="localTlsHostsInput">额外域名 / IP（SAN，逗号分隔，可选）</label>
                  <input id="localTlsHostsInput" class="input mono" type="text" placeholder="默认已包含 localhost, 127.0.0.1, ::1" />
                </div>
                <div>
                  <label class="field-label" for="localTlsCertInput">自定义证书路径（PEM/CRT，可选）</label>
                  <input id="localTlsCertInput" class="input mono" type="text" placeholder="留空则使用自动生成的本地证书" />
                </div>
                <div>
                  <label class="field-label" for="localTlsKeyInput">自定义私钥路径（KEY，可选）</label>
                  <input id="localTlsKeyInput" class="input mono" type="text" placeholder="留空则使用自动生成的本地私钥" />
                </div>
              </div>
              <div id="localTlsStatusBox" class="mono" style="display:none;margin-top:10px;padding:10px 12px;border-radius:8px;background:var(--bg-1);border:1px solid var(--border);font-size:12px;line-height:1.6;white-space:pre-wrap;word-break:break-all"></div>
              <div class="btn-group" style="margin-top:12px">
                <button type="button" class="btn sm primary" onclick="saveLocalTlsConfig()">保存本地 HTTPS 配置</button>
                <a class="btn sm" id="localTlsCaDownloadBtn" href="/api/ui/admin/tls/ca.crt" download="localmcp-local-ca.crt" style="display:none;text-decoration:none">下载本地根证书 (CA)</a>
                <button type="button" class="btn sm" id="localTlsRegenBtn" onclick="regenerateLocalTlsCert()">重新生成证书</button>
              </div>
            </div>

            <div class="btn-group" style="margin-top:16px">
              <button class="btn primary" id="tunnelStartBtn" onclick="startSelectedTunnel()">开启公网隧道</button>
              <button class="btn" onclick="loadAll(true)">重新检测客户端</button>
              <span class="sub" style="margin-left:auto;font-size:12px;color:var(--text-3)">参数修改自动保存</span>
            </div>
          </div>
        </div>
      </section>

      <!-- 2. Permissions -->
      <section class="section" id="sec-permissions">
        <div class="sec-head">
          <div>
            <h2>权限控制</h2>
            <p>开关实时生效，并立即向已连接的 MCP 客户端同步工具列表。</p>
          </div>
          <div class="btn-group" id="permPresetGroup">
            <button class="btn sm" data-preset="readonly" onclick="applyPreset('readonly')" title="仅允许读取与检索，禁止写入和命令执行">仅只读</button>
            <button class="btn sm" data-preset="dev" onclick="applyPreset('dev')" title="允许文件读写、安全命令与截图，禁止任意命令与键鼠控制">开发模式</button>
            <button class="btn sm" data-preset="full" onclick="applyPreset('full')" title="开放所有读写、任意命令与桌面键鼠控制">完全控制</button>
          </div>
        </div>
        <div class="hint-bar" id="permPresetDesc" style="margin-top:0;margin-bottom:14px">
          <span id="permPresetDescText">当前权限组合：加载中...</span>
        </div>

        <div class="card">
          <div class="card-h"><h3>Gemini 原生审批与 Claude Code 生态桥接</h3><span class="sub">平台端弹窗确认 · 子 MCP / Skill 零配置自动热同步</span></div>
          <div class="card-b" id="permGroupGemini"></div>
        </div>

        <div class="card">
          <div class="card-h"><h3>文件与命令</h3><span class="sub">影响代码编辑与终端执行能力</span></div>
          <div class="card-b" id="permGroupCore"></div>
        </div>

        <div class="card">
          <div class="card-h"><h3>桌面与多智能体</h3><span class="sub">屏幕视觉、键鼠自动化与本地 Agent 编排</span></div>
          <div class="card-b" id="permGroupDesktop"></div>
        </div>
      </section>

      <!-- 3. Allowed Roots -->
      <section class="section" id="sec-roots">
        <div class="sec-head">
          <div>
            <h2>授权目录</h2>
            <p>所有文件读写、搜索和终端工作目录均被严格限制在以下白名单路径内。默认自动包含本机所有磁盘，支持自由新增、新建与移除。</p>
          </div>
          <div class="btn-group">
            <button class="btn sm primary" onclick="openDirPicker()">浏览选择文件夹...</button>
            <button class="btn sm" onclick="addAllLocalDrives()">一键加入本机所有盘</button>
            <button class="btn sm danger" id="clearRootsBtn" onclick="confirmClearAllRoots()">清空全部</button>
          </div>
        </div>

        <div class="card">
          <div class="card-h"><h3>添加 / 新建目录</h3><span class="sub">支持手输路径（分号可批量添加）或点击右上角可视化浏览文件夹</span></div>
          <div class="card-b">
            <form id="addRootForm" class="input-row">
              <input id="newRoot" class="input mono" type="text" placeholder="例如 E:\work 或 D:\my-new-folder（多路径用 ; 分隔）" autocomplete="off" />
              <button class="btn" type="button" onclick="openDirPicker()">浏览...</button>
              <button class="btn primary" type="submit">添加 / 新建</button>
            </form>
            <label style="display:inline-flex;align-items:center;gap:6px;margin-top:10px;font-size:12.5px;color:var(--text-2);cursor:pointer">
              <input type="checkbox" id="createRootDirCheck" checked />
              <span>目录不存在时自动在磁盘新建该文件夹</span>
            </label>
            <div id="driveQuickAdd" class="btn-group" style="margin-top:10px"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h"><h3>已授权路径</h3><span class="sub"><span class="tnum" id="rootsCountLabel">0 个目录</span> · 勾选可指定默认「主工作目录」（其余目录仍保持免审权限）</span></div>
          <div class="card-b" id="rootsList"></div>
        </div>
      </section>

      <!-- 3.3 File Transfer & Share Links -->
      <section class="section" id="sec-files">
        <div class="sec-head">
          <div>
            <h2>文件传输</h2>
            <p>向本机授权目录上传文件、直接浏览下载，或为任意授权文件生成限时临时下载链接（/f/&lt;token&gt;）供手机或远程设备下载。</p>
          </div>
          <div class="btn-group">
            <button type="button" class="btn sm" onclick="loadFileDir(fileState.path)">刷新目录</button>
            <button type="button" class="btn sm" onclick="loadFileShares()">刷新分享链接</button>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>本机授权文件浏览</h3>
            <div class="btn-group">
              <select id="fileShareTtl" class="input" style="height:28px;width:auto;font-size:12px;padding:0 8px" title="临时链接有效期">
                <option value="30">链接有效 30 分钟</option>
                <option value="120">链接有效 2 小时</option>
                <option value="1440">链接有效 24 小时</option>
              </select>
              <button type="button" class="btn sm" onclick="loadFileDir('')">授权根目录</button>
              <button type="button" class="btn sm" id="fileUpBtn" onclick="loadFileDir(fileState.parent)" disabled>↑ 返回上级</button>
            </div>
          </div>
          <div class="card-b">
            <div class="toolbar" style="margin-bottom:10px">
              <div class="endpoint-box" style="flex:1;min-width:200px;padding:5px 10px">
                <div class="endpoint-text" id="fileCurrentPath">已授权根目录</div>
              </div>
              <input id="fileFilterInput" class="input" type="text" placeholder="筛选当前目录文件..." oninput="renderFileEntries()" style="max-width:220px" />
            </div>
            <div style="border:1px solid var(--border);border-radius:var(--radius-sm);max-height:380px;overflow:auto" id="fileBrowserList">
              <div class="empty">切换到此页面自动加载...</div>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>上传文件到当前目录</h3>
            <span class="sub mono" id="fileUploadTargetLabel">请先在上方进入目标目录</span>
          </div>
          <div class="card-b">
            <div class="dropzone disabled" id="fileDropzone" onclick="if(fileState.path)document.getElementById('fileUploadInput').click();else toast('请先在上方点击进入一个目标文件夹', true)">
              <input id="fileUploadInput" type="file" multiple style="display:none" onchange="handleFileUploadSelection(this.files)" />
              <div id="fileDropzoneTitle" style="font-size:14px;font-weight:500;margin-bottom:4px">请先在上方点击进入目标文件夹</div>
              <div id="fileDropzoneDesc" style="font-size:12.5px;color:var(--text-3)">进入具体目录后即可点击或拖拽上传（单次最大 256 MB，需开启文件写入权限）</div>
            </div>
            <div id="fileUploadStatus" class="row-desc" style="margin-top:8px;display:none"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>有效临时下载链接</h3>
            <span class="sub tnum" id="fileSharesCountLabel">0 个有效链接</span>
          </div>
          <div class="card-b" id="fileSharesList">
            <div class="empty" style="padding:20px">暂无有效分享链接</div>
          </div>
        </div>
      </section>

      <!-- 3.4 External Local MCP Aggregation -->
      <section class="section" id="sec-mcp">
        <div class="sec-head">
          <div>
            <h2>外部 MCP 聚合</h2>
            <p>挂载本机 stdio（npx / uvx / 二进制）或 HTTP / SSE MCP 服务，统一聚合到当前 /mcp 端点供远程客户端调用。</p>
          </div>
          <div class="btn-group">
            <button class="btn sm primary" onclick="openMcpModal()">+ 添加 MCP</button>
            <button class="btn sm" onclick="openMcpImportModal()">粘贴 JSON 导入</button>
            <button class="btn sm" onclick="openMcpDiscoverModal()">扫描本机客户端</button>
            <button class="btn sm" onclick="reconnectMcp('')">全部重连</button>
          </div>
        </div>

        <div class="metrics" style="margin-bottom:14px">
          <button type="button" class="metric clickable" onclick="setMcpFilter('all')">
            <div class="metric-k"><span>已配置服务</span></div>
            <div class="metric-v tnum" id="mcpMetricTotal">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setMcpFilter('connected')">
            <div class="metric-k"><span>已连接</span></div>
            <div class="metric-v tnum" id="mcpMetricConn" style="color:var(--ok)">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setMcpFilter('connected')">
            <div class="metric-k"><span>已暴露工具</span></div>
            <div class="metric-v tnum" id="mcpMetricTools">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setMcpFilter('error')">
            <div class="metric-k"><span>异常服务</span></div>
            <div class="metric-v tnum" id="mcpMetricErr">0</div>
          </button>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>已挂载的 MCP 服务</h3>
            <span class="sub mono" id="mcpConfigPathLabel">mcp_servers.json</span>
          </div>
          <div class="card-b">
            <div class="toolbar" id="mcpToolbar" style="display:none;margin-bottom:12px">
              <input id="mcpSearch" class="input" type="text" placeholder="按名称、命令或 URL 筛选..." oninput="renderMcpServers()" />
              <div class="tabs" id="mcpStatusTabs">
                <button type="button" class="tab active" data-st="all" id="mcpTabAll" onclick="setMcpFilter('all')">全部</button>
                <button type="button" class="tab" data-st="connected" id="mcpTabConn" onclick="setMcpFilter('connected')">已连接</button>
                <button type="button" class="tab" data-st="offline" id="mcpTabOffline" onclick="setMcpFilter('offline')">待启动</button>
                <button type="button" class="tab" data-st="error" id="mcpTabErr" onclick="setMcpFilter('error')">异常</button>
                <button type="button" class="tab" data-st="disabled" id="mcpTabOff" onclick="setMcpFilter('disabled')">已停用</button>
              </div>
              <div class="btn-group" style="margin-left:auto">
                <button type="button" class="btn sm" onclick="batchToggleMcp(true)">启用当前列表</button>
                <button type="button" class="btn sm" onclick="batchToggleMcp(false)">停用当前列表</button>
                <button type="button" class="btn sm" id="mcpDisableErrBtn" style="display:none" onclick="disableAllErrorMcp()">停用异常项</button>
                <button type="button" class="btn sm danger" id="mcpDisableAllBtn" style="display:none" onclick="disableAllMcp()">全部停用</button>
              </div>
            </div>
            <div id="mcpServerList">
              <div class="empty">加载中...</div>
            </div>
          </div>
        </div>
      </section>

      <!-- 3.5 Skills & GUIDE -->
      <section class="section" id="sec-skills">
        <div class="sec-head">
          <div>
            <h2>技能与规则</h2>
            <p>自动识别本机 Claude / Codex / Cursor / CC-Switch / Magpie / Gemini 等生态的本地 Skills，支持预览、置顶、启停及 GUIDE.md 管理。</p>
          </div>
          <div class="btn-group">
            <button type="button" class="btn sm primary" id="skillRescanBtn" onclick="rescanSkills()">重新扫描本机 Skills</button>
          </div>
        </div>

        <div class="metrics" style="margin-bottom:14px">
          <button type="button" class="metric clickable" onclick="setSkillStatusFilter('all')">
            <div class="metric-k"><span>本机技能总数</span></div>
            <div class="metric-v tnum" id="skillMetricTotal">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setSkillStatusFilter('enabled')">
            <div class="metric-k"><span>已启用</span></div>
            <div class="metric-v tnum" id="skillMetricEnabled" style="color:var(--ok)">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setSkillStatusFilter('pinned')">
            <div class="metric-k"><span>已置顶</span></div>
            <div class="metric-v tnum" id="skillMetricPinned">0</div>
          </button>
          <button type="button" class="metric clickable" onclick="setSkillStatusFilter('disabled')">
            <div class="metric-k"><span>来源目录</span></div>
            <div class="metric-v tnum" id="skillMetricSources">0</div>
          </button>
        </div>

        <div class="card">
          <div class="card-h" style="gap:10px;flex-wrap:wrap">
            <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
              <h3>本地 Skills</h3>
              <span class="sub tnum" id="skillsCountLabel">0 项</span>
            </div>
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
              <span class="sub" style="font-size:12px">插件 Skills 上下文：</span>
              <select id="pluginSkillsModeSelect" class="input" style="height:28px;width:auto;font-size:12px;padding:0 8px" onchange="setPluginSkillsMode(this.value)">
                <option value="deferred">默认折叠（仅暴露名称）</option>
                <option value="summary">单行摘要（首行简介）</option>
                <option value="full">完整展开（全量描述）</option>
              </select>
            </div>
          </div>
          <div class="card-b">
            <div class="toolbar">
              <input id="skillSearch" class="input" type="text" placeholder="按名称、描述或来源筛选技能..." oninput="renderSkills()" />
              <div class="tabs" id="skillStatusTabs">
                <button type="button" class="tab active" data-st="all" id="skillTabAll" onclick="setSkillStatusFilter('all')">全部</button>
                <button type="button" class="tab" data-st="enabled" id="skillTabEnabled" onclick="setSkillStatusFilter('enabled')">已启用</button>
                <button type="button" class="tab" data-st="expanded" id="skillTabExpanded" onclick="setSkillStatusFilter('expanded')">常驻展开</button>
                <button type="button" class="tab" data-st="folded" id="skillTabFolded" onclick="setSkillStatusFilter('folded')">已折叠</button>
                <button type="button" class="tab" data-st="manual" id="skillTabManual" onclick="setSkillStatusFilter('manual')">仅手动</button>
                <button type="button" class="tab" data-st="pinned" id="skillTabPinned" onclick="setSkillStatusFilter('pinned')">已置顶</button>
                <button type="button" class="tab" data-st="disabled" id="skillTabDisabled" onclick="setSkillStatusFilter('disabled')">已禁用</button>
              </div>
              <div class="btn-group" style="margin-left:auto">
                <button type="button" class="btn sm" onclick="batchSetSkills(true)">启用当前列表</button>
                <button type="button" class="btn sm" onclick="batchSetSkills(false)">禁用当前列表</button>
                <button type="button" class="btn sm danger" id="skillDisableAllBtn" style="display:none" onclick="disableAllSkills()">全部禁用</button>
              </div>
            </div>
            <div class="chip-bar" id="skillSourceChips"></div>
            <div class="skill-scroll" id="skillsList"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>Mesh 技能同步</h3>
            <span class="sub">同步 localmcp-mesh 到 28 个主流 Agent 工具目录</span>
          </div>
          <div class="card-b">
            <div class="btn-group">
              <button class="btn primary" onclick="runMesh('install')">一键安装 Mesh 技能</button>
              <button class="btn" onclick="runMesh('uninstall')">卸载 Mesh 技能</button>
            </div>
            <div id="meshResultText" class="row-desc" style="margin-top:10px"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <div style="display:flex;align-items:center;gap:8px">
              <h3>全局规则 (GUIDE.md)</h3>
              <span class="tag warn" id="guideDirtyTag" style="display:none">未保存</span>
            </div>
            <span class="sub mono" id="guidePathLabel">-</span>
          </div>
          <div class="card-b">
            <textarea id="guideEditor" class="textarea" placeholder="编写全局协作规范或路径约定，MCP 客户端连接时会自动读取（支持 Ctrl+S 快捷保存）..."></textarea>
            <div class="btn-group" style="margin-top:12px">
              <button class="btn primary" onclick="saveGuide()">保存 GUIDE.md (Ctrl+S)</button>
            </div>
          </div>
        </div>
      </section>

      <!-- 3.6 Plan Mode Hard Gate (Extensions) -->
      <section class="section" id="sec-planmode">
        <div class="sec-head">
          <div>
            <h2>Plan Mode 规划门禁</h2>
            <p>代码层强制先调研后规划：合规走完流程时静默零触发，拦截或校验失败时由后端状态机按当前阶段动态生成恢复指令。</p>
          </div>
          <div class="btn-group">
            <span class="tag" id="planStatusBadge">未开启</span>
            <button type="button" class="btn sm" onclick="resetPlanModeSessions()" title="将所有已解锁的 AI 活跃会话立即重新上锁">立即重新上锁</button>
            <button type="button" class="btn sm primary" onclick="savePlanModeConfig()">保存配置</button>
          </div>
        </div>

        <div class="metrics" style="margin-bottom:16px">
          <div class="metric">
            <div class="metric-k"><span>门禁状态</span></div>
            <div class="metric-v" id="planMetricState">未开启</div>
            <div class="metric-s" id="planMetricStateSub">未启用代码级规划拦截</div>
          </div>
          <div class="metric">
            <div class="metric-k"><span>最新会话阶段</span></div>
            <div class="metric-v mono" id="planMetricPhase" style="font-size:16px">IDLE</div>
            <div class="metric-s" id="planMetricSessions">活跃会话：0 个</div>
          </div>
          <div class="metric">
            <div class="metric-k"><span>调研白名单</span></div>
            <div class="metric-v tnum" id="planMetricWlCount">0 项</div>
            <div class="metric-s">内置只读 + 子 MCP 通配</div>
          </div>
          <div class="metric">
            <div class="metric-k"><span>单轮重锁窗口</span></div>
            <div class="metric-v tnum" id="planMetricIdle">45s</div>
            <div class="metric-s">同轮连续工具循环免重锁</div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <div>
              <h3>核心开关与单轮锁状态</h3>
              <span class="sub">免重读模式（同轮预调研自动计入） · 回复停顿超时自动重锁并进入 EXPIRED 状态</span>
            </div>
          </div>
          <div class="card-b">
            <div class="row">
              <div>
                <div class="row-title">
                  <span>启用强制先规划门禁</span>
                  <span class="tag mono">PLAN_MODE_GATE</span>
                </div>
                <div class="row-desc">开启后服务端代码层拦截未解锁的写入、补丁与终端命令；AI 按完整流程执行时全程静默，零额外提示词干扰。</div>
              </div>
              <button type="button" class="switch" id="swPlanModeGate" role="switch" aria-checked="false" onclick="togglePlanModeGate()"></button>
            </div>
            <div class="row">
              <div>
                <div class="row-title">
                  <span>单轮回复结束自动重锁间隔</span>
                  <span class="tag mono">PLAN_MODE_TURN_IDLE_SECONDS</span>
                </div>
                <div class="row-desc">同一轮回复内连续调用工具保持解锁不死循环；AI 回复结束停顿超过该秒数后自动重锁，确保下一条新消息重新触发规划。</div>
              </div>
              <div style="display:flex;align-items:center;gap:8px;flex:none">
                <input id="planTurnIdleSecondsInput" class="input mono tnum" type="number" min="1" max="7200" value="45" style="width:96px;text-align:right" oninput="markPlanFormDirty()" />
                <span style="font-size:13px;color:var(--text-2)">秒</span>
              </div>
            </div>
            <div id="planSessionsBox" style="margin-top:12px"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <div>
              <h3>调研工具白名单</h3>
              <span class="sub">规划锁定期间仅放行以下工具；统一使用顿号 <span class="mono">、</span> 分隔填写（也兼容逗号或换行）</span>
            </div>
            <div class="btn-group">
              <button type="button" class="btn sm" onclick="restoreDefaultPlanWhitelist()">恢复默认白名单</button>
            </div>
          </div>
          <div class="card-b">
            <div class="plan-grid-2">
              <div>
                <div class="kv-label" style="display:flex;justify-content:space-between;align-items:center">
                  <span>内置调研工具白名单（顿号 <span class="mono">、</span> 分隔）</span>
                  <span class="mono" id="planBuiltinCountLabel" style="color:var(--text-3)">0 项</span>
                </div>
                <textarea id="planWhitelistBuiltinInput" class="textarea mono" style="min-height:100px;line-height:1.65" placeholder="例如：claude_env、read_file、list_directory、search_files、skill_hub:read" oninput="markPlanFormDirty();syncPlanPillsFromInputs()"></textarea>
                <div style="font-size:11.5px;color:var(--text-3);margin-top:8px">点击下方标签可快速增删内置只读工具：</div>
                <div id="planWhitelistBuiltinPills" class="plan-pill-wrap"></div>
              </div>
              <div>
                <div class="kv-label" style="display:flex;justify-content:space-between;align-items:center">
                  <span>外部子 MCP / 通配规则（顿号 <span class="mono">、</span> 分隔）</span>
                  <span class="mono" id="planExtraCountLabel" style="color:var(--text-3)">0 项</span>
                </div>
                <textarea id="planWhitelistExtraInput" class="textarea mono" style="min-height:100px;line-height:1.65" placeholder="例如：exa__*、parallel__*、duckduckgo__*、context7__*" oninput="markPlanFormDirty();syncPlanPillsFromInputs()"></textarea>
                <div style="font-size:11.5px;color:var(--text-3);margin-top:8px">点击下方标签可快速增删常用通配规则（<span class="mono">*__*</span> 放行全部子 MCP）：</div>
                <div id="planWhitelistExtraPills" class="plan-pill-wrap"></div>
              </div>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <div>
              <h3>动态状态提示词模板</h3>
              <span class="sub">统一模板 + 后端状态机动态注入；合规执行时不触发，留空保存即恢复默认</span>
            </div>
            <div class="btn-group">
              <button type="button" class="btn sm" onclick="restoreDefaultPlanPrompt()">恢复默认模板</button>
            </div>
          </div>
          <div class="card-b">
            <div style="font-size:12px;color:var(--text-3);margin-bottom:8px">点击动态变量可插入光标处：</div>
            <div class="chip-bar" style="margin-bottom:10px">
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{reason}}')" title="后端按当前拦截场景动态生成的精准原因">{{reason}} <span style="opacity:.65">原因</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{plan_state}}')" title="当前状态机阶段：LOCKED / LOCKED_RESEARCHED / RESEARCHING / READY_TO_SUBMIT / PLAN_INVALID / EXPIRED">{{plan_state}} <span style="opacity:.65">状态</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{next_action}}')" title="后端直接给出的下一步恢复操作，防止重复进 Plan Mode">{{next_action}} <span style="opacity:.65">下一步</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{workspace}}')" title="当前主工作目录路径">{{workspace}} <span style="opacity:.65">工作区</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{whitelist}}')" title="当前生效的调研工具白名单">{{whitelist}} <span style="opacity:.65">白名单</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{turn_idle_seconds}}')" title="单轮回复结束自动重锁间隔秒数">{{turn_idle_seconds}} <span style="opacity:.65">重锁秒数</span></button>
              <button type="button" class="plan-var-chip" onclick="insertPlanPromptVar('{{validation_errors}}')" title="exit_plan_mode 字段校验失败时的具体缺失说明">{{validation_errors}} <span style="opacity:.65">校验明细</span></button>
            </div>
            <textarea id="planModePromptInput" class="textarea mono" style="min-height:176px;line-height:1.6" placeholder="Tool call blocked: {{reason}}..." oninput="markPlanFormDirty()"></textarea>
            <div class="plan-state-grid">
              <div class="plan-state-item"><div class="st-k">LOCKED</div><div class="st-v">未进规划且 0 调研：引导先调 enter_plan_mode 再调研</div></div>
              <div class="plan-state-item"><div class="st-k">LOCKED_RESEARCHED</div><div class="st-v">方案 B 免重读：提示已记录调研，补调 enter + exit 即可</div></div>
              <div class="plan-state-item"><div class="st-k">RESEARCHING</div><div class="st-v">已进规划但 0 调研：引导用白名单工具核实代码，勿重进</div></div>
              <div class="plan-state-item"><div class="st-k">READY_TO_SUBMIT</div><div class="st-v">已完成调研未交计划：引导直接调 exit_plan_mode 解锁</div></div>
              <div class="plan-state-item"><div class="st-k">PLAN_INVALID</div><div class="st-v">计划内容敷衍残缺：列出缺失项，引导修正后直接重提</div></div>
              <div class="plan-state-item"><div class="st-k">EXPIRED</div><div class="st-v">跨轮空闲超时已重锁：引导开启新一轮规划周期</div></div>
            </div>
            <div class="btn-group" style="margin-top:14px">
              <button type="button" class="btn primary" id="planWhitelistSaveBtn" onclick="savePlanModeConfig()">保存 Plan Mode 配置 (Ctrl+S)</button>
            </div>
          </div>
        </div>
      </section>

      <!-- 4. Server & Security -->
      <section class="section" id="sec-settings">
        <div class="sec-head">
          <div>
            <h2>服务与安全</h2>
            <p>管理节点运行参数、鉴权保护、本机智能体引擎与在线热更新。</p>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>节点与运行</h3>
            <span class="tag" id="autostartTag">未安装自启</span>
          </div>
          <div class="card-b">
            <div class="row">
              <div style="flex:1;min-width:160px">
                <div class="row-title">节点名称</div>
                <div class="row-desc">显示在 MCP 客户端与控制台顶部</div>
              </div>
              <form id="serverNameForm" class="input-row" style="flex:1;max-width:340px">
                <input id="serverNameInput" class="input" type="text" maxlength="80" placeholder="例如 LocalMCP (Workstation)" />
                <button class="btn primary sm" type="submit">保存</button>
              </form>
            </div>
            <div class="row">
              <div style="flex:1;min-width:160px">
                <div class="row-title">界面语言</div>
                <div class="row-desc">选择控制台显示语言，默认自动适配系统环境</div>
              </div>
              <select id="settingsLangSelect" class="input" style="width:200px" onchange="setUILanguage(this.value)"></select>
            </div>
            <div class="row">
              <div>
                <div class="row-title">设备图标</div>
                <div class="row-desc">在多节点协作列表中区分当前设备</div>
              </div>
              <div class="preset-icons" id="presetIcons"></div>
            </div>
            <div class="row">
              <div style="flex:1">
                <div class="row-title">监听端口 (PORT)</div>
                <div class="row-desc">默认 8787，修改后需重启生效</div>
              </div>
              <form id="portForm" class="input-row" style="width:200px">
                <input id="portInput" class="input mono" type="number" min="1" max="65535" value="8787" />
                <button class="btn primary sm" type="submit">保存</button>
              </form>
            </div>
            <div id="portRestartHint" class="hint-bar" style="display:none;margin:0 0 10px">
              <span>端口已保存到 .env，重启服务后将使用新端口监听。</span>
              <button type="button" class="btn sm primary" onclick="confirmRestartServer()">立即重启生效</button>
            </div>
            <div class="row">
              <div>
                <div class="row-title">启动时自动打开控制台</div>
                <div class="row-desc">运行 localmcp 时自动在默认浏览器打开 /admin</div>
              </div>
              <button type="button" class="switch" id="autoOpenSwitch" role="switch" aria-checked="true" onclick="toggleAutoOpen()"></button>
            </div>
            <div class="row" id="hideWindowRow" style="display:none">
              <div>
                <div class="row-title">隐藏运行窗口</div>
                <div class="row-desc">隐藏 Windows 命令行窗口并在后台运行（支持随时切换显示/隐藏，自更新重启时保持该设置）</div>
              </div>
              <button type="button" class="switch" id="hideWindowSwitch" role="switch" aria-checked="false" onclick="toggleHideWindow()"></button>
            </div>
            <div class="row" id="hideTaskWindowsRow" style="display:none">
              <div>
                <div class="row-title">隐藏任务过程中的窗口</div>
                <div class="row-desc">在独立隐藏桌面中静默执行命令与 Agent 任务（关闭后任务窗口将在当前桌面正常显示，立即生效）</div>
              </div>
              <button type="button" class="switch" id="hideTaskWindowsSwitch" role="switch" aria-checked="true" onclick="toggleHideTaskWindows()"></button>
            </div>
            <div class="row">
              <div>
                <div class="row-title">Debug 调试日志模式</div>
                <div class="row-desc">实时输出隧道子进程（cloudflared/frpc/ssh）日志、公网探测与诊断信息（自动脱敏，立即生效并写入 .env）</div>
              </div>
              <button type="button" class="switch" id="debugModeSwitch" role="switch" aria-checked="false" onclick="toggleDebugMode()"></button>
            </div>
            <div class="row">
              <div style="min-width:0">
                <div class="row-title">开机自动启动</div>
                <div class="row-desc mono" id="autostartPath" style="overflow:hidden;text-overflow:ellipsis">随系统登录自动启动</div>
              </div>
              <div class="btn-group">
                <button class="btn sm primary" id="autostartInstallBtn" onclick="toggleAutostart('install')">安装自启</button>
                <button class="btn sm" id="autostartUninstallBtn" onclick="toggleAutostart('uninstall')">卸载自启</button>
              </div>
            </div>
            <div class="row">
              <div style="min-width:0">
                <div class="row-title">配置文件 (.env)</div>
                <div class="row-desc mono" id="envPathText" style="overflow:hidden;text-overflow:ellipsis">从磁盘读取并持久化环境变量配置</div>
              </div>
              <button class="btn sm" onclick="reloadCfg()">重新加载</button>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>安全与鉴权</h3>
            <span class="tag" id="pinStatusTag">PIN 未设置</span>
          </div>
          <div class="card-b">
            <div class="kv-label">连接鉴权密钥 (Secret Key)</div>
            <div class="endpoint-box" style="margin-bottom:10px">
              <div class="endpoint-text" id="secretKeyDisplay">加载中...</div>
              <button class="btn icon sm reveal-eye-btn" type="button" onclick="toggleReveal()" title="显示或隐藏密钥" aria-pressed="false">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>
              </button>
              <button class="btn sm" type="button" onclick="copyText(state.data?.secretKey || '', '已复制连接鉴权密钥', this)">复制</button>
            </div>
            <form id="secretKeyForm" class="input-row">
              <input id="secretKeyInput" class="input mono" type="text" placeholder="输入自定义密钥（不含空格）" autocomplete="off" />
              <button class="btn primary" type="submit">保存密钥</button>
              <button class="btn" type="button" onclick="rotateRandomSecret()">随机生成</button>
            </form>
            <div class="row-desc" style="margin-top:6px;margin-bottom:16px">修改后当前浏览器保持登录，外部 MCP 客户端需同步更新密钥。</div>

            <div class="row" style="padding-top:14px;border-top:1px solid var(--border);border-bottom:0;flex-direction:column;align-items:stretch;gap:8px">
              <div>
                <div class="row-title">Control PIN 二次保护</div>
                <div class="row-desc">启用后，通过 OAuth 执行写入、终端或桌面控制等敏感操作需提供此 PIN（留空保存即清除）。</div>
              </div>
              <form id="pinForm" class="input-row">
                <input id="pinInput" class="input mono" type="password" placeholder="输入新 Control PIN（留空即清除）" autocomplete="new-password" />
                <button class="btn primary" type="submit">更新 PIN</button>
              </form>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>本机智能体与协作节点</h3>
            <span class="sub tnum" id="quotaSummarySub">自动检测本地 CLI 与任务统计</span>
          </div>
          <div class="card-b">
            <div class="engines-grid" id="enginesGrid"></div>
            <div id="enginesToggleWrap" style="margin-top:10px;display:none">
              <button type="button" class="btn sm" id="enginesToggleBtn" onclick="toggleShowAllEngines()">展开未安装引擎</button>
            </div>
            <div style="margin-top:18px;padding-top:14px;border-top:1px solid var(--border)">
              <div class="kv-label">协作节点 (Collab Nodes) · 记录局域网或公网中的其他 LocalMCP 节点</div>
              <form id="addCollabForm" class="form-grid" style="margin-top:8px;margin-bottom:10px">
                <input id="collabName" class="input" type="text" placeholder="节点名称，如 Mac Studio" />
                <div class="input-row">
                  <input id="collabUrl" class="input mono" type="text" placeholder="https://... 或 http://192.168.x.x:8787" />
                  <button class="btn primary" type="submit">添加</button>
                </div>
              </form>
              <div id="collabList"></div>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>版本与更新</h3>
            <span class="tag mono">v__VERSION__</span>
          </div>
          <div class="card-b">
            <div class="row" style="padding:0;border:0">
              <div style="flex:1;min-width:0">
                <div class="row-title">在线热更新</div>
                <div class="row-desc" id="updateCheckText">支持从 GitHub Releases 检查、校验并原子替换重启</div>
                <div id="updateProgressWrap" style="display:none;margin-top:8px">
                  <div style="height:6px;background:var(--surface-3);border-radius:999px;overflow:hidden">
                    <div id="updateProgressBar" style="height:100%;width:0%;background:var(--focus);transition:width .2s"></div>
                  </div>
                  <div id="updateProgressText" class="row-desc mono" style="margin-top:4px"></div>
                </div>
              </div>
              <div class="btn-group">
                <button class="btn sm" id="checkUpdateBtn" onclick="checkUpdates()">检查更新</button>
                <button class="btn sm primary" id="applyUpdateBtn" style="display:none" onclick="applySelfUpdate()">一键热更新并重启</button>
                <button class="btn sm" id="restartSrvBtn" onclick="confirmRestartServer()">重启服务</button>
              </div>
            </div>
          </div>
        </div>
      </section>

      <!-- 4.5 Privacy Masking (Magpie port) -->
      <section class="section" id="sec-masking">
        <div class="sec-head">
          <div>
            <h2>隐私脱敏</h2>
            <p>移植自 yetone/magpie 的本地脱敏引擎：在工具结果返回云端模型前自动将密钥、个人数据、自定义词与截图文字替换为占位符，并在工具入参回传时自动还原。</p>
          </div>
          <div class="btn-group">
            <span class="tag" id="maskStatusBadge">未开启</span>
            <button class="btn sm" onclick="exportMaskSet()">导出配置</button>
            <button class="btn sm" onclick="openMaskImport()">导入配置</button>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>核心脱敏开关</h3>
            <span class="sub">修改立即持久化到 masking.json</span>
          </div>
          <div class="card-b">
            <div class="row">
              <div>
                <div class="row-title">脱敏密钥与凭据 (Mask secrets)</div>
                <div class="row-sub">自动识别并替换 API Key、私钥、Token、连接串密码与赋值凭据，回传参数时自动还原。</div>
              </div>
              <button type="button" class="switch" id="swRedact" role="switch" aria-checked="false" onclick="toggleMaskBool('redact')"></button>
            </div>
            <div class="row" id="rowRedactShape" style="display:none">
              <div>
                <div class="row-title">保持密钥形态 (Keep a key's form)</div>
                <div class="row-sub">将密钥替换为同形态伪造密钥（例如 sk-... 保持 sk-... 形态），而非 {{API_KEY_...}} 占位符。</div>
              </div>
              <button type="button" class="switch" id="swRedactShape" role="switch" aria-checked="false" onclick="toggleMaskBool('redactShape')"></button>
            </div>
            <div class="row">
              <div>
                <div class="row-title">脱敏个人数据 (Mask personal data)</div>
                <div class="row-sub">自动识别邮箱、手机号、身份证号、银行卡号及下方启用的个人信息类别。</div>
              </div>
              <button type="button" class="switch" id="swRedactPersonal" role="switch" aria-checked="false" onclick="toggleMaskBool('redactPersonal')"></button>
            </div>
            <div id="maskKindsWrap" style="display:none;margin:10px 0 6px;padding:10px 12px;border:1px solid var(--border);border-radius:var(--radius-sm);background:var(--bg)">
              <div class="kv-label" style="margin-bottom:8px">个人数据细分开关</div>
              <div id="maskKindsGrid" class="grid-2" style="gap:8px"></div>
            </div>
            <div class="row">
              <div>
                <div class="row-title">图片 OCR 脱敏</div>
                <div class="row-sub">使用本机 OCR（当前引擎：<span class="mono" id="maskImgEngine">-</span>）识别截图与图片中的敏感文字并打码标注占位符。</div>
              </div>
              <button type="button" class="switch" id="swRedactImages" role="switch" aria-checked="true" onclick="toggleMaskImagesOn()"></button>
            </div>
            <div class="row" id="rowRedactImagesStrict">
              <div>
                <div class="row-title">图片无法读取时拦截 (Strict image masking)</div>
                <div class="row-sub">当系统无可用 OCR 引擎或图片解码失败时，拒绝返回该图片而不是原样发送。</div>
              </div>
              <button type="button" class="switch" id="swRedactImagesStrict" role="switch" aria-checked="false" onclick="toggleMaskBool('redactImagesStrict')"></button>
            </div>
          </div>
        </div>

        <div class="grid-2">
          <div class="card">
            <div class="card-h">
              <h3>自定义脱敏词 (Masked words)</h3>
              <span class="sub">每行或逗号分隔</span>
            </div>
            <div class="card-b">
              <textarea id="maskWordsInput" class="textarea" style="min-height:110px" placeholder="例如：内部项目代号、客户名、私有域名..."></textarea>
              <div class="row" style="margin-top:8px">
                <div>
                  <div class="row-title">忽略大小写 (Any case)</div>
                  <div class="row-sub">Nightjar 同时匹配 NIGHTJAR 和 nightjar</div>
                </div>
                <button type="button" class="switch" id="swRedactWordsAnyCase" role="switch" aria-checked="false" onclick="toggleMaskBool('redactWordsAnyCase')"></button>
              </div>
              <div class="row">
                <div>
                  <div class="row-title">仅全词匹配 (Whole words only)</div>
                  <div class="row-sub">不匹配更长单词或数字内部的子串</div>
                </div>
                <button type="button" class="switch" id="swRedactWordsWhole" role="switch" aria-checked="false" onclick="toggleMaskBool('redactWordsWhole')"></button>
              </div>
              <div class="btn-group" style="margin-top:10px">
                <button class="btn sm primary" onclick="saveMaskWords()">保存脱敏词</button>
              </div>
            </div>
          </div>

          <div class="card">
            <div class="card-h">
              <h3>永不脱敏白名单 (Never mask)</h3>
              <span class="sub">每行或逗号分隔，大小写不敏感</span>
            </div>
            <div class="card-b">
              <textarea id="maskAllowInput" class="textarea" style="min-height:110px" placeholder="例如：public@example.com、测试占位值..."></textarea>
              <div class="btn-group" style="margin-top:10px">
                <button class="btn sm primary" onclick="saveMaskAllow()">保存白名单</button>
              </div>
            </div>
          </div>
        </div>

        <div class="grid-2">
          <div class="card">
            <div class="card-h">
              <h3>自定义规则 (Custom rules)</h3>
              <span class="sub">随密钥脱敏生效，支持前缀或正则</span>
            </div>
            <div class="card-b">
              <div id="maskRulesList" style="margin-bottom:10px"></div>
              <div class="input-row" style="gap:6px;flex-wrap:wrap">
                <input id="maskRuleKind" class="input" style="max-width:130px" placeholder="类型 如 CORP_KEY" />
                <select id="maskRuleMode" class="input" style="max-width:96px">
                  <option value="prefix">前缀</option>
                  <option value="regex">正则</option>
                </select>
                <input id="maskRuleExpr" class="input" style="flex:1;min-width:140px" placeholder="例如 oc_sk_ 或 正则表达式" />
                <button class="btn sm primary" onclick="addMaskRule()">添加</button>
              </div>
            </div>
          </div>

          <div class="card">
            <div class="card-h">
              <h3>按类型动作 (Actions)</h3>
              <span class="sub">默认 mask；可设为 warn（放行告警）或 block（拦截）</span>
            </div>
            <div class="card-b">
              <div id="maskActionsList" style="margin-bottom:10px"></div>
              <div class="input-row" style="gap:6px;flex-wrap:wrap">
                <input id="maskActionKind" class="input" style="flex:1;min-width:120px" placeholder="类型 如 API_KEY / EMAIL / PHONE" />
                <select id="maskActionVal" class="input" style="max-width:110px">
                  <option value="warn">warn (告警)</option>
                  <option value="block">block (拦截)</option>
                  <option value="mask">mask (默认)</option>
                </select>
                <button class="btn sm primary" onclick="addMaskAction()">设置</button>
              </div>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>实时脱敏测试 (Preview)</h3>
            <span class="sub">试跑当前规则，不会写入占位符记忆</span>
          </div>
          <div class="card-b">
            <textarea id="maskPreviewInput" class="textarea" style="min-height:84px" placeholder="粘贴测试文本（如 API Key、手机号、邮箱、自定义词）..."></textarea>
            <div class="btn-group" style="margin:10px 0">
              <button class="btn sm primary" onclick="runMaskPreview()">测试脱敏</button>
              <span class="sub" id="maskPreviewNote"></span>
            </div>
            <pre id="maskPreviewOut" class="skill-preview-pre" style="display:none;max-height:220px"></pre>
            <div id="maskPreviewHits" class="chip-bar" style="margin-top:8px"></div>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <div>
              <h3>近期脱敏记录</h3>
              <span class="sub" id="maskSummaryText">仅保存在内存中，原始敏感值不落盘</span>
            </div>
            <div class="btn-group">
              <button class="btn sm" onclick="refreshMaskingState()">刷新</button>
              <button class="btn sm danger" onclick="clearMaskRecords()">清空记录</button>
            </div>
          </div>
          <div class="card-b">
            <div class="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th>时间</th>
                    <th>工具</th>
                    <th>状态</th>
                    <th>命中详情</th>
                  </tr>
                </thead>
                <tbody id="maskRecordsBody">
                  <tr><td colspan="4" class="empty">暂无脱敏记录</td></tr>
                </tbody>
              </table>
            </div>
          </div>
        </div>
      </section>

      <!-- 5. Audit Logs -->
      <section class="section" id="sec-logs">
        <div class="sec-head">
          <div>
            <h2>审计日志</h2>
            <p>记录每一次 MCP 工具调用的时间、执行状态与耗时，便于排查和追溯。</p>
          </div>
          <div class="btn-group">
            <label style="display:inline-flex;align-items:center;gap:8px;font-size:13px;color:var(--text-2);cursor:pointer">
              <span>Debug 模式</span>
              <button type="button" class="switch" id="logsDebugModeSwitch" role="switch" aria-checked="false" onclick="toggleDebugMode()"></button>
            </label>
            <label style="display:inline-flex;align-items:center;gap:8px;font-size:13px;color:var(--text-2);cursor:pointer">
              <span>自动刷新</span>
              <button type="button" class="switch" id="autoRefreshSwitch" role="switch" aria-checked="false" onclick="toggleAutoRefresh()"></button>
            </label>
            <button class="btn sm" onclick="loadAll(true)">立即刷新</button>
          </div>
        </div>

        <div class="card">
          <div class="card-h">
            <h3>运行与隧道诊断日志</h3>
            <div class="btn-group">
              <button class="btn sm" type="button" onclick="copyRuntimeLogs(this)">复制脱敏日志</button>
              <button class="btn sm" type="button" onclick="clearRuntimeLogs()">清空</button>
            </div>
          </div>
          <div class="card-b">
            <pre id="runtimeLogsPre" class="mono" style="margin:0;max-height:260px;overflow:auto;padding:10px 12px;border-radius:var(--radius-sm);background:var(--code-bg);border:1px solid var(--border);font-size:12px;line-height:1.55;white-space:pre-wrap;word-break:break-word;color:var(--text-2)">暂无运行日志</pre>
          </div>
        </div>

        <div class="card">
          <div class="card-b">
            <div class="toolbar">
              <input id="logSearch" class="input" type="text" placeholder="按工具名或错误信息筛选..." oninput="renderLogs()" />
              <div class="tabs" id="logStatusTabs">
                <button class="tab active" data-st="all" id="logTabAll">全部</button>
                <button class="tab" data-st="ok" id="logTabOk">成功</button>
                <button class="tab" data-st="err" id="logTabErr">失败</button>
              </div>
            </div>
            <div class="table-wrap">
              <table>
                <thead>
                  <tr>
                    <th style="width:165px">时间</th>
                    <th style="width:74px">状态</th>
                    <th>工具名称</th>
                    <th style="width:90px;text-align:right">耗时</th>
                  </tr>
                </thead>
                <tbody id="logsBody">
                  <tr><td colspan="4" class="empty">加载中...</td></tr>
                </tbody>
              </table>
            </div>
          </div>
        </div>
      </section>
    </main>
  </div>
</div>

<!-- Directory Picker Modal -->
<div class="modal-backdrop" id="dirPickerModal" role="dialog" aria-modal="true">
  <div class="modal wide">
    <div class="modal-b">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:10px">
        <h3 style="margin:0">选择或新建授权目录</h3>
        <div class="btn-group">
          <button type="button" class="btn sm" onclick="browseDir('')">全部磁盘</button>
          <button type="button" class="btn sm" id="dirHomeBtn" onclick="browseDir(dirPicker.home)">用户目录</button>
          <button type="button" class="btn sm" id="dirUpBtn" onclick="browseDir(dirPicker.parent)">↑ 返回上级</button>
        </div>
      </div>
      <div class="endpoint-box" style="padding:7px 10px;margin-bottom:10px">
        <div class="endpoint-text" id="dirCurrentPath">本机全部磁盘</div>
      </div>
      <div class="input-row">
        <input id="dirFilterInput" class="input" type="text" placeholder="筛选当前列表中的文件夹..." oninput="renderDirPickerList()" style="height:32px" />
        <input id="dirNewFolderInput" class="input" type="text" placeholder="新文件夹名..." style="height:32px;max-width:190px" />
        <button type="button" class="btn sm" id="dirMkdirBtn" onclick="mkdirInPicker()">+ 新建文件夹</button>
      </div>
      <div class="dir-list" id="dirPickerList">
        <div class="empty" style="padding:24px">加载中...</div>
      </div>
    </div>
    <div class="modal-f">
      <button type="button" class="btn" onclick="closeDirPicker()">取消</button>
      <button type="button" class="btn primary" id="dirSelectCurBtn" onclick="selectPickedDir()">授权当前目录</button>
    </div>
  </div>
</div>

<!-- Secret Key Modal -->
<div class="modal-backdrop" id="secretModal" role="dialog" aria-modal="true">
  <div class="modal">
    <div class="modal-b">
      <div class="modal-head"><h3>修改 / 重置连接鉴权密钥</h3><button type="button" class="modal-close" onclick="closeSecretModal()" aria-label="关闭">×</button></div>
      <p style="margin-bottom:12px">可手动输入任意自定义密钥（不含空格），或直接点击「随机生成」。修改后当前浏览器会话会自动保持登录。</p>
      <input id="modalSecretInput" class="input mono" type="text" placeholder="输入自定义密钥（留空则点击随机生成）" autocomplete="off" />
    </div>
    <div class="modal-f">
      <button class="btn" onclick="closeSecretModal()">取消</button>
      <button class="btn" onclick="submitSecretModal(true)">随机生成</button>
      <button class="btn primary" onclick="submitSecretModal(false)">保存自定义密钥</button>
    </div>
  </div>
</div>

<!-- MCP Server Add/Edit Modal -->
<div class="modal-backdrop" id="mcpEditModal" role="dialog" aria-modal="true">
  <div class="modal wide">
    <div class="modal-b" style="max-height:78vh;overflow-y:auto">
      <div class="modal-head"><h3 id="mcpModalTitle">添加外部 MCP 服务</h3><button type="button" class="modal-close" onclick="closeMcpModal()" aria-label="关闭">×</button></div>
      <input type="hidden" id="mcpPrevName" />
      <div class="form-grid" style="margin-top:10px">
        <div>
          <div class="kv-label">服务名称 *</div>
          <input id="mcpNameInput" class="input mono" type="text" placeholder="例如 playwright / filesystem / github" />
        </div>
        <div>
          <div class="kv-label">工具前缀 (自动生成 &lt;prefix&gt;__&lt;tool&gt;)</div>
          <input id="mcpPrefixInput" class="input mono" type="text" placeholder="留空默认使用服务名" />
        </div>
      </div>
      <div class="form-grid" style="margin-top:10px">
        <div>
          <div class="kv-label">传输方式</div>
          <select id="mcpTransportInput" class="input" onchange="updateMcpTransportFields()">
            <option value="stdio">stdio（本机命令 / npx / uvx）</option>
            <option value="http">Streamable HTTP（本机或远程 URL）</option>
            <option value="sse">SSE（旧版 EventStream URL）</option>
          </select>
        </div>
        <div>
          <div class="kv-label">调用超时 (ms)</div>
          <input id="mcpTimeoutInput" class="input mono" type="number" min="1000" max="300000" value="30000" />
        </div>
      </div>

      <div id="mcpStdioFields" style="margin-top:10px">
        <div class="kv-label">启动命令 (Command) *</div>
        <input id="mcpCommandInput" class="input mono" type="text" placeholder="例如 npx、uvx、node、python 或可执行文件绝对路径" />
        <div class="kv-label" style="margin-top:10px">参数列表 (Args，每行一个参数)</div>
        <textarea id="mcpArgsInput" class="textarea mono" style="min-height:76px" placeholder="-y&#10;@modelcontextprotocol/server-memory"></textarea>
        <div class="kv-label" style="margin-top:10px">工作目录 (Cwd，可选)</div>
        <input id="mcpCwdInput" class="input mono" type="text" placeholder="例如 E:\work" />
        <div class="kv-label" style="margin-top:10px">环境变量 (KEY=VALUE，每行一个，可选)</div>
        <textarea id="mcpEnvInput" class="textarea mono" style="min-height:68px" placeholder="GITHUB_TOKEN=ghp_xxx"></textarea>
      </div>

      <div id="mcpHttpFields" style="display:none;margin-top:10px">
        <div class="kv-label">服务地址 (URL) *</div>
        <input id="mcpUrlInput" class="input mono" type="text" placeholder="例如 http://127.0.0.1:3000/mcp" />
        <div class="kv-label" style="margin-top:10px">请求头 (Key: Value，每行一个，可选)</div>
        <textarea id="mcpHeadersInput" class="textarea mono" style="min-height:68px" placeholder="Authorization: Bearer xxx"></textarea>
      </div>

      <label style="display:inline-flex;align-items:center;gap:6px;margin-top:12px;font-size:13px;cursor:pointer">
        <input type="checkbox" id="mcpEnabledInput" checked />
        <span>保存后立即启用并连接</span>
      </label>
    </div>
    <div class="modal-f">
      <button type="button" class="btn" id="mcpTestBtn" onclick="testMcpForm()">测试连接</button>
      <button type="button" class="btn" onclick="closeMcpModal()">取消</button>
      <button type="button" class="btn primary" id="mcpSaveBtn" onclick="saveMcpForm()">保存并连接</button>
    </div>
  </div>
</div>

<!-- MCP JSON Import Modal -->
<div class="modal-backdrop" id="mcpImportModal" role="dialog" aria-modal="true">
  <div class="modal wide">
    <div class="modal-b">
      <div class="modal-head"><h3>粘贴 MCP JSON 配置导入</h3><button type="button" class="modal-close" onclick="closeMcpImportModal()" aria-label="关闭">×</button></div>
      <p style="margin-bottom:10px">兼容 Claude Desktop、Cursor、VS Code、Antigravity 的 <span class="mono">{"mcpServers": {...}}</span> 格式。</p>
      <textarea id="mcpImportJson" class="textarea mono" style="min-height:190px" placeholder='{"mcpServers": {"memory": {"command": "npx", "args": ["-y", "@modelcontextprotocol/server-memory"]}}}'></textarea>
      <label style="display:inline-flex;align-items:center;gap:6px;margin-top:10px;font-size:12.5px;color:var(--text-2);cursor:pointer">
        <input type="checkbox" id="mcpImportOverwrite" checked />
        <span>同名服务覆盖现有配置</span>
      </label>
    </div>
    <div class="modal-f">
      <button type="button" class="btn" onclick="closeMcpImportModal()">取消</button>
      <button type="button" class="btn primary" onclick="submitMcpImport()">导入并连接</button>
    </div>
  </div>
</div>

<!-- Skill Preview Modal -->
<div class="modal-backdrop" id="skillPreviewModal" role="dialog" aria-modal="true">
  <div class="modal wide">
    <div class="modal-b">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-bottom:8px;flex-wrap:wrap">
        <h3 id="skillPreviewTitle" style="margin:0">Skill 内容</h3>
        <span class="tag mono" id="skillPreviewSource">-</span>
      </div>
      <div class="mono" id="skillPreviewPath" style="font-size:12px;color:var(--text-3);margin-bottom:10px;word-break:break-all">-</div>
      <pre class="skill-preview-pre" id="skillPreviewBody">加载中...</pre>
    </div>
    <div class="modal-f">
      <button type="button" class="btn" onclick="copyText(skillState.previewPath || '', '已复制 SKILL.md 路径', this)">复制路径</button>
      <button type="button" class="btn" onclick="openPreviewSkillDir()">打开目录</button>
      <button type="button" class="btn primary" onclick="closeSkillPreviewModal()">关闭</button>
    </div>
  </div>
</div>

<!-- MCP Local Client Discovery Modal -->
<div class="modal-backdrop" id="mcpDiscoverModal" role="dialog" aria-modal="true">
  <div class="modal wide">
    <div class="modal-b" style="max-height:72vh;overflow-y:auto">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:6px">
        <h3 style="margin:0">扫描本机已配置的 MCP 服务</h3>
        <div class="btn-group">
          <button type="button" class="btn sm" onclick="selectMcpDiscover('available')">仅选可用</button>
          <button type="button" class="btn sm" onclick="selectMcpDiscover('all')">全选</button>
          <button type="button" class="btn sm" onclick="selectMcpDiscover('none')">清空</button>
        </div>
      </div>
      <p style="margin-bottom:10px">自动检测 CC-Switch、CC-Switch Plus、Magpie（含已停用/隐藏项）以及 Claude Desktop、Claude Code、Cursor、Windsurf、Antigravity、Gemini CLI、Codex、VS Code 中的 MCP 配置（默认仅勾选本机可执行且尚未导入的项）。</p>
      <div id="mcpDiscoverList"><div class="empty" style="padding:20px">正在扫描...</div></div>
      <label style="display:inline-flex;align-items:center;gap:6px;margin-top:8px;font-size:12.5px;color:var(--text-2);cursor:pointer">
        <input type="checkbox" id="mcpDiscoverAutoEnable" />
        <span>导入后立即启用并连接（默认导入为停用，避免一次拉起过多服务，按需再开启）</span>
      </label>
    </div>
    <div class="modal-f">
      <button type="button" class="btn" onclick="closeMcpDiscoverModal()">取消</button>
      <button type="button" class="btn primary" id="mcpDiscoverImportBtn" onclick="submitMcpDiscover()">导入所选 MCP</button>
    </div>
  </div>
</div>

<!-- Confirm Modal -->
<div class="modal-backdrop" id="confirmModal" role="dialog" aria-modal="true">
  <div class="modal">
    <div class="modal-b">
      <div class="modal-head"><h3 id="modalTitle">确认操作</h3><button type="button" class="modal-close" onclick="closeModal()" aria-label="关闭">×</button></div>
      <p id="modalDesc"></p>
    </div>
    <div class="modal-f">
      <button class="btn" onclick="closeModal()">取消</button>
      <button class="btn danger" id="modalConfirmBtn">确认</button>
    </div>
  </div>
</div>

<div class="toasts" id="toasts"></div>

<script>
let I18N = window.localMcpI18n || { lang: 'en', configured: 'auto', htmlTag: 'en', languages: [], dict: {} };
const _i18nOrigText = new WeakMap();

function i18nHtmlTag() {
  return I18N.htmlTag || 'en';
}

function t(key, ...args) {
  let s = (I18N.dict && Object.prototype.hasOwnProperty.call(I18N.dict, key)) ? I18N.dict[key] : key;
  if (args.length > 0) {
    s = s.replace(/\{(\d+)\}/g, (_, i) => (args[Number(i)] !== undefined ? String(args[Number(i)]) : ''));
  }
  return s;
}

function applyI18n(root) {
  const target = root || document.body;
  if (!target) return;
  const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
  let node;
  while ((node = walker.nextNode())) {
    const p = node.parentElement;
    if (!p) continue;
    const tag = p.tagName;
    if (tag === 'SCRIPT' || tag === 'STYLE' || tag === 'CODE' || tag === 'PRE') continue;
    let orig = _i18nOrigText.get(node);
    if (orig === undefined) {
      orig = node.nodeValue || '';
      if (!/[\u4e00-\u9fff]/.test(orig)) continue;
      _i18nOrigText.set(node, orig);
    }
    const lead = orig.match(/^\s*/)[0];
    const trail = orig.match(/\s*$/)[0];
    const core = orig.trim();
    if (!core) continue;
    const next = lead + t(core) + trail;
    if (node.nodeValue !== next) node.nodeValue = next;
  }
  const attrs = [
    ['title', 'i18nTitle'],
    ['placeholder', 'i18nPh'],
    ['aria-label', 'i18nAria']
  ];
  const els = target.querySelectorAll ? target.querySelectorAll('[title],[placeholder],[aria-label]') : [];
  for (const el of els) {
    for (const [attr, dsKey] of attrs) {
      let orig = el.dataset[dsKey];
      if (orig === undefined) {
        const cur = el.getAttribute(attr);
        if (!cur || !/[\u4e00-\u9fff]/.test(cur)) continue;
        orig = cur;
        el.dataset[dsKey] = orig;
      }
      const next = t(orig);
      if (el.getAttribute(attr) !== next) el.setAttribute(attr, next);
    }
  }
}

function renderLangSelectors() {
  const langs = I18N.languages || [];
  const opts = '<option value="auto">' + esc(t('跟随系统 (Auto)')) + '</option>' +
    langs.map(l => '<option value="' + esc(l.code) + '">' + esc(l.nativeName) + '</option>').join('');
  for (const id of ['langSelect', 'settingsLangSelect']) {
    const sel = document.getElementById(id);
    if (!sel) continue;
    sel.innerHTML = opts;
    sel.value = I18N.configured || 'auto';
  }
}

async function setUILanguage(val) {
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ uiLanguage: val })
    });
    const res = await fetch('/api/ui/i18n?lang=' + encodeURIComponent(val));
    const data = await res.json();
    if (data && data.ok) {
      I18N = {
        lang: data.lang,
        configured: val,
        htmlTag: data.htmlTag || 'en',
        languages: data.languages || I18N.languages,
        dict: data.dict || {}
      };
      document.documentElement.lang = I18N.htmlTag;
      renderLangSelectors();
      applyI18n(document.body);
      const activeSec = document.querySelector('.section.active')?.id?.replace(/^sec-/, '') || 'overview';
      document.getElementById('topTitle').textContent = t(sectionTitles[activeSec] || '控制台');
      if (state.data) {
        renderOverview();
        renderTunnel();
        renderPermissions();
        renderRoots();
        renderSettings();
        renderSkills();
        renderLogs();
        renderMcpServers();
        if (fileState.loaded) { renderFileEntries(); renderFileShares(); }
        applyI18n(document.body);
      }
      const found = (I18N.languages || []).find(l => l.code === val);
      toast(t('已切换语言：{0}', val === 'auto' ? t('跟随系统 (Auto)') : (found ? found.nativeName : val)));
    }
  } catch (err) {
    toast(err.message || t('保存失败'), true);
    renderLangSelectors();
  }
}

const state = {
  data: null,
  revealed: false,
  snippet: 'gemini',
  logFilter: 'all',
  selectedTunnelMode: 'auto',
  tunnelBusy: false,
  autoRefresh: false,
  autoTimer: null,
  uptimeBase: 0,
  uptimeFetchedAt: Date.now(),
  showAllEngines: false,
  slowRetries: 0,
  slowTimer: null,
  _planDirty: false
};

const permGroups = {
  gemini: [
    { key: 'geminiNativeApproval', title: 'Google Gemini 原生平台审批（越界自动拦截）', env: 'GEMINI_NATIVE_APPROVAL', desc: '开启后：授权工作目录内的读写、命令、Skill 与子 MCP 免确认自动执行；任何越出工作目录的操作将强制转交 external_* / workspace_switch 工具，直接在 Google Gemini 聊天界面弹出确认卡片审批，Windows 本机零弹窗。' },
    { key: 'planModeGate', title: '强制先规划模式（Plan Mode 代码级硬门禁）', env: 'PLAN_MODE_GATE', desc: '开启后服务端代码层拦截未规划的写入/编辑/终端命令；合规走完流程静默零触发，可在左侧「扩展与监控 → 规划门禁」配置顿号白名单、单轮锁与动态状态提示词。' },
    { key: 'autoSyncClaudeMcp', title: 'Claude Code 子 MCP 零配置自动同步', env: 'AUTO_SYNC_CLAUDE_MCP', desc: '自动扫描并挂载工作区 .mcp.json、~/.claude.json（含项目级配置）及已安装 Claude 插件中的子 MCP 服务。' },
    { key: 'autoEnableSkills', title: '本地 Skills 自动启用', env: 'AUTO_ENABLE_SKILLS', desc: '自动启用工作区 .claude/skills、插件技能与全局 ~/.claude/skills，新增技能无需手动勾选即可被按需读取。' }
  ],
  core: [
    { key: 'allowWrites', title: '文件写入与编辑', env: 'ALLOW_WRITES', desc: '允许创建、修改、补丁和传输授权目录内的文件。' },
    { key: 'allowShell', title: '终端与命令执行', env: 'ALLOW_SHELL', desc: '允许在受限安全命令集下执行 Shell / PowerShell 命令。' },
    { key: 'allowUnsafeShell', title: '无限制命令执行', env: 'ALLOW_UNSAFE_SHELL', desc: '解除安全命令白名单限制，允许执行任意本机命令。', risk: true },
    { key: 'allowOpen', title: '打开本地应用与链接', env: 'ALLOW_OPEN', desc: '允许通过系统默认程序打开文件、目录或网页 URL。' }
  ],
  desktop: [
    { key: 'allowScreenshot', title: '屏幕截图', env: 'ALLOW_SCREENSHOT', desc: '允许截取当前桌面画面供客户端分析。' },
    { key: 'allowGui', title: '键鼠与桌面控制', env: 'ALLOW_GUI', desc: '允许移动鼠标、点击、输入文本及后台窗口自动化。' },
    { key: 'allowAgents', title: '多智能体调度', env: 'ALLOW_AGENTS', desc: '允许发现本机会话并向 Claude / Codex / Gemini 等引擎分发任务。' }
  ]
};

const sectionTitles = {
  overview: '概览与接入',
  tunnel: '公网隧道',
  files: '文件传输',
  permissions: '权限控制',
  masking: '隐私脱敏',
  roots: '授权目录',
  mcp: '外部 MCP 聚合',
  skills: '技能与规则',
  planmode: 'Plan Mode 规划门禁',
  settings: '服务与安全',
  logs: '审计日志'
};

const tunnelDescriptions = {
  auto: '自动优先使用 Cloudflare Quick，否则回退到 localhost.run SSH 隧道。',
  cloudflare_quick: '零配置免费临时公网 HTTPS（trycloudflare.com），首次使用自动下载 cloudflared。',
  cloudflare_auth: '使用自有 Cloudflare Zero Trust Token 绑定固定自定义域名，首次使用自动下载 cloudflared。',
  tunnl_gg: '基于 SSH 的轻量公网反向隧道（tunnl.gg），支持自动下载 SSH 或内置纯 Go SSH 直连。',
  localhost_run: '基于 SSH 的即时 HTTPS 隧道（lhr.life），支持自动下载 SSH 或内置纯 Go SSH 直连。',
  frp_custom: '连接到自建 FRP 服务端并绑定自定义域名，自动复用已有 frpc 或首次自动下载。',
  tailscale_funnel: '通过 Tailscale Funnel 直接暴露公网 HTTPS，优先使用本机 Tailscale 或自动下载免装版 tsfunnel。',
  p2p_direct: '内置纯 Go UDP P2P 直接打洞（STUN NAT 探测 + 对称 NAT 端口预测 + UPnP/NAT-PMP + X25519/ChaCha20-Poly1305 端到端加密），支持局域网/DDNS 直连与自建信令打洞。',
  local: '关闭公网穿透，仅允许本机 127.0.0.1 回环访问，可选开启同端口本地 HTTPS。'
};

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

function toast(msg, isErr) {
  const el = document.createElement('div');
  el.className = 'toast' + (isErr ? ' err' : '');
  el.textContent = t(String(msg ?? ''));
  document.getElementById('toasts').appendChild(el);
  setTimeout(() => { el.style.opacity = '0'; el.style.transition = 'opacity .2s'; setTimeout(() => el.remove(), 220); }, 2400);
}

async function api(path, opts) {
  const res = await fetch(path, opts);
  if (res.status === 401) { location.href = '/admin'; return null; }
  const data = await res.json().catch(() => ({ ok: false, error: t('响应解析失败') }));
  if (!res.ok || data.ok === false) throw new Error(data.error || ('HTTP ' + res.status));
  if (data.savedAt) markSaved(data.savedAt);
  return data;
}

function markSaved(iso) {
  const tag = document.getElementById('saveStatusTag');
  if (!tag) return;
  const d = iso ? new Date(iso) : new Date();
  const ts = isNaN(d.getTime()) ? '' : (' ' + d.toLocaleTimeString(i18nHtmlTag(), { hour12: false }));
  tag.textContent = t('已保存') + ts;
  tag.className = 'tag ok';
  tag.style.display = '';
}

async function saveAllConfig() {
  const btn = document.getElementById('saveAllBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/ui/admin/save', { method: 'POST' });
    toast(t('已保存全部配置到 {0}', res?.envFilePath || '.env'));
  } catch (err) {
    toast(err.message || t('保存失败'), true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function maskUrl(url) {
  if (!url) return '';
  return url.replace(/([?&]secret-key=)([^&]+)/i, '$1••••••••••••••••');
}

function formatUptime(sec) {
  sec = Math.max(0, Math.floor(sec));
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  if (d > 0) return d + 'd ' + h + 'h ' + m + 'm';
  if (h > 0) return h + 'h ' + m + 'm ' + s + 's';
  if (m > 0) return m + 'm ' + s + 's';
  return s + 's';
}

function formatTime(iso) {
  if (!iso) return '-';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString(i18nHtmlTag(), { hour12: false }) + '.' + String(d.getMilliseconds()).padStart(3, '0');
}

function formatExpiry(iso) {
  if (!iso) return '-';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  const diffMin = Math.round((d.getTime() - Date.now()) / 60000);
  const hhmm = d.toLocaleTimeString(i18nHtmlTag(), { hour: '2-digit', minute: '2-digit', hour12: false });
  const now = new Date();
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
  const datePart = sameDay ? hhmm : ((d.getMonth() + 1) + '/' + d.getDate() + ' ' + hhmm);
  if (diffMin <= 0) return t('即将过期 · {0}', datePart);
  if (diffMin < 60) return t('剩余 {0} 分钟 · {1}', diffMin, datePart);
  const hrs = Math.floor(diffMin / 60);
  const mins = diffMin % 60;
  return mins > 0 ? t('剩余 {0} 小时 {1} 分 · {2}', hrs, mins, datePart) : t('剩余 {0} 小时 · {1}', hrs, datePart);
}

function buildSnippet(type) {
  const d = state.data;
  if (!d) return '';
  const url = state.revealed ? d.mcpUrl : maskUrl(d.mcpUrl);
  const slug = (d.serverName || 'localmcp').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || 'localmcp';
  if (type === 'gemini') {
    const cleanEndpoint = (d.mcpUrl || '').split('?')[0];
    const shownKey = state.revealed ? (d.secretKey || '') : '••••••••••••••••';
    return [
      '# 接入 Google Gemini 网页版 / 手机 App（免装 Tailscale 客户端）',
      '',
      '【方式 A：URL 密钥直连（最快，推荐）】',
      '1. 若当前为本地模式，先在左侧「公网隧道」选择「自动选择」或「Cloudflare Quick / Tunnl.gg」一键生成公网 HTTPS 地址。',
      '2. 在 Google Gemini 自定义 MCP 连接器 URL 填入（含完整密钥）：',
      '   ' + url,
      '',
      '【方式 B：OAuth 2.1 标准授权配对】',
      '1. 在 Google Gemini 自定义 MCP 连接器 URL 填入基础地址：',
      '   ' + cleanEndpoint,
      '2. 点击连接后，在弹出的授权页面输入上方 Secret Key 完成绑定：',
      '   ' + shownKey,
      '',
      '【Gemini 原生审批边界】',
      '- 授权工作目录 (' + ((d.allowedRoots || []).join(', ') || '.') + ') 内：文件/命令/Skill/子 MCP 自动放行免确认。',
      '- 工作目录外或切换目录：自动通过 external_fs / external_shell / external_sub_mcp / workspace_switch 在 Google Gemini 聊天框弹出原生审批卡片，Windows 本机零弹窗！'
    ].join('\n');
  }
  if (type === 'claude') {
    return JSON.stringify({ mcpServers: { [slug]: { url } } }, null, 2);
  }
  if (type === 'stdio') {
    const exe = d.executablePath || 'localmcp';
    const args = ['stdio', '--full-control'];
    if (Array.isArray(d.allowedRoots) && d.allowedRoots.length) {
      const sep = d.platform === 'win32' ? ';' : ':';
      args.push('--root', d.allowedRoots.join(sep));
    }
    return JSON.stringify({ mcpServers: { [slug]: { command: exe, args } } }, null, 2);
  }
  if (type === 'generic') {
    return JSON.stringify({ name: d.serverName, transport: 'streamable-http', url }, null, 2);
  }
  const isLocalSelfSigned = !d.publicMcpUrl && !!d.localHttps && d.localTls?.source !== 'custom';
  return 'curl ' + (isLocalSelfSigned ? '-k ' : '') + '-s -X POST \\\n  -H "Content-Type: application/json" \\\n  -d \'{"jsonrpc":"2.0","id":1,"method":"tools/list"}\' \\\n  "' + url + '"';
}

const permPresets = {
  readonly: { label: '仅只读', desc: '仅允许读取文件与检索，禁止修改文件、执行命令和桌面控制。', flags: { allowWrites: false, allowShell: false, allowUnsafeShell: false, allowScreenshot: false, allowOpen: false, allowGui: false, allowAgents: true } },
  dev: { label: '开发模式', desc: '允许读写文件、安全白名单命令与截图，禁止任意命令与键鼠控制。', flags: { allowWrites: true, allowShell: true, allowUnsafeShell: false, allowScreenshot: true, allowOpen: true, allowGui: false, allowAgents: true } },
  full: { label: '完全控制', desc: '已开放全部读写、任意命令与桌面键鼠自动化能力，请妥善保管密钥。', flags: { allowWrites: true, allowShell: true, allowUnsafeShell: true, allowScreenshot: true, allowOpen: true, allowGui: true, allowAgents: true } }
};
const corePermKeys = Object.keys(permPresets.readonly.flags);
function countCoreEnabledPerms(perms) {
  return corePermKeys.filter(k => !!perms[k]).length;
}

function detectPermPreset(perms) {
  for (const [key, item] of Object.entries(permPresets)) {
    if (Object.keys(item.flags).every(k => !!perms[k] === !!item.flags[k])) return key;
  }
  return 'custom';
}

function renderOverviewTunnelSummary() {
  const d = state.data;
  if (!d) return;
  const tu = d.tunnel || {};
  const phase = tu.phase || tu.status || 'stopped';
  const port = d.port || 8787;
  const providerLabel = tu.resolvedProvider || tu.mode || '';
  const hasPublic = !!tu.publicUrl && (tu.status === 'connected' || phase === 'connected' || phase === 'degraded');
  const isLocalHttps = !hasPublic && !!d.localHttps;

  const mPort = document.getElementById('mPort');
  const mMode = document.getElementById('mMode');
  const modeBadge = document.getElementById('overviewModeBadge');
  const localHint = document.getElementById('overviewLocalHint');

  if (tunnelSync.adminDisconnected) {
    if (mPort) mPort.textContent = t('连接中断');
    if (mMode) mMode.textContent = t('与管理服务失联 · 自动探测恢复中');
    if (modeBadge) { modeBadge.textContent = t('失联'); modeBadge.className = 'tag err'; }
    if (localHint) localHint.style.display = 'none';
  } else if (hasPublic && phase === 'degraded') {
    if (mPort) mPort.textContent = t('公网 HTTPS');
    if (mMode) mMode.textContent = t('通道 · {0} · 探测异常', providerLabel);
    if (modeBadge) { modeBadge.textContent = t('探测异常'); modeBadge.className = 'tag warn'; }
    if (localHint) localHint.style.display = 'none';
  } else if (hasPublic) {
    if (mPort) mPort.textContent = t('公网 HTTPS');
    if (mMode) mMode.textContent = t('通道 · {0}', providerLabel);
    if (modeBadge) { modeBadge.textContent = t('公网 HTTPS'); modeBadge.className = 'tag ok'; }
    if (localHint) localHint.style.display = 'none';
  } else if (phase === 'reconnecting' || phase === 'retry_wait') {
    if (mPort) mPort.textContent = t('隧道重连中');
    if (mMode) mMode.textContent = t('端口 :{0} · 自动重连中', port);
    if (modeBadge) { modeBadge.textContent = t('重连中'); modeBadge.className = 'tag warn'; }
    if (localHint) localHint.style.display = '';
  } else if (phase === 'starting' || tu.status === 'connecting') {
    if (mPort) mPort.textContent = t('隧道连接中');
    if (mMode) mMode.textContent = t('端口 :{0} · 正在建立隧道', port);
    if (modeBadge) { modeBadge.textContent = t('连接中'); modeBadge.className = 'tag warn'; }
    if (localHint) localHint.style.display = '';
  } else if (phase === 'error' || tu.status === 'error') {
    if (mPort) mPort.textContent = isLocalHttps ? t('本地 HTTPS') : (':' + port);
    if (mMode) mMode.textContent = t('端口 :{0} · 隧道异常', port);
    if (modeBadge) { modeBadge.textContent = t('异常'); modeBadge.className = 'tag err'; }
    if (localHint) localHint.style.display = '';
  } else {
    if (mPort) mPort.textContent = isLocalHttps ? t('本地 HTTPS') : (':' + port);
    if (mMode) {
      mMode.textContent = d.connectionMode === 'local'
        ? (isLocalHttps ? t('端口 :{0} · 本地 HTTPS + HTTP', port) : t('仅本地回环访问'))
        : (isLocalHttps ? t('端口 :{0} · 本地 HTTPS', port) : t('端口 :{0} · 未连隧道', port));
    }
    if (modeBadge) {
      modeBadge.textContent = isLocalHttps ? t('本地 HTTPS') : t('仅本地');
      modeBadge.className = 'tag ' + (isLocalHttps ? 'ok' : '');
    }
    if (localHint) localHint.style.display = '';
  }

  const tb = document.getElementById('navTunnelBadge');
  if (tb) {
    tb.className = 'nav-badge';
    if (tunnelSync.adminDisconnected) {
      tb.textContent = t('失联');
      tb.style.background = 'var(--err-bg)';
      tb.style.color = 'var(--err)';
    } else if (phase === 'degraded') {
      tb.textContent = t('检测中');
      tb.style.background = 'var(--warn-bg)';
      tb.style.color = 'var(--warn)';
    } else if (phase === 'reconnecting' || phase === 'retry_wait') {
      tb.textContent = t('重连中');
      tb.style.background = 'var(--warn-bg)';
      tb.style.color = 'var(--warn)';
    } else if (phase === 'starting' || tu.status === 'connecting') {
      tb.textContent = t('连接中');
      tb.style.background = 'var(--warn-bg)';
      tb.style.color = 'var(--warn)';
    } else if (tu.status === 'connected' || phase === 'connected') {
      tb.textContent = t('已连接');
      tb.style.background = 'var(--ok-bg)';
      tb.style.color = 'var(--ok)';
    } else if (phase === 'error' || tu.status === 'error') {
      tb.textContent = t('异常');
      tb.style.background = 'var(--err-bg)';
      tb.style.color = 'var(--err)';
    } else {
      tb.textContent = t('本地');
      tb.style.background = '';
      tb.style.color = '';
    }
  }
}

function renderOverview() {
  const d = state.data;
  if (!d) return;
  document.getElementById('sideName').textContent = d.serverName || 'LocalMCP';
  document.title = t('{0} · 控制台', d.serverName || 'LocalMCP');
  document.getElementById('deviceIdTag').textContent = d.deviceId || '-';
  document.getElementById('mUptime').textContent = formatUptime(state.uptimeBase);
  document.getElementById('mPlatform').textContent = (d.platform || 'go') + ' · v' + (d.version || '');
  renderOverviewTunnelSummary();
  document.getElementById('mRoots').textContent = String((d.allowedRoots || []).length);
  const perms = d.permissions || {};
  const enabledPerms = countCoreEnabledPerms(perms);
  const presetKey = detectPermPreset(perms);
  document.getElementById('mPerms').textContent = enabledPerms + ' / ' + corePermKeys.length;
  const permLvl = document.getElementById('mPermLevel');
  if (permLvl) permLvl.textContent = permPresets[presetKey] ? t('当前：{0}', t(permPresets[presetKey].label)) : t('当前：自定义权限组合');
  document.getElementById('navPermCount').textContent = enabledPerms + '/' + corePermKeys.length;
  document.getElementById('navRootCount').textContent = String((d.allowedRoots || []).length);
  document.getElementById('navLogCount').textContent = String((d.recentEvents || []).length);

  document.getElementById('mcpUrlText').textContent = state.revealed ? (d.mcpUrl || '') : maskUrl(d.mcpUrl || '');
  const ovSk = document.getElementById('overviewSecretText');
  if (ovSk) ovSk.textContent = state.revealed ? (d.secretKey || '') : '••••••••••••••••••••••••';
  document.getElementById('snippetCode').textContent = buildSnippet(state.snippet);
}

const defaultTunnelProviders = [
  { id: 'auto', name: '自动选择', available: true, autoDownload: false },
  { id: 'cloudflare_quick', name: 'Cloudflare Quick', available: true, autoDownload: true },
  { id: 'cloudflare_auth', name: 'Cloudflare Tunnel', available: true, autoDownload: true },
  { id: 'tunnl_gg', name: 'Tunnl.gg (SSH)', available: true, autoDownload: false },
  { id: 'localhost_run', name: 'localhost.run (SSH)', available: true, autoDownload: false },
  { id: 'frp_custom', name: '自定义 FRP', available: true, autoDownload: false },
  { id: 'tailscale_funnel', name: 'Tailscale Funnel', available: true, autoDownload: true },
  { id: 'p2p_direct', name: 'P2P 直连打洞 (UDP)', available: true, autoDownload: false },
  { id: 'local', name: '仅本地回环', available: true, autoDownload: false }
];

function renderTunnel() {
  const t = state.data?.tunnel || { status: 'local', mode: 'local', providers: defaultTunnelProviders };
  if (!state._tunnelInit && state.data) {
    state.selectedTunnelMode = t.mode || 'local';
    state._tunnelInit = true;
  }
  const tag = document.getElementById('tunnelStatusTag');
  const sub = document.getElementById('tunnelProviderSub');
  const connBox = document.getElementById('tunnelConnectedBox');
  const localHint = document.getElementById('tunnelLocalHint');
  const errBox = document.getElementById('tunnelErrorBox');
  const warnBox = document.getElementById('tunnelWarningBox');

  const phase = t.phase || t.status || 'stopped';
  const liveMeta = document.getElementById('tunnelLiveMeta');
  const liveMetaText = document.getElementById('tunnelLiveMetaText');
  const retryBtn = document.getElementById('tunnelRetryNowBtn');

  if (tunnelSync.adminDisconnected) {
    tag.textContent = window.t('状态未知（管理连接中断）');
    tag.className = 'tag err';
    sub.textContent = window.t('无法连接管理服务，正在尝试恢复同步...');
    connBox.style.display = 'none';
    localHint.style.display = 'none';
  } else if (phase === 'degraded') {
    tag.textContent = t.consecutiveProbeFailures >= 2 ? window.t('连接异常，正在确认') : window.t('连接异常，正在检测');
    tag.className = 'tag warn';
    sub.textContent = window.t('当前通道：{0}（健康检查异常）', t.resolvedProvider || t.mode);
    connBox.style.display = t.publicUrl ? '' : 'none';
    localHint.style.display = t.publicUrl ? 'none' : '';
    if (t.publicUrl) document.getElementById('tunnelPublicUrl').textContent = t.publicUrl;
  } else if (phase === 'reconnecting') {
    tag.textContent = window.t('正在恢复连接...');
    tag.className = 'tag warn';
    sub.textContent = window.t('正在自动重连：{0}（第 {1} 次）', t.resolvedProvider || t.mode, t.retryAttempt || 1);
    connBox.style.display = 'none';
    localHint.style.display = '';
  } else if (phase === 'retry_wait') {
    tag.textContent = window.t('等待自动重试');
    tag.className = 'tag warn';
    sub.textContent = window.t('通道 {0} 已排期自动重连（第 {1} 次）', t.resolvedProvider || t.mode, t.retryAttempt || 1);
    connBox.style.display = 'none';
    localHint.style.display = '';
  } else if (t.status === 'connected' && t.publicUrl) {
    tag.textContent = window.t('公网已连接');
    tag.className = 'tag ok';
    sub.textContent = window.t('当前通道：{0}', t.resolvedProvider || t.mode);
    connBox.style.display = '';
    localHint.style.display = 'none';
    document.getElementById('tunnelPublicUrl').textContent = t.publicUrl;
  } else if (t.status === 'connecting' || phase === 'starting') {
    tag.textContent = window.t('连接中...');
    tag.className = 'tag warn';
    sub.textContent = window.t('正在建立通道：{0}', t.resolvedProvider || t.mode);
    connBox.style.display = 'none';
    localHint.style.display = '';
  } else if (t.status === 'error') {
    tag.textContent = window.t('连接失败');
    tag.className = 'tag err';
    sub.textContent = window.t('最近尝试：{0}', t.resolvedProvider || t.mode);
    connBox.style.display = 'none';
    localHint.style.display = '';
  } else {
    tag.textContent = window.t('仅本地模式');
    tag.className = 'tag';
    sub.textContent = window.t('未启用公网穿透');
    connBox.style.display = 'none';
    localHint.style.display = '';
  }

  if (liveMeta && liveMetaText && retryBtn) {
    const metaParts = [];
    if (phase === 'retry_wait' && t.nextRetryAt) {
      const remSec = Math.max(0, Math.ceil((new Date(t.nextRetryAt).getTime() - Date.now()) / 1000));
      metaParts.push(window.t('第 {0} 次自动重连，预计 {1}s 后重试', t.retryAttempt || 1, remSec));
    } else if (phase === 'reconnecting') {
      metaParts.push(window.t('正在执行第 {0} 次自动重连...', t.retryAttempt || 1));
    }
    if (t.failureReason) {
      metaParts.push(window.t('原因：{0}', t.failureReason));
    }
    if (t.lastHealthyAt) {
      metaParts.push(window.t('最近健康：{0}', formatTime(t.lastHealthyAt)));
    }
    if (tunnelSync.degradedPolling && !tunnelSync.adminDisconnected) {
      metaParts.push(window.t('实时推送降级轮询中'));
    }
    const showRetry = !tunnelSync.adminDisconnected && (phase === 'retry_wait' || phase === 'error' || phase === 'degraded') && t.mode && t.mode !== 'local';
    if (metaParts.length > 0 || showRetry) {
      liveMeta.style.display = 'flex';
      liveMetaText.textContent = metaParts.join(' · ');
      retryBtn.style.display = showRetry ? '' : 'none';
    } else {
      liveMeta.style.display = 'none';
    }
  }

  if (t.lastError) {
    errBox.style.display = '';
    errBox.textContent = t.lastError;
  } else {
    errBox.style.display = 'none';
  }
  if (warnBox) {
    if (t.warning) {
      warnBox.style.display = '';
      warnBox.textContent = t.warning;
    } else {
      warnBox.style.display = 'none';
    }
  }
  const cfOriginHint = document.getElementById('cfOriginHint');
  if (cfOriginHint) {
    const port = (state.data && state.data.port) ? state.data.port : 8787;
    cfOriginHint.textContent = 'http://127.0.0.1:' + port;
  }

  const dlWrap = document.getElementById('tunnelDownloadWrap');
  const dlBar = document.getElementById('tunnelDownloadBar');
  const dlText = document.getElementById('tunnelDownloadText');
  if (dlWrap && dlBar && dlText) {
    if (t.download && t.status === 'connecting') {
      const dl = t.download;
      dlWrap.style.display = '';
      const pct = dl.stage === 'extracting' ? 100 : Math.max(4, Number(dl.percent || 0));
      dlBar.style.width = pct + '%';
      const src = dl.source ? (' (' + dl.source + (dl.totalAttempts > 1 ? (' ' + (dl.attempt || 1) + '/' + dl.totalAttempts) : '') + ')') : '';
      if (dl.stage === 'probing') {
        dlText.textContent = window.t('正在并行测速选择最快下载源 ({0})...', dl.name || 'client');
      } else if (dl.stage === 'extracting') {
        dlText.textContent = window.t('正在解压并校验 {0}...', dl.name || 'client');
      } else if (dl.stage === 'downloading') {
        const mb = ((dl.downloadedBytes || 0) / 1048576).toFixed(1);
        const tot = dl.totalBytes ? (' / ' + (dl.totalBytes / 1048576).toFixed(1) + ' MB') : ' MB';
        const spd = dl.speedBytesPerSec ? (' · ' + formatSpeed(dl.speedBytesPerSec)) : '';
        const eta = dl.etaSeconds > 0 ? (' · ' + window.t('剩余约 {0}s', dl.etaSeconds)) : '';
        const resumed = dl.resumedBytes > 0 ? (' · ' + window.t('断点续传')) : '';
        const pctStr = dl.totalBytes ? (' (' + (dl.percent || 0) + '%)') : '';
        dlText.textContent = window.t('正在下载 {0}', (dl.name || 'client') + src + ': ' + mb + tot + pctStr + spd + eta + resumed);
      } else {
        dlText.textContent = window.t('正在连接下载源 {0}...', (dl.name || 'client') + src);
      }
    } else {
      dlWrap.style.display = 'none';
    }
  }

  const cfHost = document.getElementById('cfHostInput');
  if (document.activeElement !== cfHost) cfHost.value = t.cfHostname || '';
  const frpSrv = document.getElementById('frpServerInput');
  if (document.activeElement !== frpSrv) frpSrv.value = t.frpServer || '';
  const frpPort = document.getElementById('frpPortInput');
  if (document.activeElement !== frpPort) frpPort.value = t.frpPort || 7000;
  const frpDom = document.getElementById('frpDomainInput');
  if (document.activeElement !== frpDom) frpDom.value = t.frpDomain || '';
  const tsHost = document.getElementById('tsHostInput');
  if (tsHost && document.activeElement !== tsHost) tsHost.value = t.tsHostname || '';
  const p2pSig = document.getElementById('p2pSignalInput');
  if (p2pSig && document.activeElement !== p2pSig) p2pSig.value = t.p2pSignalUrl || '';
  const p2pPort = document.getElementById('p2pPortInput');
  if (p2pPort && document.activeElement !== p2pPort) p2pPort.value = t.p2pPort || '';
  const p2pExtHost = document.getElementById('p2pExtHostInput');
  if (p2pExtHost && document.activeElement !== p2pExtHost) p2pExtHost.value = t.p2pExternalHost || '';
  const p2pExtPort = document.getElementById('p2pExtPortInput');
  if (p2pExtPort && document.activeElement !== p2pExtPort) p2pExtPort.value = t.p2pExternalPort || '';
  const p2pStun = document.getElementById('p2pStunInput');
  if (p2pStun && document.activeElement !== p2pStun) p2pStun.value = t.p2pStunServers || '';
  const p2pUpnp = document.getElementById('p2pUpnpInput');
  if (p2pUpnp && document.activeElement !== p2pUpnp) p2pUpnp.checked = !!t.p2pUpnp;
  const p2pBox = document.getElementById('p2pStatusBox');
  if (p2pBox) {
    if (t.p2p && t.p2p.running) {
      const p = t.p2p;
      const lines = [
        'UDP Port: ' + (p.listenPort || '-') + '  |  NAT: ' + (p.natType || 'unknown') + (p.portStride ? (' (stride ' + (p.portStride > 0 ? '+' : '') + p.portStride + ')') : ''),
        p.externalAddr ? ('STUN External: ' + p.externalAddr) : '',
        p.upnpAddr ? ('UPnP Mapped: ' + p.upnpAddr) : '',
        p.signalUrl ? ('Signal: ' + p.signalUrl + ' (' + (p.signalOnline ? 'online' : (p.signalError || 'connecting')) + ')') : '',
        p.connectUri ? ('Connect URI: ' + p.connectUri) : '',
        'Active P2P Peers: ' + ((p.peers && p.peers.length) ? p.peers.map(x => x.remoteAddr + ' [' + x.route + (x.rttMs ? ', ' + x.rttMs + 'ms' : '') + ']').join(', ') : '0')
      ].filter(Boolean);
      p2pBox.textContent = lines.join('\n');
      p2pBox.style.whiteSpace = 'pre-wrap';
      p2pBox.style.display = '';
    } else {
      p2pBox.style.display = 'none';
    }
  }
  const cfTag = document.getElementById('cfTokenSavedTag');
  if (cfTag) cfTag.style.display = t.hasCfToken ? '' : 'none';
  const frpTag = document.getElementById('frpTokenSavedTag');
  if (frpTag) frpTag.style.display = t.hasFrpToken ? '' : 'none';
  const tsTag = document.getElementById('tsKeySavedTag');
  if (tsTag) tsTag.style.display = t.hasTsAuthKey ? '' : 'none';

  const providers = (Array.isArray(t.providers) && t.providers.length) ? t.providers : defaultTunnelProviders;
  const gridEl = document.getElementById('tunnelProviderGrid');
  gridEl.innerHTML = providers.map(p => {
    const sel = state.selectedTunnelMode === p.id;
    const isActive = t.status === 'connected' && (t.resolvedProvider === p.id || t.mode === p.id);
    const isRec = p.id === 'auto' || p.id === 'cloudflare_quick';
    const badge = isActive
      ? '<span class="tag ok">' + esc(window.t('运行中')) + '</span>'
      : (p.available && !p.autoDownload
          ? '<span class="tag ok">' + esc(window.t('可用')) + '</span>'
          : (p.autoDownload
              ? '<span class="tag rec">' + esc(window.t('首次自动下载')) + '</span>'
              : '<span class="tag">' + esc(window.t('缺少 {0}', p.binary || window.t('客户端'))) + '</span>'));
    return '<button type="button" class="provider-card' + (sel ? ' selected' : '') + '" onclick="selectTunnelMode(\'' + p.id + '\')">' +
      '<div class="provider-top"><span class="provider-name">' + esc(window.t(p.name)) + (isRec && !isActive ? ' <span class="tag rec" style="margin-left:4px">' + esc(window.t('推荐')) + '</span>' : '') + '</span>' + badge + '</div>' +
      '<div class="provider-desc">' + esc(window.t(tunnelDescriptions[p.id] || '')) + '</div>' +
    '</button>';
  }).join('');

  document.getElementById('tunnelParamsCF').style.display = state.selectedTunnelMode === 'cloudflare_auth' ? '' : 'none';
  document.getElementById('tunnelParamsFRP').style.display = state.selectedTunnelMode === 'frp_custom' ? '' : 'none';
  document.getElementById('tunnelParamsTS').style.display = state.selectedTunnelMode === 'tailscale_funnel' ? '' : 'none';
  const p2pParamsEl = document.getElementById('tunnelParamsP2P');
  if (p2pParamsEl) p2pParamsEl.style.display = state.selectedTunnelMode === 'p2p_direct' ? '' : 'none';
  const localParamsEl = document.getElementById('tunnelParamsLocal');
  if (localParamsEl) {
    localParamsEl.style.display = state.selectedTunnelMode === 'local' ? '' : 'none';
    const d = state.data || {};
    const sw = document.getElementById('localHttpsSwitch');
    if (sw) sw.setAttribute('aria-checked', String(!!d.localHttps));
    const hIn = document.getElementById('localTlsHostsInput');
    if (hIn && document.activeElement !== hIn) hIn.value = d.localTlsHosts || '';
    const cIn = document.getElementById('localTlsCertInput');
    if (cIn && document.activeElement !== cIn) cIn.value = d.localTlsCert || '';
    const kIn = document.getElementById('localTlsKeyInput');
    if (kIn && document.activeElement !== kIn) kIn.value = d.localTlsKey || '';
    const tlsInfo = d.localTls || null;
    const caBtn = document.getElementById('localTlsCaDownloadBtn');
    if (caBtn) caBtn.style.display = (tlsInfo && tlsInfo.hasCa) ? '' : 'none';
    const regenBtn = document.getElementById('localTlsRegenBtn');
    if (regenBtn) regenBtn.style.display = (tlsInfo && tlsInfo.source === 'custom') ? 'none' : '';
    const stBox = document.getElementById('localTlsStatusBox');
    if (stBox) {
      if (tlsInfo && (tlsInfo.enabled || tlsInfo.ready || tlsInfo.error)) {
        const lines = [
          'Status: ' + (tlsInfo.enabled ? (tlsInfo.ready ? 'HTTPS active (same port as HTTP)' : 'Enabled (initializing)') : 'Disabled'),
          'Source: ' + (tlsInfo.source === 'custom' ? 'Custom certificate' : 'Auto local CA'),
          (tlsInfo.hosts && tlsInfo.hosts.length) ? ('SAN Hosts: ' + tlsInfo.hosts.join(', ')) : '',
          tlsInfo.certPath ? ('Cert: ' + tlsInfo.certPath) : '',
          tlsInfo.caPath ? ('Local CA: ' + tlsInfo.caPath) : '',
          tlsInfo.notAfter ? ('Expires: ' + tlsInfo.notAfter) : '',
          tlsInfo.fingerprintSha256 ? ('SHA-256: ' + tlsInfo.fingerprintSha256) : '',
          tlsInfo.error ? ('Error: ' + tlsInfo.error) : ''
        ].filter(Boolean);
        stBox.textContent = lines.join('\n');
        stBox.style.display = '';
      } else {
        stBox.style.display = 'none';
      }
    }
  }

  const startBtn = document.getElementById('tunnelStartBtn');
  if (!state.tunnelBusy) {
    startBtn.disabled = false;
    startBtn.textContent = state.selectedTunnelMode === 'local' ? window.t('切换为仅本地模式') : (t.status === 'connected' ? window.t('切换并重启隧道') : window.t('开启公网隧道'));
  }
}

async function toggleLocalHttps() {
  const cur = !!(state.data && state.data.localHttps);
  await saveLocalTlsConfig(!cur);
}

async function saveLocalTlsConfig(forceEnabled) {
  const enabled = typeof forceEnabled === 'boolean' ? forceEnabled : !!(state.data && state.data.localHttps);
  const payload = {
    localHttps: enabled,
    localTlsHosts: (document.getElementById('localTlsHostsInput')?.value || '').trim(),
    localTlsCert: (document.getElementById('localTlsCertInput')?.value || '').trim(),
    localTlsKey: (document.getElementById('localTlsKeyInput')?.value || '').trim()
  };
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    await loadAll(false);
    toast(enabled ? '本地 HTTPS 已启用并实时生效' : '已保存本地 HTTPS 配置');
  } catch (err) {
    await loadAll(false);
    toast(err.message || '保存本地 HTTPS 配置失败', true);
  }
}

async function regenerateLocalTlsCert() {
  try {
    await api('/api/ui/admin/tls/regenerate', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ resetCa: false })
    });
    await loadAll(false);
    toast('已重新生成本地 TLS 证书');
  } catch (err) {
    toast(err.message || '重新生成证书失败', true);
  }
}

let tunnelAutoSaveTimer = null;
function scheduleTunnelAutoSave() {
  clearTimeout(tunnelAutoSaveTimer);
  tunnelAutoSaveTimer = setTimeout(() => { saveTunnelConfig(true); }, 550);
}
document.querySelectorAll('.tunnel-auto-input').forEach(el => {
  el.addEventListener('input', scheduleTunnelAutoSave);
  el.addEventListener('change', () => { clearTimeout(tunnelAutoSaveTimer); saveTunnelConfig(true); });
});

function selectTunnelMode(mode) {
  state.selectedTunnelMode = mode;
  renderTunnel();
  saveTunnelConfig(true);
}

function formatSpeed(bps) {
  const n = Number(bps || 0);
  if (n >= 1048576) return (n / 1048576).toFixed(1) + ' MB/s';
  if (n >= 1024) return (n / 1024).toFixed(0) + ' KB/s';
  return n + ' B/s';
}

async function startSelectedTunnel() {
  if (state.tunnelBusy) return;
  const mode = state.selectedTunnelMode;
  if (mode === 'local') {
    await stopTunnel();
    return;
  }
  state.tunnelBusy = true;
  const btn = document.getElementById('tunnelStartBtn');
  btn.disabled = true;
  btn.innerHTML = '<span class="spin"></span><span>' + esc(t('正在准备并建立公网隧道...')) + '</span>';
  const poll = setInterval(async () => {
    try {
      const snap = await api('/api/ui/admin/state');
      if (snap && snap.tunnel && state.data) {
        state.data.tunnel = snap.tunnel;
        renderTunnel();
      }
    } catch (_) {}
  }, 500);
  try {
    const payload = {
      mode,
      cfToken: document.getElementById('cfTokenInput').value.trim(),
      cfHostname: document.getElementById('cfHostInput').value.trim(),
      frpServer: document.getElementById('frpServerInput').value.trim(),
      frpPort: Number(document.getElementById('frpPortInput').value || 7000),
      frpToken: document.getElementById('frpTokenInput').value.trim(),
      frpDomain: document.getElementById('frpDomainInput').value.trim(),
      tsAuthKey: document.getElementById('tsAuthKeyInput').value.trim(),
      tsHostname: document.getElementById('tsHostInput').value.trim(),
      p2pSignalUrl: (document.getElementById('p2pSignalInput')?.value || '').trim(),
      p2pPort: Number(document.getElementById('p2pPortInput')?.value || 0),
      p2pExternalHost: (document.getElementById('p2pExtHostInput')?.value || '').trim(),
      p2pExternalPort: Number(document.getElementById('p2pExtPortInput')?.value || 0),
      p2pStunServers: (document.getElementById('p2pStunInput')?.value || '').trim(),
      p2pUpnp: !!(document.getElementById('p2pUpnpInput')?.checked)
    };
    await api('/api/ui/admin/tunnel/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    await loadAll(false);
    toast(state.data?.tunnel?.publicUrl ? '公网隧道已建立' : '隧道进程已启动');
  } catch (err) {
    await loadAll(false);
    toast(err.message || '开启隧道失败', true);
  } finally {
    clearInterval(poll);
    state.tunnelBusy = false;
    renderTunnel();
  }
}

async function saveTunnelConfig(silent) {
  const btn = document.getElementById('tunnelSaveBtn');
  if (!silent && btn) btn.disabled = true;
  try {
    const payload = {
      mode: state.selectedTunnelMode,
      cfToken: document.getElementById('cfTokenInput').value.trim(),
      cfHostname: document.getElementById('cfHostInput').value.trim(),
      frpServer: document.getElementById('frpServerInput').value.trim(),
      frpPort: Number(document.getElementById('frpPortInput').value || 7000),
      frpToken: document.getElementById('frpTokenInput').value.trim(),
      frpDomain: document.getElementById('frpDomainInput').value.trim(),
      tsAuthKey: document.getElementById('tsAuthKeyInput').value.trim(),
      tsHostname: document.getElementById('tsHostInput').value.trim(),
      p2pSignalUrl: (document.getElementById('p2pSignalInput')?.value || '').trim(),
      p2pPort: Number(document.getElementById('p2pPortInput')?.value || 0),
      p2pExternalHost: (document.getElementById('p2pExtHostInput')?.value || '').trim(),
      p2pExternalPort: Number(document.getElementById('p2pExtPortInput')?.value || 0),
      p2pStunServers: (document.getElementById('p2pStunInput')?.value || '').trim(),
      p2pUpnp: !!(document.getElementById('p2pUpnpInput')?.checked)
    };
    const res = await api('/api/ui/admin/tunnel/save', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    if (res && res.tunnel && state.data) {
      state.data.tunnel = res.tunnel;
      renderTunnel();
    }
    if (!silent) {
      await loadAll(false);
      toast('隧道配置已保存到 .env');
    }
  } catch (err) {
    if (!silent) toast(err.message || '保存隧道配置失败', true);
  } finally {
    if (!silent && btn) btn.disabled = false;
  }
}

async function stopTunnel() {
  if (state.tunnelBusy) return;
  state.tunnelBusy = true;
  try {
    await api('/api/ui/admin/tunnel/stop', { method: 'POST' });
    await loadAll(false);
    toast('已断开公网隧道，切回本地模式');
  } catch (err) {
    toast(err.message || '断开失败', true);
  } finally {
    state.tunnelBusy = false;
    renderTunnel();
  }
}

const planBuiltinToolOptions = [
  { id: 'claude_env', tip: '读取环境、CLAUDE.md 与技能目录' },
  { id: 'read_file', tip: '读取工作区文件' },
  { id: 'list_directory', tip: '列出目录结构' },
  { id: 'search_files', tip: '全文/文件名检索' },
  { id: 'code_diagnostics', tip: '代码静态诊断' },
  { id: 'skill_hub:read', tip: '只读加载 SKILL.md 与参考文档' },
  { id: 'transfer_file:read', tip: '只读文件状态与分块读取' },
  { id: 'batch_run', tip: '批量并行调研调用' },
  { id: 'local_skills', tip: '列出本机技能列表' },
  { id: 'take_screenshot', tip: '桌面截图观察' },
  { id: 'computer_status', tip: '查看宿主机状态' },
  { id: 'localmcp_info', tip: '只读服务状态查询' },
  { id: 'gemini_bootstrap', tip: 'Gemini 连接引导' },
  { id: 'desktop_inspect', tip: '窗口元素树只读查看' },
  { id: 'agent_list', tip: '本机引擎与会话只读列表' }
];
const planExtraPresetOptions = [
  { id: 'exa__*', tip: 'Exa 联网与学术检索' },
  { id: 'parallel__*', tip: 'Parallel 深度检索与抓取' },
  { id: 'duckduckgo__*', tip: 'DuckDuckGo 备选检索' },
  { id: 'context7__*', tip: 'Context7 官方库文档查询' },
  { id: '*__*', tip: '放行全部外部子 MCP 工具' }
];
const planBuiltinToolSet = new Set(planBuiltinToolOptions.map(x => x.id));

function splitPlanTools(raw) {
  const seen = new Set();
  const out = [];
  String(raw || '').split(/[、,，;；\r\n]+/).forEach(part => {
    const s = part.trim().toLowerCase();
    if (!s || seen.has(s)) return;
    seen.add(s);
    out.push(s);
  });
  return out;
}

function syncPlanPillsFromInputs() {
  const builtinList = splitPlanTools(document.getElementById('planWhitelistBuiltinInput')?.value || '');
  const extraList = splitPlanTools(document.getElementById('planWhitelistExtraInput')?.value || '');
  const builtinSet = new Set(builtinList);
  const extraSet = new Set(extraList);

  const bCnt = document.getElementById('planBuiltinCountLabel');
  if (bCnt) bCnt.textContent = t('{0} 项', builtinList.length);
  const eCnt = document.getElementById('planExtraCountLabel');
  if (eCnt) eCnt.textContent = t('{0} 项', extraList.length);

  const bPills = document.getElementById('planWhitelistBuiltinPills');
  if (bPills) {
    bPills.innerHTML = planBuiltinToolOptions.map(opt => {
      const active = builtinSet.has(opt.id);
      return '<button type="button" class="plan-pill' + (active ? ' active' : '') + '" title="' + esc(t(opt.tip)) + '" onclick="togglePlanListItem(\'planWhitelistBuiltinInput\',\'' + esc(opt.id) + '\')">' +
        (active ? '✓ ' : '+ ') + esc(opt.id) + '</button>';
    }).join('');
  }
  const ePills = document.getElementById('planWhitelistExtraPills');
  if (ePills) {
    ePills.innerHTML = planExtraPresetOptions.map(opt => {
      const active = extraSet.has(opt.id);
      return '<button type="button" class="plan-pill' + (active ? ' active' : '') + '" title="' + esc(t(opt.tip)) + '" onclick="togglePlanListItem(\'planWhitelistExtraInput\',\'' + esc(opt.id) + '\')">' +
        (active ? '✓ ' : '+ ') + esc(opt.id) + '</button>';
    }).join('');
  }
}

function markPlanFormDirty() {
  state._planDirty = true;
}

function togglePlanListItem(inputId, item) {
  const el = document.getElementById(inputId);
  if (!el) return;
  const list = splitPlanTools(el.value);
  const norm = String(item || '').trim().toLowerCase();
  const idx = list.indexOf(norm);
  if (idx >= 0) list.splice(idx, 1);
  else list.push(norm);
  el.value = list.join('、');
  markPlanFormDirty();
  syncPlanPillsFromInputs();
}

function insertPlanPromptVar(token) {
  const el = document.getElementById('planModePromptInput');
  if (!el) return;
  const start = el.selectionStart ?? el.value.length;
  const end = el.selectionEnd ?? el.value.length;
  el.value = el.value.slice(0, start) + token + el.value.slice(end);
  markPlanFormDirty();
  el.focus();
  el.selectionStart = el.selectionEnd = start + token.length;
}

async function togglePlanModeGate() {
  const cur = !!(state.data?.permissions?.planModeGate ?? state.data?.planMode?.enabled);
  await togglePerm('planModeGate', !cur);
}

function renderPlanModePanel() {
  const pm = state.data?.planMode || {};
  const enabled = !!(state.data?.permissions?.planModeGate ?? pm.enabled);
  const wl = Array.isArray(pm.whitelist) && pm.whitelist.length ? pm.whitelist : (pm.defaultWhitelist || []);
  const rt = pm.runtime || {};
  const turnIdle = Number(pm.turnIdleSeconds || 45);

  const navBadge = document.getElementById('navPlanBadge');
  if (navBadge) {
    navBadge.textContent = enabled ? t('开') : t('关');
    navBadge.style.background = enabled ? 'var(--ok-bg)' : '';
    navBadge.style.color = enabled ? 'var(--ok)' : '';
  }
  const stBadge = document.getElementById('planStatusBadge');
  if (stBadge) {
    stBadge.textContent = enabled ? t('已启用') : t('未开启');
    stBadge.className = 'tag ' + (enabled ? 'ok' : '');
  }
  const swEl = document.getElementById('swPlanModeGate');
  if (swEl) swEl.setAttribute('aria-checked', enabled ? 'true' : 'false');

  const mState = document.getElementById('planMetricState');
  if (mState) {
    mState.textContent = enabled ? t('已启用') : t('未开启');
    mState.style.color = enabled ? 'var(--ok)' : '';
  }
  const mStateSub = document.getElementById('planMetricStateSub');
  if (mStateSub) {
    mStateSub.textContent = enabled ? t('代码级硬门禁运行中') : t('点击下方开关即可随时启用');
  }
  const activeCnt = Number(rt.activeSessions || 0);
  const phaseLabelMap = { locked: 'LOCKED', planning: 'PLANNING', unlocked: 'UNLOCKED' };
  const mPhase = document.getElementById('planMetricPhase');
  if (mPhase) {
    mPhase.textContent = enabled ? (phaseLabelMap[rt.latestPhase] || 'IDLE') : 'OFF';
    mPhase.style.color = rt.latestPhase === 'unlocked' ? 'var(--ok)' : (rt.latestPhase === 'planning' ? 'var(--focus)' : '');
  }
  const mSess = document.getElementById('planMetricSessions');
  if (mSess) {
    mSess.textContent = activeCnt > 0
      ? t('活跃会话：{0} · 调研 {1} 次', activeCnt, Number(rt.latestResearchCalls || 0))
      : t('活跃会话：0 个（等待接入）');
  }
  const mWl = document.getElementById('planMetricWlCount');
  if (mWl) mWl.textContent = t('{0} 项', wl.length);
  const mIdle = document.getElementById('planMetricIdle');
  if (mIdle) mIdle.textContent = turnIdle + 's';

  const sessBox = document.getElementById('planSessionsBox');
  if (sessBox) {
    const sessions = Array.isArray(rt.sessions) ? rt.sessions : [];
    if (!sessions.length) {
      sessBox.innerHTML = '<div class="hint-bar" style="margin-top:0"><span>' +
        esc(enabled ? t('当前无活跃会话：下一条工具调用进入后将自动按状态机追踪并显示在此处。') : t('门禁未启用：所有工具按「权限控制」设置直接放行。')) +
        '</span></div>';
    } else {
      const rowsHtml = sessions.map(s => {
        const tagCls = s.phase === 'unlocked' ? 'ok' : (s.phase === 'planning' ? 'rec' : 'warn');
        const phaseTxt = (s.phase || 'locked').toUpperCase();
        const toolsTxt = Array.isArray(s.researchedTools) && s.researchedTools.length ? (' · ' + s.researchedTools.slice(0, 4).join('、')) : '';
        const goalTxt = s.planGoal || s.taskSummary || '-';
        return '<tr>' +
          '<td class="mono" style="font-size:12px">' + esc(s.sessionKey || 'default') + '</td>' +
          '<td><span class="tag ' + tagCls + '">' + esc(phaseTxt) + '</span></td>' +
          '<td class="mono tnum" style="font-size:12px">' + esc(String(s.researchCalls || 0)) + esc(toolsTxt) + '</td>' +
          '<td style="font-size:12.5px;max-width:280px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="' + esc(goalTxt) + '">' + esc(goalTxt) + '</td>' +
          '</tr>';
      }).join('');
      sessBox.innerHTML = '<div class="table-wrap"><table><thead><tr><th>会话标识</th><th>阶段</th><th>本轮调研</th><th>当前任务 / 计划目标</th></tr></thead><tbody>' + rowsHtml + '</tbody></table></div>';
    }
  }

  const builtinRules = [];
  const extraRules = [];
  wl.forEach(r => {
    const norm = String(r || '').trim().toLowerCase();
    if (!norm) return;
    if (planBuiltinToolSet.has(norm)) builtinRules.push(norm);
    else extraRules.push(norm);
  });

  if (!state._planDirty) {
    const builtinEl = document.getElementById('planWhitelistBuiltinInput');
    if (builtinEl && document.activeElement !== builtinEl) {
      builtinEl.value = builtinRules.join('、');
    }
    const extraEl = document.getElementById('planWhitelistExtraInput');
    if (extraEl && document.activeElement !== extraEl) {
      extraEl.value = extraRules.join('、');
    }
    syncPlanPillsFromInputs();

    const idleEl = document.getElementById('planTurnIdleSecondsInput');
    if (idleEl && document.activeElement !== idleEl) {
      idleEl.value = String(turnIdle);
    }
    const promptEl = document.getElementById('planModePromptInput');
    if (promptEl && document.activeElement !== promptEl) {
      promptEl.value = pm.prompt || pm.defaultPrompt || '';
    }
  }
}

async function savePlanModeConfig() {
  const btn = document.getElementById('planWhitelistSaveBtn');
  if (btn) btn.disabled = true;
  try {
    const builtinList = splitPlanTools(document.getElementById('planWhitelistBuiltinInput')?.value || '');
    const extraList = splitPlanTools(document.getElementById('planWhitelistExtraInput')?.value || '');
    const seen = new Set();
    const merged = [];
    [...builtinList, ...extraList].forEach(item => {
      if (!seen.has(item)) {
        seen.add(item);
        merged.push(item);
      }
    });
    const turnIdleSeconds = Math.max(1, Math.min(7200, Number(document.getElementById('planTurnIdleSecondsInput')?.value || 45)));
    const planModePrompt = document.getElementById('planModePromptInput')?.value ?? '';
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ planModeWhitelist: merged, planModeTurnIdleSeconds: turnIdleSeconds, planModePrompt })
    });
    state._planDirty = false;
    await loadAll(false);
    toast('Plan Mode 规划门禁配置已保存');
  } catch (err) {
    toast(err.message || '保存配置失败', true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function restoreDefaultPlanWhitelist() {
  const defs = state.data?.planMode?.defaultWhitelist || [];
  if (!defs.length) return;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ planModeWhitelist: defs })
    });
    state._planDirty = false;
    await loadAll(false);
    toast('已恢复默认调研工具白名单');
  } catch (err) {
    toast(err.message || '恢复失败', true);
  }
}

async function restoreDefaultPlanPrompt() {
  const defPrompt = state.data?.planMode?.defaultPrompt || '';
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ planModePrompt: '' })
    });
    state._planDirty = false;
    const promptEl = document.getElementById('planModePromptInput');
    if (promptEl) promptEl.value = defPrompt;
    await loadAll(false);
    toast('已恢复默认动态状态提示词模板');
  } catch (err) {
    toast(err.message || '恢复模板失败', true);
  }
}

async function resetPlanModeSessions() {
  try {
    const res = await api('/api/ui/admin/plan-mode/reset', { method: 'POST' });
    await loadAll(false);
    toast(t('已将 {0} 个活跃会话重新上锁，下次写入需先重新规划', Number(res?.resetSessions || 0)));
  } catch (err) {
    toast(err.message || '重置失败', true);
  }
}

function renderPermissions() {
  const perms = state.data?.permissions || {};
  const renderList = (items) => items.map(item => {
    const on = !!perms[item.key];
    const depOff = item.key === 'allowUnsafeShell' && !perms.allowShell;
    return '<div class="row">' +
      '<div>' +
        '<div class="row-title"><span title="' + esc(t('环境变量：{0}', item.env)) + '">' + esc(t(item.title)) + '</span>' +
        (item.risk ? '<span class="tag warn">' + esc(t('高权限')) + '</span>' : '') +
        (depOff ? '<span class="tag">' + esc(t('需先开启终端命令')) + '</span>' : '') +
        '</div>' +
        '<div class="row-desc">' + esc(t(item.desc)) + '</div>' +
      '</div>' +
      '<button type="button" class="switch" role="switch" aria-checked="' + (on ? 'true' : 'false') + '" onclick="togglePerm(\'' + item.key + '\',' + (!on) + ')"></button>' +
    '</div>';
  }).join('');
  const gemEl = document.getElementById('permGroupGemini');
  if (gemEl) gemEl.innerHTML = renderList(permGroups.gemini);
  document.getElementById('permGroupCore').innerHTML = renderList(permGroups.core);
  document.getElementById('permGroupDesktop').innerHTML = renderList(permGroups.desktop);
  renderPlanModePanel();

  const presetKey = detectPermPreset(perms);
  document.querySelectorAll('#permPresetGroup button[data-preset]').forEach(btn => {
    btn.classList.toggle('primary', btn.dataset.preset === presetKey);
  });
  const descEl = document.getElementById('permPresetDescText');
  if (descEl) {
    if (permPresets[presetKey]) {
      descEl.textContent = t('当前预设「{0}」：{1}', t(permPresets[presetKey].label), t(permPresets[presetKey].desc));
    } else {
      const enabledCount = countCoreEnabledPerms(perms);
      descEl.textContent = t('当前为自定义权限组合（已开启 {0} / 7 项），也可点击上方预设快速切换。', enabledCount);
    }
  }
}

function renderRoots() {
  const roots = state.data?.allowedRoots || [];
  const drives = state.data?.localDrives || [];
  const statusMap = state.data?.rootStatus || {};
  document.getElementById('rootsCountLabel').textContent = t('{0} 个目录', roots.length);
  const clearBtn = document.getElementById('clearRootsBtn');
  if (clearBtn) clearBtn.disabled = roots.length === 0;

  const lowerRoots = new Set(roots.map(x => String(x).toLowerCase()));
  const missingDrives = drives.filter(d => !lowerRoots.has(String(d).toLowerCase()));
  const quickEl = document.getElementById('driveQuickAdd');
  if (quickEl) {
    if (missingDrives.length > 0) {
      quickEl.innerHTML = '<span style="font-size:12px;color:var(--text-3)">' + esc(t('快速加入磁盘：')) + '</span>' +
        missingDrives.map(d => {
          const idx = drives.indexOf(d);
          return '<button type="button" class="btn sm" onclick="addSingleDrive(' + idx + ')">+ ' + esc(d) + '</button>';
        }).join('');
    } else {
      quickEl.innerHTML = '';
    }
  }

  if (!roots.length) {
    document.getElementById('rootsList').innerHTML = '<div class="empty">' + esc(t('当前无授权目录（可上方点击「浏览选择文件夹」或「一键加入本机所有盘」）')) + '</div>';
    return;
  }
  document.getElementById('rootsList').innerHTML = roots.map((r, i) => {
    const exists = statusMap[r] !== false;
    const isPrimary = i === 0;
    const isDrive = /^[A-Za-z]:\\?$/.test(r) || r === '/';
    const icon = isDrive
      ? '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="flex:none;color:var(--focus)"><line x1="22" x2="2" y1="12" y2="12"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/><line x1="6" x2="6.01" y1="16" y2="16"/><line x1="10" x2="10.01" y1="16" y2="16"/></svg>'
      : '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="flex:none;color:var(--text-3)"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>';
    const primaryToggle = isPrimary
      ? '<label style="display:inline-flex;align-items:center;gap:6px;cursor:pointer;flex:none" title="' + esc(t('当前主工作目录（默认终端工作路径与项目规则目录）')) + '">' +
          '<input type="checkbox" checked onchange="setPrimaryRoot(0)" style="width:15px;height:15px;cursor:pointer;accent-color:var(--ok)" />' +
          '<span class="tag ok">' + esc(t('主工作目录')) + '</span>' +
        '</label>'
      : '<label style="display:inline-flex;align-items:center;gap:6px;cursor:pointer;flex:none" title="' + esc(t('勾选将此路径置顶设为主工作目录')) + '">' +
          '<input type="checkbox" onchange="setPrimaryRoot(' + i + ')" style="width:15px;height:15px;cursor:pointer" />' +
          '<span class="tag" style="cursor:pointer">' + esc(t('设为主工作目录')) + '</span>' +
        '</label>';
    return '<div class="row">' +
      '<div style="min-width:0;display:flex;align-items:center;gap:10px;flex-wrap:wrap">' +
        primaryToggle +
        icon +
        '<span class="mono" style="word-break:break-all;font-size:13px">' + esc(r) + '</span>' +
        (isDrive ? '<span class="tag">' + esc(t('磁盘')) + '</span>' : '') +
        (!exists ? '<span class="tag warn">' + esc(t('目录不存在')) + '</span>' : '') +
      '</div>' +
      '<div class="btn-group" style="flex:none">' +
        (!exists
          ? '<button class="btn sm primary" onclick="createMissingRoot(' + i + ')">' + esc(t('立即创建')) + '</button>'
          : '<button class="btn sm" onclick="openRootInOS(' + i + ')" title="' + esc(t('在系统文件管理器中打开')) + '">' + esc(t('打开')) + '</button>') +
        '<button class="btn sm" onclick="copyRoot(' + i + ', this)">' + esc(t('复制')) + '</button>' +
        '<button class="btn sm danger" onclick="removeRoot(' + i + ')">' + esc(t('移除')) + '</button>' +
      '</div>' +
    '</div>';
  }).join('');
  // 自动目录只展示，不参与工作区排序、移除或保存，防止临时权限被写回 .env。
  const automatic = state.data?.autoAllowedRoots || [];
  if (automatic.length) {
    const label = t('自动授权的技能与 MCP 目录（运行时）');
    document.getElementById('rootsList').insertAdjacentHTML('beforeend',
      '<details><summary>' + esc(label) + ' (' + automatic.length + ')</summary>' +
      automatic.map(path => '<div class="row mono" style="overflow-wrap:anywhere">' + esc(path) + '</div>').join('') + '</details>');
  }
}

function renderSettings() {
  const d = state.data;
  if (!d) return;
  const nameEl = document.getElementById('serverNameInput');
  if (document.activeElement !== nameEl) nameEl.value = d.serverName || '';
  const portEl = document.getElementById('portInput');
  if (portEl && document.activeElement !== portEl) portEl.value = d.port || 8787;
  const aoSw = document.getElementById('autoOpenSwitch');
  if (aoSw) aoSw.setAttribute('aria-checked', d.autoOpenBrowser !== false ? 'true' : 'false');
  const hwRow = document.getElementById('hideWindowRow');
  if (hwRow) hwRow.style.display = 'none';
  const hwSw = document.getElementById('hideWindowSwitch');
  if (hwSw) hwSw.setAttribute('aria-checked', d.hideWindow ? 'true' : 'false');
  const htwRow = document.getElementById('hideTaskWindowsRow');
  if (htwRow) htwRow.style.display = d.platform === 'win32' ? '' : 'none';
  const htwSw = document.getElementById('hideTaskWindowsSwitch');
  if (htwSw) htwSw.setAttribute('aria-checked', d.hideTaskWindows !== false ? 'true' : 'false');
  const dbgVal = d.debugMode ? 'true' : 'false';
  const dbgSw = document.getElementById('debugModeSwitch');
  if (dbgSw) dbgSw.setAttribute('aria-checked', dbgVal);
  const logsDbgSw = document.getElementById('logsDebugModeSwitch');
  if (logsDbgSw) logsDbgSw.setAttribute('aria-checked', dbgVal);
  const topWinBtn = document.getElementById('topToggleWindowBtn');
  if (topWinBtn) topWinBtn.style.display = 'none';
  const topWinTxt = document.getElementById('topToggleWindowText');
  if (topWinTxt) topWinTxt.textContent = d.hideWindow ? t('显示窗口') : t('隐藏窗口');
  const skDisp = document.getElementById('secretKeyDisplay');
  if (skDisp) skDisp.textContent = state.revealed ? (d.secretKey || '') : '••••••••••••••••••••••••';
  const pinTag = document.getElementById('pinStatusTag');
  pinTag.textContent = d.hasControlPin ? t('PIN 已启用') : t('PIN 未设置');
  pinTag.className = 'tag ' + (d.hasControlPin ? 'ok' : '');
  document.getElementById('envPathText').textContent = d.envFilePath || t('从磁盘重新读取环境变量配置');

  const engines = Array.isArray(d.engines) ? d.engines : [];
  const q = d.quota || {};
  document.getElementById('quotaSummarySub').textContent = t('总任务 {0} · 运行中 {1} · 已注册 Agent {2}', q.totalTasks ?? 0, q.runningTasks ?? 0, q.registeredAgents ?? 0);
  const toggleWrap = document.getElementById('enginesToggleWrap');
  const toggleBtn = document.getElementById('enginesToggleBtn');
  if (!engines.length) {
    document.getElementById('enginesGrid').innerHTML = '<div class="empty" style="grid-column:1/-1;padding:16px">' + esc(d.slowReady === false ? t('正在检测本地 CLI 引擎...') : t('未检测到本地 CLI 引擎')) + '</div>';
    if (toggleWrap) toggleWrap.style.display = 'none';
  } else {
    const sorted = engines.slice().sort((a, b) => (b.available ? 1 : 0) - (a.available ? 1 : 0));
    const availCount = sorted.filter(e => !!e.available).length;
    const unavailCount = sorted.length - availCount;
    const list = (availCount > 0 && unavailCount > 0 && !state.showAllEngines) ? sorted.filter(e => !!e.available) : sorted;
    document.getElementById('enginesGrid').innerHTML = list.map(e => {
      const ok = !!e.available;
      const label = e.label || e.engine || e.name || e.id || '-';
      return '<div class="engine-item" title="' + esc(e.executable || e.reason || '') + '">' +
        '<span class="engine-name">' + esc(label) + '</span>' +
        '<span class="tag ' + (ok ? 'ok' : '') + '">' + esc(ok ? t('可用') : t('未安装')) + '</span>' +
      '</div>';
    }).join('');
    if (toggleWrap && toggleBtn) {
      if (availCount > 0 && unavailCount > 0) {
        toggleWrap.style.display = '';
        toggleBtn.textContent = state.showAllEngines ? t('仅显示可用引擎') : t('展开未安装引擎 ({0})', unavailCount);
      } else {
        toggleWrap.style.display = 'none';
      }
    }
  }

  // Preset icons
  const presets = ['windows', 'mac', 'linux', 'android', 'server', 'cloud'];
  const platformPresetMap = { win32: 'windows', windows: 'windows', darwin: 'mac', android: 'android', linux: 'linux' };
  const curPreset = d.iconPreset || platformPresetMap[d.platform] || '';
  document.getElementById('presetIcons').innerHTML = presets.map(p =>
    '<button type="button" class="preset-icon' + (curPreset === p ? ' active' : '') + '" onclick="setIconPreset(\'' + p + '\')">' +
      '<img src="/assets/presets/' + p + '.png" alt="' + p + '" /><span>' + p + '</span>' +
    '</button>'
  ).join('');

  // Autostart
  const as = d.autostart || {};
  const asTag = document.getElementById('autostartTag');
  if (d.slowReady === false && !as.path && !as.installed) {
    asTag.textContent = t('检测中...');
    asTag.className = 'tag';
  } else {
    asTag.textContent = as.installed ? t('已安装自启') : t('未安装自启');
    asTag.className = 'tag ' + (as.installed ? 'ok' : '');
  }
  document.getElementById('autostartPath').textContent = as.path || t('注册当前可执行文件随系统登录自动启动');
  document.getElementById('autostartInstallBtn').style.display = as.installed ? 'none' : '';
  document.getElementById('autostartUninstallBtn').style.display = as.installed ? '' : 'none';

  // Collab nodes
  const nodes = Array.isArray(d.collabNodes) ? d.collabNodes : [];
  if (!nodes.length) {
    document.getElementById('collabList').innerHTML = '<div class="empty" style="padding:16px">' + esc(t('尚未添加协作节点')) + '</div>';
  } else {
    document.getElementById('collabList').innerHTML = nodes.map((n, i) =>
      '<div class="row">' +
        '<div style="min-width:0"><div class="row-title">' + esc(n.name) + '</div><div class="row-desc mono">' + esc(n.url) + '</div></div>' +
        '<div class="btn-group">' +
          '<a class="btn sm" href="' + esc(n.url) + '" target="_blank" rel="noopener">' + esc(t('打开')) + '</a>' +
          '<button class="btn sm danger" onclick="removeCollab(' + i + ')">' + esc(t('移除')) + '</button>' +
        '</div>' +
      '</div>'
    ).join('');
  }
}

function toggleShowAllEngines() {
  state.showAllEngines = !state.showAllEngines;
  renderSettings();
}

const skillState = { status: 'all', source: 'all', list: [], filteredNames: [], previewName: '', previewPath: '', saveTimer: null };

function setSkillStatusFilter(st) {
  skillState.status = st || 'all';
  document.querySelectorAll('#skillStatusTabs .tab').forEach(t => t.classList.toggle('active', t.dataset.st === skillState.status));
  renderSkills();
}

function setSkillSourceFilter(src) {
  skillState.source = src || 'all';
  renderSkills();
}

function skillConfigKey(s) {
  if (!s) return '';
  if (s.configKey) return String(s.configKey);
  const name = String(s.name || '');
  if (s.isPluginSkill && s.plugin && name.indexOf(':') === -1) return String(s.plugin + ':' + name);
  return name;
}

const SKILL_DEPTH_STEPS = ['disabled', 'manual-only', 'folded', 'expanded'];
let skillSliderDrag = null;

function normalizeSkillCustomMode(raw) {
  const v = String(raw || '').trim().toLowerCase();
  if (v === 'expanded' || v === 'full' || v === 'always') return 'expanded';
  if (v === 'folded' || v === 'deferred' || v === 'name-only') return 'folded';
  if (v === 'manual-only' || v === 'manual' || v === 'user-invocable-only') return 'manual-only';
  return '';
}

function buildSkillModesMap(rawObj) {
  const m = new Map();
  if (!rawObj || typeof rawObj !== 'object') return m;
  Object.keys(rawObj).forEach(k => {
    const lk = String(k || '').trim().toLowerCase();
    const mode = normalizeSkillCustomMode(rawObj[k]);
    if (lk && mode) m.set(lk, mode);
  });
  return m;
}

function getSkillCustomMode(s, modesMap) {
  if (!s) return '';
  const cfgKey = skillConfigKey(s).toLowerCase();
  const dispKey = String(s.name || '').toLowerCase();
  if (modesMap && modesMap.size > 0) {
    if (cfgKey && modesMap.has(cfgKey)) return modesMap.get(cfgKey);
    if (dispKey && modesMap.has(dispKey)) return modesMap.get(dispKey);
  }
  return '';
}

function isSkillEffectiveEnabled(s, enabledSet, disabledSet, autoEnable, customMode) {
  const cfgKey = skillConfigKey(s).toLowerCase();
  const dispKey = String(s.name || '').toLowerCase();
  if ((cfgKey && disabledSet.has(cfgKey)) || (dispKey && disabledSet.has(dispKey))) return false;
  if (s.overrideMode === 'off' && !customMode) return false;
  if ((cfgKey && enabledSet.has(cfgKey)) || (dispKey && enabledSet.has(dispKey))) return true;
  return autoEnable ? true : false;
}

function isSkillEffectivePinned(s, pinnedSet) {
  const cfgKey = skillConfigKey(s).toLowerCase();
  const dispKey = String(s.name || '').toLowerCase();
  return Boolean((cfgKey && pinnedSet.has(cfgKey)) || (dispKey && pinnedSet.has(dispKey)));
}

function computeSkillDefaultContextMode(s, isPin, pluginMode) {
  if (s.disableModelInvocation || s.overrideMode === 'user-invocable-only') return 'manual-only';
  const isPlugSkill = !!s.isPluginSkill || (String(s.source || '').startsWith('plugin-') && s.kind !== 'command' && s.kind !== 'agent');
  if (!isPin && (s.overrideMode === 'name-only' || (isPlugSkill && pluginMode === 'deferred'))) return 'folded';
  if (!isPin && isPlugSkill && pluginMode === 'summary') return 'summary';
  return 'expanded';
}

function computeSkillContextMode(s, isOn, isPin, pluginMode, customMode) {
  if (!isOn) return 'disabled';
  if (customMode) return customMode;
  return computeSkillDefaultContextMode(s, isPin, pluginMode);
}

function skillModeToStep(ctxMode) {
  if (ctxMode === 'disabled') return '0';
  if (ctxMode === 'manual-only') return '1';
  if (ctxMode === 'folded') return '2';
  if (ctxMode === 'summary') return '2.5';
  return '3';
}

function skillModeAriaText(ctxMode) {
  if (ctxMode === 'disabled') return t('已禁用');
  if (ctxMode === 'manual-only') return t('仅手动调用');
  if (ctxMode === 'folded') return t('默认折叠');
  if (ctxMode === 'summary') return t('单行摘要');
  return t('常驻展开');
}

function renderSkillDepthSlider(idx, ctxMode) {
  const stepStr = skillModeToStep(ctxMode);
  const stepNum = parseFloat(stepStr);
  const labels = [t('禁用'), t('手动'), t('折叠'), t('展开')];
  let dotsHtml = '';
  let lblsHtml = '';
  for (let i = 0; i < 4; i++) {
    dotsHtml += '<span class="depth-dot' + (i <= stepNum ? ' lit' : '') + '"></span>';
    const isActive = (stepStr === '2.5') ? (i === 2) : (i === stepNum);
    lblsHtml += '<span class="depth-lbl' + (isActive ? ' active' : '') + '">' + esc(labels[i]) + '</span>';
  }
  const titleHint = t('拖动或点击切换技能模式：禁用 / 仅手动调用 / 默认折叠 / 常驻展开');
  return '<div class="depth-slider" role="slider" tabindex="0"' +
    ' data-idx="' + idx + '"' +
    ' data-mode="' + esc(ctxMode) + '"' +
    ' data-step="' + esc(stepStr) + '"' +
    ' aria-valuemin="0" aria-valuemax="3"' +
    ' aria-valuenow="' + esc(stepStr) + '"' +
    ' aria-valuetext="' + esc(skillModeAriaText(ctxMode)) + '"' +
    ' aria-label="' + esc(titleHint) + '"' +
    ' title="' + esc(titleHint) + '">' +
      '<div class="depth-track-wrap">' +
        '<div class="depth-rail"><div class="depth-fill"></div></div>' +
        '<div class="depth-nodes">' + dotsHtml + '</div>' +
        '<div class="depth-thumb"></div>' +
      '</div>' +
      '<div class="depth-labels">' + lblsHtml + '</div>' +
    '</div>';
}

function applySliderVisualStep(sliderEl, stepIdx) {
  const mode = SKILL_DEPTH_STEPS[stepIdx] || 'disabled';
  sliderEl.dataset.step = String(stepIdx);
  sliderEl.dataset.mode = mode;
  sliderEl.setAttribute('aria-valuenow', String(stepIdx));
  sliderEl.setAttribute('aria-valuetext', skillModeAriaText(mode));
  const dots = sliderEl.querySelectorAll('.depth-dot');
  for (let i = 0; i < dots.length; i++) {
    dots[i].classList.toggle('lit', i <= stepIdx);
  }
  const lbls = sliderEl.querySelectorAll('.depth-lbl');
  for (let i = 0; i < lbls.length; i++) {
    lbls[i].classList.toggle('active', i === stepIdx);
  }
}

function stepFromSliderClientX(sliderEl, clientX) {
  const rect = sliderEl.getBoundingClientRect();
  if (!rect || rect.width <= 0) return 0;
  const ratio = (clientX - rect.left) / rect.width;
  return Math.max(0, Math.min(3, Math.floor(ratio * 4)));
}

function bindSkillSliderEvents() {
  const listEl = document.getElementById('skillsList');
  if (!listEl || listEl.dataset.sliderBound === '1') return;
  listEl.dataset.sliderBound = '1';
  listEl.addEventListener('pointerdown', (e) => {
    const slider = e.target && e.target.closest ? e.target.closest('.depth-slider') : null;
    if (!slider) return;
    if (e.pointerType === 'mouse' && e.button !== 0) return;
    e.preventDefault();
    const idx = parseInt(slider.dataset.idx, 10);
    if (isNaN(idx)) return;
    const step = stepFromSliderClientX(slider, e.clientX);
    skillSliderDrag = { slider, idx, pointerId: e.pointerId, step };
    slider.classList.add('dragging');
    try { slider.setPointerCapture(e.pointerId); } catch (_) {}
    applySliderVisualStep(slider, step);
  });
  listEl.addEventListener('pointermove', (e) => {
    if (!skillSliderDrag || e.pointerId !== skillSliderDrag.pointerId) return;
    const nextStep = stepFromSliderClientX(skillSliderDrag.slider, e.clientX);
    if (nextStep !== skillSliderDrag.step) {
      skillSliderDrag.step = nextStep;
      applySliderVisualStep(skillSliderDrag.slider, nextStep);
    }
  });
  const finishDrag = (e, cancelled) => {
    if (!skillSliderDrag || e.pointerId !== skillSliderDrag.pointerId) return;
    const drag = skillSliderDrag;
    skillSliderDrag = null;
    drag.slider.classList.remove('dragging');
    try {
      if (drag.slider.hasPointerCapture && drag.slider.hasPointerCapture(e.pointerId)) {
        drag.slider.releasePointerCapture(e.pointerId);
      }
    } catch (_) {}
    if (cancelled) {
      renderSkills();
      return;
    }
    const mode = SKILL_DEPTH_STEPS[drag.step] || 'disabled';
    setSkillModeByIdx(drag.idx, mode);
  };
  listEl.addEventListener('pointerup', (e) => finishDrag(e, false));
  listEl.addEventListener('pointercancel', (e) => finishDrag(e, true));
  listEl.addEventListener('keydown', (e) => {
    const slider = e.target && e.target.closest ? e.target.closest('.depth-slider') : null;
    if (!slider) return;
    const idx = parseInt(slider.dataset.idx, 10);
    if (isNaN(idx)) return;
    const curStep = parseFloat(slider.dataset.step || '0');
    let nextStep = null;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowDown') {
      nextStep = (curStep === 2.5) ? 2 : Math.max(0, Math.round(curStep) - 1);
    } else if (e.key === 'ArrowRight' || e.key === 'ArrowUp') {
      nextStep = (curStep === 2.5) ? 3 : Math.min(3, Math.round(curStep) + 1);
    } else if (e.key === 'Home') {
      nextStep = 0;
    } else if (e.key === 'End') {
      nextStep = 3;
    }
    if (nextStep === null) return;
    e.preventDefault();
    setSkillModeByIdx(idx, SKILL_DEPTH_STEPS[nextStep]);
    const refreshed = listEl.querySelector('.depth-slider[data-idx="' + idx + '"]');
    if (refreshed) refreshed.focus();
  });
}

function setPluginSkillsMode(mode) {
  if (!state.data) return;
  state.data.pluginSkillsMode = mode || 'deferred';
  renderSkills();
  scheduleSkillSave(t('已更新插件 Skills 上下文策略'));
}

function renderSkills() {
  const d = state.data;
  if (!d) return;
  bindSkillSliderEvents();
  const all = Array.isArray(d.skills) ? d.skills : [];
  const sources = Array.isArray(d.skillSources) ? d.skillSources : [];
  const pluginMode = d.pluginSkillsMode || 'deferred';
  skillState.list = all;

  const modeSel = document.getElementById('pluginSkillsModeSelect');
  if (modeSel && modeSel.value !== pluginMode) {
    modeSel.value = pluginMode;
  }

  const enabled = new Set((d.enabledSkills || []).map(x => String(x).toLowerCase()));
  const disabled = new Set((d.disabledSkills || []).map(x => String(x).toLowerCase()));
  const pinned = new Set((d.pinnedSkills || []).map(x => String(x).toLowerCase()));
  const modesMap = buildSkillModesMap(d.skillModes);
  const autoEnable = !!d.permissions?.autoEnableSkills;

  let enabledCnt = 0, pinnedCnt = 0, disabledCnt = 0, expandedCnt = 0, foldedCnt = 0, manualCnt = 0;
  all.forEach(s => {
    const customMode = getSkillCustomMode(s, modesMap);
    const effOn = isSkillEffectiveEnabled(s, enabled, disabled, autoEnable, customMode);
    const isPin = isSkillEffectivePinned(s, pinned);
    const ctxMode = computeSkillContextMode(s, effOn, isPin, pluginMode, customMode);
    if (effOn) enabledCnt++;
    else disabledCnt++;
    if (isPin) pinnedCnt++;
    if (ctxMode === 'expanded') expandedCnt++;
    else if (ctxMode === 'folded') foldedCnt++;
    else if (ctxMode === 'manual-only') manualCnt++;
  });

  document.getElementById('navSkillCount').textContent = enabledCnt > 0 ? (enabledCnt + '/' + all.length) : String(all.length);
  document.getElementById('skillsCountLabel').textContent = autoEnable
    ? t('已启用 {0} / 共 {1} 项（默认自动启用）', enabledCnt, all.length)
    : t('已启用 {0} / 共 {1} 项（默认关闭，按需开启）', enabledCnt, all.length);
  const mTot = document.getElementById('skillMetricTotal');
  const mEn = document.getElementById('skillMetricEnabled');
  const mPin = document.getElementById('skillMetricPinned');
  const mSrc = document.getElementById('skillMetricSources');
  if (mTot) mTot.textContent = String(all.length);
  if (mEn) mEn.textContent = String(enabledCnt);
  if (mPin) mPin.textContent = String(pinnedCnt);
  if (mSrc) mSrc.textContent = String(sources.length);

  const tAll = document.getElementById('skillTabAll');
  const tEn = document.getElementById('skillTabEnabled');
  const tExp = document.getElementById('skillTabExpanded');
  const tFold = document.getElementById('skillTabFolded');
  const tMan = document.getElementById('skillTabManual');
  const tPin = document.getElementById('skillTabPinned');
  const tDis = document.getElementById('skillTabDisabled');
  if (tAll) tAll.textContent = t('全部 ({0})', all.length);
  if (tEn) tEn.textContent = t('已启用 ({0})', enabledCnt);
  if (tExp) tExp.textContent = t('常驻展开 ({0})', expandedCnt);
  if (tFold) tFold.textContent = t('已折叠 ({0})', foldedCnt);
  if (tMan) tMan.textContent = t('仅手动 ({0})', manualCnt);
  if (tPin) tPin.textContent = t('已置顶 ({0})', pinnedCnt);
  if (tDis) tDis.textContent = t('已禁用 ({0})', disabledCnt);
  const disAllBtn = document.getElementById('skillDisableAllBtn');
  if (disAllBtn) disAllBtn.style.display = enabledCnt > 0 ? '' : 'none';

  document.getElementById('guidePathLabel').textContent = d.guidePath || 'GUIDE.md';
  const ge = document.getElementById('guideEditor');
  if (document.activeElement !== ge && !state._guideDirty) {
    ge.value = d.guideContent || '';
  }

  const chipsEl = document.getElementById('skillSourceChips');
  if (chipsEl) {
    if (sources.length > 0) {
      let chipsHtml = '<button type="button" class="chip' + (skillState.source === 'all' ? ' active' : '') + '" onclick="setSkillSourceFilter(\'all\')">' + esc(t('全部来源')) + ' <span class="tnum">' + all.length + '</span></button>';
      sources.forEach((src, sIdx) => {
        const active = skillState.source === src.id;
        chipsHtml += '<button type="button" class="chip' + (active ? ' active' : '') + '" title="' + esc(src.dir || '') + '" onclick="setSkillSourceByIdx(' + sIdx + ')">' + esc(src.label || src.id) + ' <span class="tnum">' + (src.count || 0) + '</span></button>';
      });
      chipsEl.innerHTML = chipsHtml;
      chipsEl.style.display = '';
    } else {
      chipsEl.innerHTML = '';
      chipsEl.style.display = 'none';
    }
  }

  const q = (document.getElementById('skillSearch')?.value || '').trim().toLowerCase();
  const rows = all.map((s, idx) => ({ s, idx })).filter(({ s }) => {
    const customMode = getSkillCustomMode(s, modesMap);
    const isOn = isSkillEffectiveEnabled(s, enabled, disabled, autoEnable, customMode);
    const isPin = isSkillEffectivePinned(s, pinned);
    const ctxMode = computeSkillContextMode(s, isOn, isPin, pluginMode, customMode);
    if (skillState.status === 'enabled' && !isOn) return false;
    if (skillState.status === 'disabled' && isOn) return false;
    if (skillState.status === 'expanded' && ctxMode !== 'expanded') return false;
    if (skillState.status === 'folded' && ctxMode !== 'folded') return false;
    if (skillState.status === 'manual' && ctxMode !== 'manual-only') return false;
    if (skillState.status === 'pinned' && !isPin) return false;
    if (skillState.source !== 'all' && String(s.source || '') !== skillState.source) return false;
    if (q) {
      const hay = (String(s.name || '') + ' ' + String(s.description || '') + ' ' + String(s.source || '') + ' ' + String(s.path || '')).toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  skillState.filteredItems = rows.map(({ s }) => s);
  skillState.filteredNames = rows.map(({ s }) => skillConfigKey(s)).filter(Boolean);

  if (!rows.length) {
    const emptyMsg = (d.slowReady === false && !all.length)
      ? t('正在扫描本机技能...')
      : t('未发现匹配的技能，可点击右上角「重新扫描本机 Skills」刷新。');
    document.getElementById('skillsList').innerHTML = '<div class="empty" style="padding:24px">' + esc(emptyMsg) + '</div>';
    return;
  }
  document.getElementById('skillsList').innerHTML = rows.map(({ s, idx }) => {
    const name = String(s.name || '');
    const customMode = getSkillCustomMode(s, modesMap);
    const isOn = isSkillEffectiveEnabled(s, enabled, disabled, autoEnable, customMode);
    const isPin = isSkillEffectivePinned(s, pinned);
    const ctxMode = computeSkillContextMode(s, isOn, isPin, pluginMode, customMode);
    let ctxTag = '';
    if (!isOn) {
      ctxTag = '<span class="tag">' + esc(t('已禁用')) + '</span>';
    } else if (ctxMode === 'folded') {
      ctxTag = '<span class="tag warn" title="' + esc(t('claude_env 中默认折叠为名称，AI 可通过 skill_hub 搜索或按需加载')) + '">' + esc(t('默认折叠')) + '</span>';
    } else if (ctxMode === 'summary') {
      ctxTag = '<span class="tag" title="' + esc(t('claude_env 中仅展示首行摘要')) + '">' + esc(t('单行摘要')) + '</span>';
    } else if (ctxMode === 'manual-only') {
      ctxTag = '<span class="tag rec" title="' + esc(t('不注入模型上下文，仅手动点名调用')) + '">' + esc(t('仅手动调用')) + '</span>';
    } else if (ctxMode === 'expanded') {
      ctxTag = '<span class="tag ok" title="' + esc(t('claude_env 中常驻展示完整触发描述')) + '">' + esc(t('常驻展开')) + '</span>';
    }
    const customTag = (isOn && customMode)
      ? '<button type="button" class="tag rec tag-reset" onclick="resetSkillModeByIdx(' + idx + ')" title="' + esc(t('已手动指定该技能模式，点击恢复默认策略')) + '">' + esc(t('自定义 ↺')) + '</button>'
      : '';
    return '<div class="row" style="' + (!isOn ? 'opacity:0.75' : '') + '">' +
      '<div style="min-width:0;flex:1">' +
        '<div class="row-title">' +
          '<span class="mono" title="' + esc(s.path || '') + '">' + esc(name) + '</span>' +
          (s.source ? '<span class="tag">' + esc(s.source) + '</span>' : '') +
          ctxTag +
          customTag +
          (isPin ? '<span class="tag ok">' + esc(t('已置顶')) + '</span>' : '') +
        '</div>' +
        '<div class="row-desc" style="display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden" title="' + esc(s.description || s.path || '') + '">' + esc(s.description || s.path || '') + '</div>' +
      '</div>' +
      '<div class="btn-group" style="flex:none">' +
        '<button type="button" class="btn sm" onclick="openSkillPreview(' + idx + ')">' + esc(t('预览')) + '</button>' +
        '<button type="button" class="btn sm" onclick="openSkillDirByIdx(' + idx + ')" title="' + esc(t('在系统文件管理器中打开')) + '">' + esc(t('目录')) + '</button>' +
        '<button type="button" class="btn sm' + (isPin ? ' primary' : '') + '" onclick="toggleSkillPinByIdx(' + idx + ')">' + esc(isPin ? t('取消置顶') : t('置顶')) + '</button>' +
        renderSkillDepthSlider(idx, ctxMode) +
      '</div>' +
    '</div>';
  }).join('');
}

function setSkillSourceByIdx(sIdx) {
  const sources = Array.isArray(state.data?.skillSources) ? state.data.skillSources : [];
  const src = sources[sIdx];
  if (!src) return;
  skillState.source = (skillState.source === src.id) ? 'all' : src.id;
  renderSkills();
}

async function rescanSkills() {
  const btn = document.getElementById('skillRescanBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/ui/admin/skills/list');
    if (res && state.data) {
      state.data.skills = res.skills || [];
      state.data.skillSources = res.sources || [];
      if (Array.isArray(res.enabledSkills)) state.data.enabledSkills = res.enabledSkills;
      if (Array.isArray(res.disabledSkills)) state.data.disabledSkills = res.disabledSkills;
      if (Array.isArray(res.pinnedSkills)) state.data.pinnedSkills = res.pinnedSkills;
      if (res.pluginSkillsMode) state.data.pluginSkillsMode = res.pluginSkillsMode;
      if (res.skillModes && typeof res.skillModes === 'object') state.data.skillModes = res.skillModes;
      renderSkills();
      toast(t('扫描完成，共发现 {0} 项本机 Skills', (res.skills || []).length));
    }
  } catch (err) {
    toast(err.message || '扫描失败', true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function openSkillPreview(idx) {
  const sk = skillState.list[idx];
  if (!sk) return;
  const cfgKey = skillConfigKey(sk);
  skillState.previewName = sk.name || '';
  skillState.previewConfigKey = cfgKey;
  skillState.previewPath = sk.path || '';
  document.getElementById('skillPreviewTitle').textContent = sk.name || t('Skill 内容');
  document.getElementById('skillPreviewSource').textContent = sk.source || 'local';
  document.getElementById('skillPreviewPath').textContent = sk.path || '';
  document.getElementById('skillPreviewBody').textContent = t('正在加载 SKILL.md...');
  document.getElementById('skillPreviewModal').classList.add('open');
  try {
    const res = await api('/api/ui/admin/skills/read?name=' + encodeURIComponent(sk.name) + '&configKey=' + encodeURIComponent(cfgKey));
    if (res) {
      document.getElementById('skillPreviewBody').textContent = res.content || t('(空文件)');
    }
  } catch (err) {
    document.getElementById('skillPreviewBody').textContent = t('读取失败：{0}', err.message || t('未知错误'));
  }
}

function closeSkillPreviewModal() {
  document.getElementById('skillPreviewModal')?.classList.remove('open');
}

async function openPreviewSkillDir() {
  if (!skillState.previewName && !skillState.previewConfigKey) return;
  try {
    await api('/api/ui/admin/skills/open', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: skillState.previewName || '', configKey: skillState.previewConfigKey || '' })
    });
  } catch (err) { toast(err.message || '打开目录失败', true); }
}

async function openSkillDirByIdx(idx) {
  const sk = skillState.list[idx];
  if (!sk) return;
  try {
    await api('/api/ui/admin/skills/open', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: sk.name || '', configKey: skillConfigKey(sk) })
    });
  } catch (err) { toast(err.message || '打开目录失败', true); }
}

function scheduleSkillSave(toastMsg) {
  clearTimeout(skillState.saveTimer);
  skillState.saveTimer = setTimeout(async () => {
    try {
      const res = await api('/api/ui/admin/skills', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          enabledSkills: state.data?.enabledSkills || [],
          disabledSkills: state.data?.disabledSkills || [],
          pinnedSkills: state.data?.pinnedSkills || [],
          pluginSkillsMode: state.data?.pluginSkillsMode || 'deferred',
          skillModes: state.data?.skillModes || {}
        })
      });
      if (res && state.data) {
        if (Array.isArray(res.enabledSkills)) state.data.enabledSkills = res.enabledSkills;
        if (Array.isArray(res.disabledSkills)) state.data.disabledSkills = res.disabledSkills;
        if (Array.isArray(res.pinnedSkills)) state.data.pinnedSkills = res.pinnedSkills;
        if (res.pluginSkillsMode) state.data.pluginSkillsMode = res.pluginSkillsMode;
        if (res.skillModes && typeof res.skillModes === 'object') state.data.skillModes = res.skillModes;
        if (Array.isArray(res.skills)) state.data.skills = res.skills;
        if (Array.isArray(res.sources)) state.data.skillSources = res.sources;
        renderSkills();
      }
      if (toastMsg) toast(toastMsg);
    } catch (err) {
      toast(err.message || '保存技能状态失败', true);
      loadAll(false);
    }
  }, 180);
}

function setSkillModeByIdx(idx, targetMode) {
  const sk = skillState.list[idx];
  if (!sk || !state.data) return;
  const cfgName = skillConfigKey(sk);
  const cfgKey = cfgName.toLowerCase();
  const dispKey = String(sk.name || '').toLowerCase();
  const claimedCfgKeys = new Set((state.data.skills || []).map(x => skillConfigKey(x).toLowerCase()).filter(Boolean));
  const autoEnable = !!state.data.permissions?.autoEnableSkills;
  const pluginMode = state.data.pluginSkillsMode || 'deferred';
  const enMap = new Map((state.data.enabledSkills || []).map(x => [String(x).toLowerCase(), x]));
  const disMap = new Map((state.data.disabledSkills || []).map(x => [String(x).toLowerCase(), x]));
  const pinSet = new Set((state.data.pinnedSkills || []).map(x => String(x).toLowerCase()));
  const modesMap = buildSkillModesMap(state.data.skillModes);

  enMap.delete(cfgKey);
  disMap.delete(cfgKey);
  if (dispKey && dispKey !== cfgKey && !claimedCfgKeys.has(dispKey)) {
    enMap.delete(dispKey);
    disMap.delete(dispKey);
    modesMap.delete(dispKey);
  }

  if (targetMode === 'disabled') {
    if (autoEnable) disMap.set(cfgKey, cfgName);
    sk.disabled = true;
  } else {
    const normMode = normalizeSkillCustomMode(targetMode);
    if (!normMode) return;
    enMap.set(cfgKey, cfgName);
    sk.disabled = false;
    const isPin = isSkillEffectivePinned(sk, pinSet);
    const defMode = computeSkillDefaultContextMode(sk, isPin, pluginMode);
    if (normMode === defMode && sk.overrideMode !== 'off') {
      modesMap.delete(cfgKey);
      sk.customMode = '';
    } else {
      modesMap.set(cfgKey, normMode);
      sk.customMode = normMode;
    }
  }

  const nextModes = {};
  modesMap.forEach((v, k) => { nextModes[k] = v; });
  state.data.enabledSkills = Array.from(enMap.values());
  state.data.disabledSkills = Array.from(disMap.values());
  state.data.skillModes = nextModes;
  renderSkills();
  scheduleSkillSave();
}

function resetSkillModeByIdx(idx) {
  const sk = skillState.list[idx];
  if (!sk || !state.data) return;
  const cfgKey = skillConfigKey(sk).toLowerCase();
  const dispKey = String(sk.name || '').toLowerCase();
  const claimedCfgKeys = new Set((state.data.skills || []).map(x => skillConfigKey(x).toLowerCase()).filter(Boolean));
  const modesMap = buildSkillModesMap(state.data.skillModes);
  modesMap.delete(cfgKey);
  if (dispKey && dispKey !== cfgKey && !claimedCfgKeys.has(dispKey)) {
    modesMap.delete(dispKey);
  }
  const nextModes = {};
  modesMap.forEach((v, k) => { nextModes[k] = v; });
  state.data.skillModes = nextModes;
  sk.customMode = '';
  renderSkills();
  scheduleSkillSave(t('已恢复该技能默认上下文策略'));
}

function toggleSkillEnableByIdx(idx) {
  const sk = skillState.list[idx];
  if (!sk || !state.data) return;
  const autoEnable = !!state.data.permissions?.autoEnableSkills;
  const enSet = new Set((state.data.enabledSkills || []).map(x => String(x).toLowerCase()));
  const disSet = new Set((state.data.disabledSkills || []).map(x => String(x).toLowerCase()));
  const modesMap = buildSkillModesMap(state.data.skillModes);
  const customMode = getSkillCustomMode(sk, modesMap);
  const wasOn = isSkillEffectiveEnabled(sk, enSet, disSet, autoEnable, customMode);
  if (wasOn) {
    setSkillModeByIdx(idx, 'disabled');
    return;
  }
  const pinSet = new Set((state.data.pinnedSkills || []).map(x => String(x).toLowerCase()));
  const defMode = computeSkillDefaultContextMode(sk, isSkillEffectivePinned(sk, pinSet), state.data.pluginSkillsMode || 'deferred');
  setSkillModeByIdx(idx, customMode || (defMode === 'summary' ? 'folded' : defMode));
}

function toggleSkillPinByIdx(idx) {
  const sk = skillState.list[idx];
  if (!sk || !state.data) return;
  const cfgName = skillConfigKey(sk);
  const cfgKey = cfgName.toLowerCase();
  const dispKey = String(sk.name || '').toLowerCase();
  const claimedCfgKeys = new Set((state.data.skills || []).map(x => skillConfigKey(x).toLowerCase()).filter(Boolean));
  const pinMap = new Map((state.data.pinnedSkills || []).map(x => [String(x).toLowerCase(), x]));
  const wasPinned = isSkillEffectivePinned(sk, new Set(pinMap.keys()));
  pinMap.delete(cfgKey);
  if (dispKey && dispKey !== cfgKey && !claimedCfgKeys.has(dispKey)) {
    pinMap.delete(dispKey);
  }
  if (!wasPinned) {
    pinMap.set(cfgKey, cfgName);
    const modesMap = buildSkillModesMap(state.data.skillModes);
    if (modesMap.get(cfgKey) === 'expanded' && sk.overrideMode !== 'off') {
      modesMap.delete(cfgKey);
      const nextModes = {};
      modesMap.forEach((v, k) => { nextModes[k] = v; });
      state.data.skillModes = nextModes;
      sk.customMode = '';
    }
  }
  state.data.pinnedSkills = Array.from(pinMap.values());
  sk.pinned = !wasPinned;
  renderSkills();
  scheduleSkillSave();
}

function batchSetSkills(enable) {
  if (!state.data) return;
  const items = skillState.filteredItems || [];
  if (!items.length) { toast('当前列表没有可操作的技能'); return; }
  const autoEnable = !!state.data.permissions?.autoEnableSkills;
  const enMap = new Map((state.data.enabledSkills || []).map(x => [String(x).toLowerCase(), x]));
  const disMap = new Map((state.data.disabledSkills || []).map(x => [String(x).toLowerCase(), x]));
  const claimedCfgKeys = new Set((state.data.skills || []).map(x => skillConfigKey(x).toLowerCase()).filter(Boolean));
  items.forEach(sk => {
    const cfgName = skillConfigKey(sk);
    const cfgKey = cfgName.toLowerCase();
    const dispKey = String(sk.name || '').toLowerCase();
    if (!cfgKey) return;
    if (dispKey && dispKey !== cfgKey && !claimedCfgKeys.has(dispKey)) {
      enMap.delete(dispKey);
      disMap.delete(dispKey);
    }
    if (enable) {
      enMap.set(cfgKey, cfgName);
      disMap.delete(cfgKey);
    } else {
      enMap.delete(cfgKey);
      if (autoEnable) disMap.set(cfgKey, cfgName);
    }
    sk.disabled = !enable;
  });
  state.data.enabledSkills = Array.from(enMap.values());
  state.data.disabledSkills = Array.from(disMap.values());
  renderSkills();
  scheduleSkillSave(enable ? t('已启用当前列表 {0} 项技能', items.length) : t('已禁用当前列表 {0} 项技能', items.length));
}

function disableAllSkills() {
  if (!state.data) return;
  const autoEnable = !!state.data.permissions?.autoEnableSkills;
  state.data.enabledSkills = [];
  if (autoEnable) {
    state.data.disabledSkills = (state.data.skills || []).map(s => skillConfigKey(s)).filter(Boolean);
  } else {
    state.data.disabledSkills = [];
  }
  (state.data.skills || []).forEach(s => { s.disabled = true; });
  renderSkills();
  scheduleSkillSave('已禁用全部本机技能');
}

document.getElementById('guideEditor').addEventListener('input', () => {
  state._guideDirty = true;
  const tag = document.getElementById('guideDirtyTag');
  if (tag) tag.style.display = '';
});
document.getElementById('guideEditor').addEventListener('keydown', (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    e.preventDefault();
    saveGuide();
  }
});

async function saveGuide() {
  try {
    await api('/api/ui/admin/guide', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: document.getElementById('guideEditor').value })
    });
    state._guideDirty = false;
    const tag = document.getElementById('guideDirtyTag');
    if (tag) tag.style.display = 'none';
    toast('已保存 GUIDE.md');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
}

async function runMesh(action) {
  try {
    const res = await api('/api/ui/admin/mesh', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action })
    });
    const r = res.result || {};
    document.getElementById('meshResultText').textContent = (action === 'install' ? t('安装完成：') : t('卸载完成：')) + JSON.stringify(r);
    toast(action === 'install' ? 'Mesh 技能已同步' : 'Mesh 技能已卸载');
    loadAll(false);
  } catch (err) { toast(err.message || '操作失败', true); }
}

async function setIconPreset(preset) {
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ iconPreset: preset })
    });
    await loadAll(false);
    const ts = Date.now();
    const bi = document.getElementById('brandIcon');
    if (bi) bi.src = '/favicon.png?t=' + ts;
    const fav = document.getElementById('pageFavicon');
    if (fav) fav.href = '/favicon.png?t=' + ts;
    toast('已更新设备图标预设');
  } catch (err) { toast(err.message || '更新失败', true); }
}

document.getElementById('addCollabForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const name = document.getElementById('collabName').value.trim();
  const url = document.getElementById('collabUrl').value.trim();
  if (!name || !url) return;
  const cur = (state.data?.collabNodes || []).slice();
  cur.push({ id: 'node_' + Date.now(), name, url, addedAt: new Date().toISOString() });
  try {
    await api('/api/ui/admin/collab', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ nodes: cur }) });
    document.getElementById('collabName').value = '';
    document.getElementById('collabUrl').value = '';
    await loadAll(false);
    toast('已添加协作节点');
  } catch (err) { toast(err.message || '添加失败', true); }
});

async function removeCollab(idx) {
  const cur = (state.data?.collabNodes || []).slice();
  cur.splice(idx, 1);
  try {
    await api('/api/ui/admin/collab', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ nodes: cur }) });
    await loadAll(false);
    toast('已移除协作节点');
  } catch (err) { toast(err.message || '移除失败', true); }
}

async function toggleAutostart(action) {
  try {
    const res = await api('/api/ui/admin/service', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ action }) });
    await loadAll(false);
    toast(res.message || '操作成功');
  } catch (err) { toast(err.message || '操作失败', true); }
}

let latestUpdateInfo = null;

async function checkUpdates() {
  const el = document.getElementById('updateCheckText');
  const applyBtn = document.getElementById('applyUpdateBtn');
  const checkBtn = document.getElementById('checkUpdateBtn');
  if (checkBtn) checkBtn.disabled = true;
  el.textContent = t('正在检查 GitHub Releases 最新版本...');
  try {
    const res = await api('/api/ui/admin/update-check');
    latestUpdateInfo = res;
    const latest = res.latestVersion || res.latestUpstream || res.currentVersion;
    if (res.hasUpdate) {
      let msg = esc(t('发现新版本')) + ' <span class="mono">v' + esc(latest) + '</span>' + esc(t('（当前 v{0}）', res.currentVersion));
      if (res.canSelfUpdate && res.assetName) {
        const mb = res.assetSize ? (' · ' + (res.assetSize / 1048576).toFixed(1) + ' MB') : '';
        msg += esc(t(' · 可直接热更新（{0}）', res.assetName + mb));
        if (applyBtn) applyBtn.style.display = '';
      } else if (res.releaseUrl) {
        msg += ' · <a href="' + esc(res.releaseUrl) + '" target="_blank" rel="noopener" style="color:var(--focus)">' + esc(t('查看 Release 页面')) + '</a>';
        if (applyBtn) applyBtn.style.display = 'none';
      }
      el.innerHTML = msg;
    } else {
      el.textContent = t('已是最新版本（v{0}，来源 {1}）', latest, res.repo || 'GitHub');
      if (applyBtn) applyBtn.style.display = 'none';
    }
  } catch (err) {
    el.textContent = err.message || t('检查更新失败');
  } finally {
    if (checkBtn) checkBtn.disabled = false;
  }
}

async function applySelfUpdate() {
  const applyBtn = document.getElementById('applyUpdateBtn');
  const wrap = document.getElementById('updateProgressWrap');
  const bar = document.getElementById('updateProgressBar');
  const ptxt = document.getElementById('updateProgressText');
  if (applyBtn) applyBtn.disabled = true;
  if (wrap) wrap.style.display = '';
  if (bar) bar.style.width = '5%';
  if (ptxt) ptxt.textContent = t('正在启动下载任务...');
  try {
    await api('/api/ui/admin/update/apply', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        downloadUrl: latestUpdateInfo?.downloadUrl || '',
        checksumUrl: latestUpdateInfo?.checksumUrl || '',
        assetName: latestUpdateInfo?.assetName || '',
        restart: true
      })
    });
    const poll = setInterval(async () => {
      try {
        const st = await api('/api/ui/admin/update/status');
        const pct = Math.max(5, Number(st.percent || 0));
        if (bar) bar.style.width = pct + '%';
        if (st.state === 'downloading') {
          if (st.stage === 'probing') {
            if (ptxt) ptxt.textContent = t('正在并行测速选择最快下载源...');
          } else {
            const dl = ((st.downloadedBytes || 0) / 1048576).toFixed(1);
            const tot = st.totalBytes ? (' / ' + (st.totalBytes / 1048576).toFixed(1) + ' MB') : ' MB';
            const src = st.downloadSource ? ('[' + st.downloadSource + (st.totalAttempts > 1 ? (' ' + (st.attempt || 1) + '/' + st.totalAttempts) : '') + '] ') : '';
            const spd = st.speedBytesPerSec ? (' · ' + formatSpeed(st.speedBytesPerSec)) : '';
            const eta = st.etaSeconds > 0 ? (' · ' + t('剩余约 {0}s', st.etaSeconds)) : '';
            if (ptxt) ptxt.textContent = t('正在下载更新包：{0}', src + dl + tot + ' (' + pct + '%)' + spd + eta);
          }
        } else if (st.state === 'verifying') {
          if (ptxt) ptxt.textContent = t('正在校验可执行文件与 SHA-256...');
        } else if (st.state === 'applying') {
          if (ptxt) ptxt.textContent = t('正在原子替换可执行文件...');
        } else if (st.state === 'restarting' || st.state === 'updated') {
          clearInterval(poll);
          if (bar) bar.style.width = '100%';
          if (ptxt) ptxt.textContent = t('更新完成，服务正在重启，等待自动重连...');
          waitForServerBackOnline();
        } else if (st.state === 'error') {
          clearInterval(poll);
          if (ptxt) ptxt.textContent = t('更新失败：{0}', st.error || t('未知错误'));
          toast(st.error || '更新失败', true);
          if (applyBtn) applyBtn.disabled = false;
        }
      } catch (_) {
        // Server likely restarting
        clearInterval(poll);
        if (ptxt) ptxt.textContent = t('服务重启中，正在等待重新上线...');
        waitForServerBackOnline();
      }
    }, 500);
  } catch (err) {
    if (ptxt) ptxt.textContent = err.message || t('启动热更新失败');
    toast(err.message || '启动热更新失败', true);
    if (applyBtn) applyBtn.disabled = false;
  }
}

function confirmRestartServer() {
  openConfirm('重启 LocalMCP 服务', '服务将优雅关闭并自动拉起新进程（约 1-2 秒），修改过的端口或配置将生效。', async () => {
    try {
      await api('/api/ui/admin/restart', { method: 'POST' });
      toast('服务正在重启，请稍候...');
      waitForServerBackOnline();
    } catch (err) {
      toast(err.message || '触发重启失败', true);
    }
  });
}

let adminPresenceES = null;
function connectAdminPresence() {
  if (state.clientStopped || adminPresenceES || typeof EventSource === 'undefined') return;
  try {
    const es = new EventSource('/api/ui/admin/presence');
    adminPresenceES = es;
    es.onerror = () => {
      if (state.clientStopped) closeAdminPresence();
    };
  } catch (_) {}
}
function closeAdminPresence() {
  if (!adminPresenceES) return;
  try { adminPresenceES.close(); } catch (_) {}
  adminPresenceES = null;
}

const tunnelSync = {
  es: null,
  lastMsgAt: 0,
  lastSyncAt: 0,
  lastInstanceId: '',
  lastRevision: 0,
  watchdogTimer: null,
  pollTimer: null,
  reconnectTimer: null,
  countdownTimer: null,
  pollInFlight: false,
  adminDisconnected: false
};

function formatSyncTime(ts) {
  if (!ts) return '-';
  try {
    return new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  } catch (_) {
    return '-';
  }
}

function setAdminDisconnected(disconnected, detail) {
  tunnelSync.adminDisconnected = !!disconnected;
  const banner = document.getElementById('adminSyncLostBanner');
  const detailEl = document.getElementById('adminSyncLostDetail');
  const pill = document.getElementById('serverStatusPill');
  const pillText = document.getElementById('serverStatusText');
  if (disconnected) {
    if (banner) banner.classList.add('show');
    if (detailEl) {
      const lastStr = tunnelSync.lastSyncAt ? t('最后同步时间：{0}。', formatSyncTime(tunnelSync.lastSyncAt)) : '';
      detailEl.textContent = (detail ? detail + ' ' : '') + lastStr + t('如果当前通过公网隧道访问管理页，隧道可能正在自动重连，系统每 10 秒自动探测恢复。');
    }
    if (pill && !state.clientStopped) pill.classList.add('offline');
    if (pillText && !state.clientStopped) pillText.textContent = t('连接已中断');
    renderOverviewTunnelSummary();
    const statusTag = document.getElementById('tunnelStatusTag');
    if (statusTag) {
      statusTag.className = 'tag err';
      statusTag.textContent = t('状态未知（与管理服务失联）');
    }
  } else {
    if (banner) banner.classList.remove('show');
    if (pill && !state.clientStopped) pill.classList.remove('offline');
    if (pillText && !state.clientStopped) pillText.textContent = t('运行中');
    renderOverviewTunnelSummary();
  }
}

function updateTunnelCountdown() {
  const tu = state.data?.tunnel;
  if (!tu || tu.phase !== 'retry_wait' || !tu.nextRetryAt || tunnelSync.adminDisconnected) {
    if (tunnelSync.countdownTimer) {
      clearInterval(tunnelSync.countdownTimer);
      tunnelSync.countdownTimer = null;
    }
    return;
  }
  const metaText = document.getElementById('tunnelLiveMetaText');
  if (!metaText) return;
  const sec = Math.max(0, Math.ceil((new Date(tu.nextRetryAt).getTime() - Date.now()) / 1000));
  const parts = [];
  if (tu.failureReason) parts.push(t('故障原因: {0}', tu.failureReason));
  if (tu.retryAttempt > 0) parts.push(t('重试次数: {0}', tu.retryAttempt));
  parts.push(t('下次重试: {0}s 后', sec));
  if (tu.lastHealthyAt) parts.push(t('最后健康: {0}', formatTime(tu.lastHealthyAt)));
  metaText.textContent = parts.join(' · ');
}

function renderTunnelStatusOnly() {
  if (!state.data) return;
  const tu = state.data.tunnel || {};
  const phase = tu.phase || tu.status || 'stopped';
  renderOverviewTunnelSummary();
  const stTag = document.getElementById('tunnelStatusTag');
  if (stTag) {
    const tagMap = {
      connected: ['ok', '已连接'],
      degraded: ['warn', '公网探测异常'],
      reconnecting: ['warn', '自动重连中...'],
      retry_wait: ['warn', '等待自动重试'],
      starting: ['warn', '正在建立隧道...'],
      error: ['err', '连接失败'],
      stopped: ['', '未开启']
    };
    const tm = tagMap[phase] || ['', '未开启'];
    stTag.className = 'tag' + (tm[0] ? ' ' + tm[0] : '');
    stTag.textContent = t(tm[1]);
  }
  const provSub = document.getElementById('tunnelProviderSub');
  const resolvedProv = tu.resolvedProvider || tu.mode || '';
  if (provSub) {
    if (phase === 'degraded') {
      provSub.textContent = t('当前通道：{0}（健康检查异常）', resolvedProv);
    } else if (phase === 'reconnecting') {
      provSub.textContent = t('正在自动重连：{0}（第 {1} 次）', resolvedProv, tu.retryAttempt || 1);
    } else if (phase === 'retry_wait') {
      provSub.textContent = t('通道 {0} 已排期自动重连（第 {1} 次）', resolvedProv, tu.retryAttempt || 1);
    } else if (tu.status === 'connected' || phase === 'connected') {
      provSub.textContent = t('当前通道：{0}', resolvedProv);
    } else if (phase === 'starting' || tu.status === 'connecting') {
      provSub.textContent = t('正在建立通道：{0}', resolvedProv);
    } else if (phase === 'error' || tu.status === 'error') {
      provSub.textContent = t('最近尝试：{0}', resolvedProv);
    } else {
      provSub.textContent = t('未启用公网穿透');
    }
  }
  const connBox = document.getElementById('tunnelConnectedBox');
  const pubEl = document.getElementById('tunnelPublicUrl');
  const localHint = document.getElementById('tunnelLocalHint');
  if (tu.publicUrl && (tu.status === 'connected' || phase === 'connected' || phase === 'degraded')) {
    if (connBox) connBox.style.display = '';
    if (pubEl) pubEl.textContent = tu.publicUrl;
    if (localHint) localHint.style.display = 'none';
  } else {
    if (connBox) connBox.style.display = 'none';
    if (localHint) localHint.style.display = '';
  }
  const metaWrap = document.getElementById('tunnelLiveMeta');
  const metaText = document.getElementById('tunnelLiveMetaText');
  const retryBtn = document.getElementById('tunnelRetryNowBtn');
  if (metaWrap && metaText) {
    const parts = [];
    if (tu.failureReason) parts.push(t('故障原因: {0}', tu.failureReason));
    if (tu.consecutiveProbeFailures > 0) parts.push(t('连续探测失败: {0} 次', tu.consecutiveProbeFailures));
    if (tu.retryAttempt > 0) parts.push(t('重试次数: {0}', tu.retryAttempt));
    if (tu.nextRetryAt) {
      const sec = Math.max(0, Math.ceil((new Date(tu.nextRetryAt).getTime() - Date.now()) / 1000));
      parts.push(t('下次重试: {0}s 后', sec));
    }
    if (tu.lastHealthyAt) parts.push(t('最后健康: {0}', formatTime(tu.lastHealthyAt)));
    if (parts.length) {
      metaWrap.style.display = '';
      metaText.textContent = parts.join(' · ');
    } else {
      metaWrap.style.display = 'none';
    }
    if (retryBtn) {
      const showRetry = phase === 'degraded' || phase === 'retry_wait' || phase === 'error';
      retryBtn.style.display = showRetry ? '' : 'none';
    }
  }
  const errBox = document.getElementById('tunnelErrorBox');
  if (errBox) {
    if (tu.lastError) {
      errBox.style.display = '';
      errBox.textContent = tu.lastError;
    } else {
      errBox.style.display = 'none';
    }
  }
  const warnBox = document.getElementById('tunnelWarningBox');
  if (warnBox) {
    if (tu.warning) {
      warnBox.style.display = '';
      warnBox.textContent = tu.warning;
    } else {
      warnBox.style.display = 'none';
    }
  }
  if (phase === 'retry_wait' && tu.nextRetryAt) {
    if (!tunnelSync.countdownTimer) {
      tunnelSync.countdownTimer = setInterval(updateTunnelCountdown, 1000);
    }
  } else if (tunnelSync.countdownTimer) {
    clearInterval(tunnelSync.countdownTimer);
    tunnelSync.countdownTimer = null;
  }
}

function applyTunnelSnapshot(snap, opts) {
  if (!snap || typeof snap !== 'object') return false;
  const inst = String(snap.instanceId || '');
  const rev = Number(snap.revision || 0);
  if (inst && tunnelSync.lastInstanceId && inst !== tunnelSync.lastInstanceId) {
    tunnelSync.lastInstanceId = inst;
    tunnelSync.lastRevision = rev;
  } else {
    if (rev > 0 && tunnelSync.lastRevision > 0 && rev < tunnelSync.lastRevision) {
      return false;
    }
    if (inst) tunnelSync.lastInstanceId = inst;
    if (rev > 0) tunnelSync.lastRevision = rev;
  }
  tunnelSync.lastSyncAt = Date.now();
  if (state.data) {
    const prevMcpUrl = state.data.mcpUrl || '';
    const prevPubUrl = state.data.publicUrl || '';
    state.data.tunnel = snap;
    const phase = snap.phase || snap.status || 'stopped';
    const hasPublic = !!snap.publicUrl && (snap.status === 'connected' || phase === 'connected' || phase === 'degraded');
    const mcpPath = state.data.mcpPath || '/mcp';
    const secretKey = state.data.secretKey || '';
    if (hasPublic) {
      state.data.publicUrl = snap.publicUrl;
      const pubMcp = snap.publicMcpUrl || (snap.publicUrl.replace(/\/+$/, '') + mcpPath);
      state.data.publicMcpUrl = pubMcp;
      state.data.mcpUrl = secretKey ? (pubMcp + '?secret-key=' + secretKey) : pubMcp;
    } else {
      state.data.publicUrl = '';
      state.data.publicMcpUrl = '';
      const localScheme = state.data.localHttps ? 'https' : 'http';
      const localBase = localScheme + '://127.0.0.1:' + (state.data.port || 8787) + mcpPath;
      state.data.mcpUrl = secretKey ? (localBase + '?secret-key=' + secretKey) : localBase;
    }
    if (tunnelSync.adminDisconnected) {
      setAdminDisconnected(false);
    }
    if (!opts || !opts.skipRender) {
      if (state.data.mcpUrl !== prevMcpUrl || state.data.publicUrl !== prevPubUrl) {
        const mcpEl = document.getElementById('mcpUrlText');
        if (mcpEl) mcpEl.textContent = state.revealed ? state.data.mcpUrl : maskUrl(state.data.mcpUrl);
        const snipEl = document.getElementById('snippetCode');
        if (snipEl) snipEl.textContent = buildSnippet(state.snippet);
      }
      renderTunnelStatusOnly();
    }
  } else if (tunnelSync.adminDisconnected) {
    setAdminDisconnected(false);
  }
  return true;
}

async function pollTunnelStatusOnce() {
  if (state.clientStopped || tunnelSync.pollInFlight) return;
  tunnelSync.pollInFlight = true;
  const ctrl = typeof AbortController !== 'undefined' ? new AbortController() : null;
  const timer = ctrl ? setTimeout(() => ctrl.abort(), 5000) : null;
  try {
    const res = await fetch('/api/ui/admin/tunnel/status', {
      cache: 'no-store',
      credentials: 'same-origin',
      signal: ctrl ? ctrl.signal : undefined
    });
    if (!res.ok) {
      if (res.status === 401 || res.status === 403) {
        location.href = '/login';
        return;
      }
      throw new Error('HTTP ' + res.status);
    }
    const payload = await res.json();
    applyTunnelSnapshot(payload && payload.tunnel ? payload.tunnel : payload);
  } catch (_) {
    if (!state.clientStopped) {
      setAdminDisconnected(true);
    }
  } finally {
    if (timer) clearTimeout(timer);
    tunnelSync.pollInFlight = false;
  }
}

function startTunnelFallbackPoll() {
  if (state.clientStopped || tunnelSync.pollTimer) return;
  pollTunnelStatusOnce();
  tunnelSync.pollTimer = setInterval(pollTunnelStatusOnce, 10000);
}

function stopTunnelFallbackPoll() {
  if (!tunnelSync.pollTimer) return;
  clearInterval(tunnelSync.pollTimer);
  tunnelSync.pollTimer = null;
}

function connectTunnelSync() {
  if (state.clientStopped || tunnelSync.es || typeof EventSource === 'undefined') return;
  if (tunnelSync.reconnectTimer) {
    clearTimeout(tunnelSync.reconnectTimer);
    tunnelSync.reconnectTimer = null;
  }
  try {
    const es = new EventSource('/api/ui/admin/tunnel/events');
    tunnelSync.es = es;
    tunnelSync.lastMsgAt = Date.now();
    const markAlive = () => {
      tunnelSync.lastMsgAt = Date.now();
      stopTunnelFallbackPoll();
      if (tunnelSync.adminDisconnected) {
        setAdminDisconnected(false);
        pollTunnelStatusOnce();
      }
    };
    es.addEventListener('snapshot', (ev) => {
      markAlive();
      try {
        const snap = JSON.parse(ev.data);
        applyTunnelSnapshot(snap);
      } catch (_) {}
    });
    es.addEventListener('heartbeat', () => {
      markAlive();
    });
    es.onerror = () => {
      if (state.clientStopped) {
        closeTunnelSync();
        return;
      }
      startTunnelFallbackPoll();
      if (es.readyState === EventSource.CLOSED) {
        try { es.close(); } catch (_) {}
        if (tunnelSync.es === es) tunnelSync.es = null;
        if (!tunnelSync.reconnectTimer) {
          tunnelSync.reconnectTimer = setTimeout(() => {
            tunnelSync.reconnectTimer = null;
            connectTunnelSync();
          }, 5000);
        }
      }
    };
    if (!tunnelSync.watchdogTimer) {
      tunnelSync.watchdogTimer = setInterval(() => {
        if (state.clientStopped) {
          closeTunnelSync();
          return;
        }
        if (tunnelSync.lastMsgAt > 0 && Date.now() - tunnelSync.lastMsgAt > 45000) {
          startTunnelFallbackPoll();
        }
      }, 5000);
    }
  } catch (_) {
    startTunnelFallbackPoll();
  }
}

function closeTunnelSync() {
  if (tunnelSync.es) {
    try { tunnelSync.es.close(); } catch (_) {}
    tunnelSync.es = null;
  }
  if (tunnelSync.watchdogTimer) {
    clearInterval(tunnelSync.watchdogTimer);
    tunnelSync.watchdogTimer = null;
  }
  stopTunnelFallbackPoll();
  if (tunnelSync.reconnectTimer) {
    clearTimeout(tunnelSync.reconnectTimer);
    tunnelSync.reconnectTimer = null;
  }
  if (tunnelSync.countdownTimer) {
    clearInterval(tunnelSync.countdownTimer);
    tunnelSync.countdownTimer = null;
  }
}

async function retryTunnelNow() {
  const btn = document.getElementById('tunnelRetryNowBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/ui/admin/tunnel/retry', { method: 'POST' });
    if (res && res.tunnel) applyTunnelSnapshot(res.tunnel);
    toast('已触发隧道立即重连');
  } catch (err) {
    toast(err.message || '触发重连失败', true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible' && !state.clientStopped) {
    pollTunnelStatusOnce();
    if (!tunnelSync.es || tunnelSync.es.readyState === EventSource.CLOSED) {
      connectTunnelSync();
    }
  }
});

window.addEventListener('pagehide', () => { closeAdminPresence(); closeTunnelSync(); });
window.addEventListener('beforeunload', () => { closeAdminPresence(); closeTunnelSync(); });

function markClientStopped() {
  state.clientStopped = true;
  closeAdminPresence();
  closeTunnelSync();
  clearInterval(state.autoTimer);
  clearTimeout(state.slowTimer);
  const pill = document.getElementById('serverStatusPill');
  const pillText = document.getElementById('serverStatusText');
  if (pill) pill.classList.add('offline');
  if (pillText) pillText.textContent = t('已关闭');
  const btn = document.getElementById('topShutdownBtn');
  const btnText = document.getElementById('topShutdownText');
  if (btn) btn.disabled = true;
  if (btnText) btnText.textContent = t('已关闭');
  const banner = document.getElementById('shutdownBanner');
  if (banner) banner.classList.add('show');
}

function confirmShutdownClient() {
  if (state.clientStopped) return;
  openConfirm(
    '关闭 LocalMCP 客户端',
    '关闭后将立即停止本地 MCP 服务、断开公网隧道并退出客户端（图标消失且服务不可用）；重新打开应用图标即可恢复使用。',
    async () => {
      const btn = document.getElementById('topShutdownBtn');
      if (btn) btn.disabled = true;
      try {
        await api('/api/ui/admin/shutdown', { method: 'POST' });
        markClientStopped();
        toast('客户端已关闭，服务已停止');
        setTimeout(() => { try { window.close(); } catch (_) {} }, 500);
      } catch (err) {
        if (btn && !state.clientStopped) btn.disabled = false;
        toast(err.message || '关闭客户端失败', true);
      }
    },
    '确认关闭'
  );
}

function waitForServerBackOnline() {
  let tries = 0;
  const isLocalHost = location.hostname === '127.0.0.1' || location.hostname === 'localhost';
  const curPort = Number(location.port || (location.protocol === 'https:' ? 443 : 80));
  const targetPort = Number(state.data?.port || curPort);
  const movedOrigin = isLocalHost && targetPort > 0 && targetPort !== curPort
    ? location.protocol + '//' + location.hostname + ':' + targetPort
    : '';
  const timer = setInterval(async () => {
    tries++;
    if (tries > 40) { clearInterval(timer); return; }
    if (movedOrigin) {
      try {
        const r = await fetch(movedOrigin + '/health', { cache: 'no-store', mode: 'no-cors' });
        if (r.ok || r.type === 'opaque') {
          clearInterval(timer);
          toast(t('服务已在端口 {0} 重启上线，正在跳转', targetPort));
          setTimeout(() => { location.href = movedOrigin + location.pathname + (location.hash || ''); }, 400);
          return;
        }
      } catch (_) {}
    }
    try {
      const r = await fetch('/health', { cache: 'no-store' });
      if (r.ok) {
        clearInterval(timer);
        toast('服务已重启上线，正在刷新页面');
        setTimeout(() => location.reload(), 400);
      }
    } catch (_) {}
  }, 800);
}

function formatRuntimeLogLines(logs) {
  if (!Array.isArray(logs) || !logs.length) return '';
  return logs.map(l => (formatTime(l.time) || l.time || '') + ' [' + (l.level || 'INFO') + '] [' + (l.component || 'app') + '] ' + (l.message || '')).join('\n');
}

function renderLogs() {
  const rtPre = document.getElementById('runtimeLogsPre');
  if (rtPre) {
    const rtText = formatRuntimeLogLines(state.data?.runtimeLogs || []);
    rtPre.textContent = rtText || t('暂无运行日志（开启 Debug 模式可捕获完整隧道子进程日志）');
    rtPre.scrollTop = rtPre.scrollHeight;
  }
  const events = (state.data?.recentEvents || []).slice().reverse();
  const okCount = events.filter(e => e.ok).length;
  const errCount = events.length - okCount;
  const tAll = document.getElementById('logTabAll');
  const tOk = document.getElementById('logTabOk');
  const tErr = document.getElementById('logTabErr');
  if (tAll) tAll.textContent = t('全部 ({0})', events.length);
  if (tOk) tOk.textContent = t('成功 ({0})', okCount);
  if (tErr) tErr.textContent = t('失败 ({0})', errCount);
  const q = (document.getElementById('logSearch').value || '').trim().toLowerCase();
  const filtered = events.filter(e => {
    if (state.logFilter === 'ok' && !e.ok) return false;
    if (state.logFilter === 'err' && e.ok) return false;
    if (q) {
      const hay = ((e.tool || '') + ' ' + (e.error || '')).toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  const tbody = document.getElementById('logsBody');
  if (!filtered.length) {
    tbody.innerHTML = '<tr><td colspan="4" class="empty">' + esc(t('暂无匹配的审计记录')) + '</td></tr>';
    return;
  }
  tbody.innerHTML = filtered.map(e =>
    '<tr>' +
      '<td class="mono tnum" style="color:var(--text-3);font-size:12px">' + esc(formatTime(e.time)) + '</td>' +
      '<td><span class="tag ' + (e.ok ? 'ok' : 'err') + '">' + (e.ok ? 'OK' : 'ERR') + '</span></td>' +
      '<td><div class="mono" style="font-size:12.5px">' + esc(e.tool || '-') + '</div>' +
        (e.error ? '<div style="font-size:12px;color:var(--err);margin-top:2px">' + esc(e.error) + '</div>' : '') +
      '</td>' +
      '<td class="mono tnum" style="text-align:right;color:var(--text-2);font-size:12.5px">' + esc(e.durationMs ?? 0) + ' ms</td>' +
    '</tr>'
  ).join('');
}

async function loadAll(showToast) {
  if (state.clientStopped) return;
  try {
    const data = await api('/api/ui/admin/state');
    if (!data) return;
    connectAdminPresence();
    connectTunnelSync();
    state.data = data;
    if (data.tunnel) applyTunnelSnapshot(data.tunnel, { skipRender: true });
    state.uptimeBase = Number(data.uptimeSeconds || 0);
    state.uptimeFetchedAt = Date.now();
    renderOverview();
    renderTunnel();
    renderPermissions();
    renderRoots();
    renderSkills();
    renderSettings();
    renderLogs();
    renderMasking();
    updateFileSharesFromState(data.fileShares);
    updateMcpNavBadge(data.upstreamMcp);
    loadMcpServers();
    if (data.slowReady === false && state.slowRetries < 3) {
      state.slowRetries++;
      clearTimeout(state.slowTimer);
      state.slowTimer = setTimeout(() => loadAll(false), 1200);
    } else if (data.slowReady) {
      state.slowRetries = 0;
    }
    if (showToast) toast('已刷新状态');
  } catch (err) {
    toast(err.message || '加载失败', true);
  }
}

async function togglePerm(key, val) {
  if (!state.data) return;
  const prev = !!state.data.permissions[key];
  state.data.permissions[key] = val;
  renderPermissions();
  renderOverview();
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ permissions: { [key]: val } })
    });
    toast(val ? '权限已开启' : '权限已关闭');
  } catch (err) {
    state.data.permissions[key] = prev;
    renderPermissions();
    renderOverview();
    toast(err.message || '更新失败', true);
  }
}

async function applyPreset(mode) {
  const next = permPresets[mode]?.flags;
  if (!next) return;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ permissions: next })
    });
    await loadAll(false);
    toast(t('已切换为「{0}」', t(permPresets[mode].label)));
  } catch (err) {
    toast(err.message || '切换失败', true);
  }
}

document.getElementById('addRootForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const input = document.getElementById('newRoot');
  const raw = input.value.trim();
  if (!raw || !state.data) return;
  const parts = raw.split(/[;\r\n]+/).map(s => s.trim()).filter(Boolean);
  if (!parts.length) return;
  const cur = state.data.allowedRoots || [];
  const createMissingDirs = !!document.getElementById('createRootDirCheck')?.checked;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: [...cur, ...parts], createMissingDirs })
    });
    input.value = '';
    await loadAll(false);
    toast(parts.length > 1 ? t('已添加 {0} 个授权目录', parts.length) : '已添加授权目录');
  } catch (err) {
    toast(err.message || '添加失败', true);
  }
});

function copyRoot(idx, btnEl) {
  const roots = state.data?.allowedRoots || [];
  if (idx >= 0 && idx < roots.length) copyText(roots[idx], '已复制路径', btnEl);
}

async function openRootInOS(idx) {
  const roots = state.data?.allowedRoots || [];
  if (idx < 0 || idx >= roots.length) return;
  try {
    await api('/api/ui/admin/open-path', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: roots[idx] })
    });
  } catch (err) {
    toast(err.message || '打开目录失败', true);
  }
}

async function createMissingRoot(idx) {
  const roots = state.data?.allowedRoots || [];
  if (idx < 0 || idx >= roots.length) return;
  try {
    await api('/api/ui/admin/mkdir', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: roots[idx] })
    });
    await loadAll(false);
    toast(t('已创建文件夹 {0}', roots[idx]));
  } catch (err) {
    toast(err.message || '创建失败', true);
  }
}

function openConfirm(title, desc, onConfirm, confirmLabel) {
  document.getElementById('modalTitle').textContent = t(title || '确认操作');
  document.getElementById('modalDesc').textContent = t(desc || '');
  const btn = document.getElementById('modalConfirmBtn');
  btn.textContent = t(confirmLabel || '确认');
  btn.onclick = async () => {
    closeModal();
    if (typeof onConfirm === 'function') await onConfirm();
  };
  document.getElementById('confirmModal').classList.add('open');
}

function confirmClearAllRoots() {
  const count = (state.data?.allowedRoots || []).length;
  if (!count) return;
  openConfirm(
    '清空所有授权目录？',
    t('将移除当前全部 {0} 个授权目录（不会删除磁盘文件）。清空后外部客户端将无法读写本地文件，直到您重新添加目录或点击「一键加入本机所有盘」。', count),
    clearAllRoots,
    '确认清空'
  );
}

const dirPicker = { path: '', parent: '', home: '', cwd: '', entries: [] };

async function openDirPicker() {
  document.getElementById('dirFilterInput').value = '';
  document.getElementById('dirNewFolderInput').value = '';
  document.getElementById('dirPickerModal').classList.add('open');
  await browseDir(dirPicker.path || '');
}

function closeDirPicker() {
  document.getElementById('dirPickerModal').classList.remove('open');
}

async function browseDir(targetPath) {
  const listEl = document.getElementById('dirPickerList');
  listEl.innerHTML = '<div class="empty" style="padding:24px"><span class="spin"></span> ' + esc(t('正在读取目录...')) + '</div>';
  try {
    const res = await api('/api/ui/admin/browse-dirs?path=' + encodeURIComponent(targetPath || ''));
    if (!res) return;
    dirPicker.path = res.path || '';
    dirPicker.parent = res.parent || '';
    dirPicker.home = res.home || '';
    dirPicker.cwd = res.cwd || '';
    dirPicker.entries = res.entries || [];
    document.getElementById('dirCurrentPath').textContent = dirPicker.path || t('本机全部磁盘');
    document.getElementById('dirUpBtn').disabled = !dirPicker.path;
    document.getElementById('dirHomeBtn').disabled = !dirPicker.home;
    document.getElementById('dirMkdirBtn').disabled = !dirPicker.path;
    document.getElementById('dirNewFolderInput').disabled = !dirPicker.path;
    document.getElementById('dirSelectCurBtn').disabled = !dirPicker.path;
    document.getElementById('dirFilterInput').value = '';
    renderDirPickerList();
  } catch (err) {
    listEl.innerHTML = '<div class="empty" style="padding:24px;color:var(--err)">' + esc(err.message || t('读取失败')) + '</div>';
  }
}

function renderDirPickerList() {
  const listEl = document.getElementById('dirPickerList');
  const q = (document.getElementById('dirFilterInput').value || '').trim().toLowerCase();
  const filtered = dirPicker.entries.filter(e => !q || String(e.name || '').toLowerCase().includes(q));
  if (!filtered.length) {
    listEl.innerHTML = '<div class="empty" style="padding:24px">' + esc(q ? t('没有匹配的文件夹') : t('该目录下没有子文件夹（可直接点击下方「授权当前目录」）')) + '</div>';
    return;
  }
  const allowedSet = new Set((state.data?.allowedRoots || []).map(x => String(x).toLowerCase()));
  listEl.innerHTML = filtered.map((e, idx) => {
    const isAdded = allowedSet.has(String(e.path).toLowerCase());
    const realIdx = dirPicker.entries.indexOf(e);
    return '<div class="dir-row" onclick="browseDir(dirPicker.entries[' + realIdx + '].path)">' +
      '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" style="flex:none;color:' + (e.kind === 'drive' ? 'var(--focus)' : 'var(--text-3)') + '"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>' +
      '<span class="dir-name mono">' + esc(e.name) + '</span>' +
      (isAdded ? '<span class="tag ok">' + esc(t('已授权')) + '</span>' : '') +
      '<button type="button" class="btn sm" onclick="event.stopPropagation();authorizePathDirectly(dirPicker.entries[' + realIdx + '].path)">' + esc(isAdded ? t('已加入') : t('+ 授权')) + '</button>' +
    '</div>';
  }).join('');
}

async function mkdirInPicker() {
  if (!dirPicker.path) { toast('请先进入一个磁盘或目录', true); return; }
  const inp = document.getElementById('dirNewFolderInput');
  const name = inp.value.trim();
  if (!name) { toast('请输入新文件夹名称', true); inp.focus(); return; }
  const sep = dirPicker.path.includes('\\') ? '\\' : '/';
  const full = dirPicker.path.endsWith(sep) ? (dirPicker.path + name) : (dirPicker.path + sep + name);
  try {
    const res = await api('/api/ui/admin/mkdir', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: full })
    });
    inp.value = '';
    toast(t('已新建文件夹 {0}', name));
    await browseDir(res.path || full);
  } catch (err) {
    toast(err.message || '新建失败', true);
  }
}

async function authorizePathDirectly(targetPath) {
  if (!targetPath || !state.data) return;
  const cur = state.data.allowedRoots || [];
  if (cur.some(x => x.toLowerCase() === targetPath.toLowerCase())) {
    toast('该目录已在白名单中');
    return;
  }
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: [...cur, targetPath] })
    });
    await loadAll(false);
    renderDirPickerList();
    toast(t('已授权 {0}', targetPath));
  } catch (err) {
    toast(err.message || '授权失败', true);
  }
}

async function selectPickedDir() {
  if (!dirPicker.path) return;
  await authorizePathDirectly(dirPicker.path);
  closeDirPicker();
}

document.getElementById('dirPickerModal').addEventListener('click', (e) => {
  if (e.target.id === 'dirPickerModal') closeDirPicker();
});

async function setPrimaryRoot(idx) {
  const cur = (state.data?.allowedRoots || []).slice();
  if (idx < 0 || idx >= cur.length) return;
  if (idx === 0) {
    renderRoots();
    toast('当前目录已是主工作目录');
    return;
  }
  const chosen = cur.splice(idx, 1)[0];
  cur.unshift(chosen);
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: cur })
    });
    await loadAll(false);
    toast('已设为主工作目录：' + chosen);
  } catch (err) {
    await loadAll(false);
    toast(err.message || '设置主工作目录失败', true);
  }
}

async function removeRoot(idx) {
  const cur = (state.data?.allowedRoots || []).slice();
  if (idx < 0 || idx >= cur.length) return;
  cur.splice(idx, 1);
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: cur })
    });
    await loadAll(false);
    toast('已移除授权目录');
  } catch (err) {
    toast(err.message || '移除失败', true);
  }
}

async function clearAllRoots() {
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: [] })
    });
    await loadAll(false);
    toast('已清空所有授权目录');
  } catch (err) {
    toast(err.message || '清空失败', true);
  }
}

async function addAllLocalDrives() {
  const cur = (state.data?.allowedRoots || []).slice();
  const drives = state.data?.localDrives || [];
  if (!drives.length) { toast('未检测到本机磁盘', true); return; }
  const next = [...cur, ...drives];
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: next })
    });
    await loadAll(false);
    toast('已加入本机所有磁盘');
  } catch (err) {
    toast(err.message || '添加失败', true);
  }
}

async function addSingleDrive(idx) {
  const drives = state.data?.localDrives || [];
  if (idx < 0 || idx >= drives.length) return;
  const cur = (state.data?.allowedRoots || []).slice();
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ allowedRoots: [...cur, drives[idx]] })
    });
    await loadAll(false);
    toast(t('已加入 {0}', drives[idx]));
  } catch (err) {
    toast(err.message || '添加失败', true);
  }
}

document.getElementById('secretKeyForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const input = document.getElementById('secretKeyInput');
  const val = input.value.trim();
  if (!val) { toast('请输入自定义连接鉴权密钥', true); return; }
  if (/\s/.test(val)) { toast('密钥不能包含空白字符', true); return; }
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ secretKey: val })
    });
    input.value = '';
    await loadAll(false);
    toast('已保存自定义连接鉴权密钥');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
});

async function rotateRandomSecret() {
  try {
    await api('/api/ui/admin/rotate-key', { method: 'POST' });
    await loadAll(false);
    toast('已随机生成新 Secret Key');
  } catch (err) {
    toast(err.message || '生成失败', true);
  }
}

document.getElementById('serverNameForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const val = document.getElementById('serverNameInput').value.trim();
  if (!val) return;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ serverName: val })
    });
    await loadAll(false);
    toast('已保存节点名称');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
});

async function toggleAutoOpen() {
  if (!state.data) return;
  const next = state.data.autoOpenBrowser === false;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ autoOpenBrowser: next })
    });
    await loadAll(false);
    toast(next ? '已开启启动自动打开浏览器' : '已关闭启动自动打开浏览器');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
}

async function toggleHideWindow() {
  if (!state.data) return;
  const next = !state.data.hideWindow;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ hideWindow: next })
    });
    await loadAll(false);
    toast(next ? '已隐藏运行窗口并保存设置' : '已显示运行窗口并保存设置');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
}

async function toggleHideTaskWindows() {
  if (!state.data) return;
  const next = state.data.hideTaskWindows === false;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ hideTaskWindows: next })
    });
    await loadAll(false);
    toast(next ? '已开启隐藏任务过程中的窗口' : '已关闭隐藏任务过程中的窗口');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
}

async function toggleDebugMode() {
  if (!state.data) return;
  const next = !state.data.debugMode;
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ debugMode: next })
    });
    await loadAll(false);
    toast(next ? '已开启 Debug 调试日志模式' : '已关闭 Debug 调试日志模式');
  } catch (err) {
    toast(err.message || '保存失败', true);
  }
}

function copyRuntimeLogs(btn) {
  const text = formatRuntimeLogLines(state.data?.runtimeLogs || []);
  if (!text) {
    toast('暂无可复制的运行日志', true);
    return;
  }
  copyText(text, '已复制脱敏运行日志', btn);
}

async function clearRuntimeLogs() {
  try {
    await api('/api/ui/admin/logs/clear', { method: 'POST' });
    await loadAll(false);
    toast('已清空运行日志');
  } catch (err) {
    toast(err.message || '清空失败', true);
  }
}

document.getElementById('portForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const port = Number(document.getElementById('portInput').value);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    toast('请输入 1 - 65535 之间的端口号', true);
    return;
  }
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ port })
    });
    await loadAll(false);
    const hint = document.getElementById('portRestartHint');
    if (hint) hint.style.display = '';
    toast(t('已保存监听端口 {0}（重启后生效）', port));
  } catch (err) {
    toast(err.message || '保存端口失败', true);
  }
});

document.getElementById('pinForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const input = document.getElementById('pinInput');
  const val = input.value.trim();
  try {
    await api('/api/ui/admin/config', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ controlPin: val })
    });
    input.value = '';
    await loadAll(false);
    toast(val ? '已更新 Control PIN' : '已清除 Control PIN');
  } catch (err) {
    toast(err.message || '更新失败', true);
  }
});

async function reloadCfg() {
  try {
    await api('/api/ui/admin/reload', { method: 'POST' });
    await loadAll(false);
    toast('配置已热重载');
  } catch (err) {
    toast(err.message || '重载失败', true);
  }
}

function toggleReveal() {
  state.revealed = !state.revealed;
  const eyeOpen = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M2 12s3-7 10-7 10 7 10 7-3 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>';
  const eyeOff = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9.88 9.88a3 3 0 1 0 4.24 4.24"/><path d="M10.73 5.08A10.43 10.43 0 0 1 12 5c7 0 10 7 10 7a13.16 13.16 0 0 1-1.67 2.68"/><path d="M6.61 6.61A13.526 13.526 0 0 0 2 12s3 7 10 7a9.74 9.74 0 0 0 5.39-1.61"/><line x1="2" x2="22" y1="2" y2="22"/></svg>';
  document.querySelectorAll('.reveal-eye-btn').forEach(btn => {
    btn.setAttribute('aria-pressed', state.revealed ? 'true' : 'false');
    btn.title = state.revealed ? t('隐藏密钥') : t('显示密钥');
    btn.innerHTML = state.revealed ? eyeOff : eyeOpen;
  });
  renderOverview();
  renderSettings();
}

function copyText(text, okMsg, btnEl) {
  if (!text) return;
  const done = () => {
    toast(okMsg || '已复制');
    if (btnEl && btnEl.tagName === 'BUTTON') {
      if (!btnEl.dataset.origText) btnEl.dataset.origText = btnEl.textContent;
      btnEl.classList.add('copied');
      btnEl.textContent = t('✓ 已复制');
      clearTimeout(btnEl._copyTimer);
      btnEl._copyTimer = setTimeout(() => {
        btnEl.classList.remove('copied');
        btnEl.textContent = btnEl.dataset.origText || btnEl.textContent;
      }, 1500);
    }
  };
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(done).catch(() => toast('复制失败，请手动选择', true));
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  const ok = document.execCommand && document.execCommand('copy');
  document.body.removeChild(ta);
  if (ok) done();
  else toast('复制失败，请手动选择', true);
}

function copyMcpUrl(btnEl) {
  if (!state.data?.mcpUrl) return;
  copyText(state.data.mcpUrl, '已复制完整 MCP 连接地址', btnEl);
}

function copySnippet(btnEl) {
  const prev = state.revealed;
  state.revealed = true;
  const code = buildSnippet(state.snippet);
  state.revealed = prev;
  copyText(code, '已复制配置代码（含完整密钥）', btnEl);
}

function openSecretModal() {
  const inp = document.getElementById('modalSecretInput');
  if (inp) inp.value = '';
  document.getElementById('secretModal').classList.add('open');
  setTimeout(() => inp?.focus(), 40);
}

function closeSecretModal() {
  document.getElementById('secretModal').classList.remove('open');
}

async function submitSecretModal(randomMode) {
  const inp = document.getElementById('modalSecretInput');
  const val = (inp?.value || '').trim();
  if (!randomMode) {
    if (!val) { toast('请输入自定义密钥，或点击「随机生成」', true); return; }
    if (/\s/.test(val)) { toast('密钥不能包含空白字符', true); return; }
  }
  closeSecretModal();
  try {
    if (randomMode) {
      await api('/api/ui/admin/rotate-key', { method: 'POST' });
      toast('已随机生成新 Secret Key');
    } else {
      await api('/api/ui/admin/rotate-key', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ secretKey: val })
      });
      toast('已保存自定义连接鉴权密钥');
    }
    await loadAll(false);
  } catch (err) {
    toast(err.message || '更新密钥失败', true);
  }
}

document.getElementById('secretModal').addEventListener('click', (e) => {
  if (e.target.id === 'secretModal') closeSecretModal();
});
document.getElementById('modalSecretInput').addEventListener('keydown', (e) => {
  if (e.key === 'Enter') { e.preventDefault(); submitSecretModal(false); }
});
document.getElementById('dirNewFolderInput').addEventListener('keydown', (e) => {
  if (e.key === 'Enter') { e.preventDefault(); mkdirInPicker(); }
});

function closeModal() {
  document.getElementById('confirmModal').classList.remove('open');
  closeSecretModal();
  closeDirPicker();
  closeMcpModal();
  closeMcpImportModal();
  closeMcpDiscoverModal();
  closeSkillPreviewModal();
}

/* ===== File Transfer & Temporary Share Links ===== */
const fileState = { loaded: false, path: '', parent: '', entries: [], shares: [] };

function formatBytes(n) {
  const v = Number(n || 0);
  if (v < 1024) return v + ' B';
  if (v < 1048576) return (v / 1024).toFixed(1) + ' KB';
  if (v < 1073741824) return (v / 1048576).toFixed(1) + ' MB';
  return (v / 1073741824).toFixed(2) + ' GB';
}

function updateFileSharesFromState(shares) {
  fileState.shares = Array.isArray(shares) ? shares : [];
  const badge = document.getElementById('navFilesCount');
  if (badge) badge.textContent = String(fileState.shares.length);
  renderFileShares();
}

async function loadFileDir(targetPath) {
  const listEl = document.getElementById('fileBrowserList');
  if (listEl) listEl.innerHTML = '<div class="empty" style="padding:20px"><span class="spin"></span> ' + esc(t('正在加载目录...')) + '</div>';
  try {
    const res = await api('/api/ui/admin/files/list?path=' + encodeURIComponent(targetPath || ''));
    if (!res) return;
    fileState.loaded = true;
    fileState.path = res.path || '';
    fileState.parent = res.parent || '';
    fileState.entries = Array.isArray(res.entries) ? res.entries : [];
    document.getElementById('fileCurrentPath').textContent = fileState.path || t('已授权根目录');
    document.getElementById('fileUpBtn').disabled = !fileState.path;
    const dz = document.getElementById('fileDropzone');
    const dzTitle = document.getElementById('fileDropzoneTitle');
    const dzDesc = document.getElementById('fileDropzoneDesc');
    if (fileState.path) {
      document.getElementById('fileUploadTargetLabel').textContent = t('目标目录：{0}', fileState.path);
      if (dz) dz.classList.remove('disabled');
      if (dzTitle) dzTitle.textContent = t('点击选择文件，或将文件拖拽到此处上传');
      if (dzDesc) dzDesc.textContent = t('文件将保存到上方当前目录（单次最大 256 MB，需开启文件写入权限）');
    } else {
      document.getElementById('fileUploadTargetLabel').textContent = t('请先在上方进入目标目录');
      if (dz) dz.classList.add('disabled');
      if (dzTitle) dzTitle.textContent = t('请先在上方点击进入目标文件夹');
      if (dzDesc) dzDesc.textContent = t('进入具体目录后即可点击或拖拽上传（单次最大 256 MB，需开启文件写入权限）');
    }
    const filterEl = document.getElementById('fileFilterInput');
    if (filterEl) filterEl.value = '';
    renderFileEntries();
  } catch (err) {
    if (listEl) listEl.innerHTML = '<div class="empty" style="padding:20px;color:var(--err)">' + esc(err.message || t('读取失败')) + '</div>';
  }
}

function renderFileEntries() {
  const listEl = document.getElementById('fileBrowserList');
  if (!listEl) return;
  const q = (document.getElementById('fileFilterInput')?.value || '').trim().toLowerCase();
  const rows = fileState.entries.map((e, idx) => ({ e, idx })).filter(({ e }) => !q || String(e.name || '').toLowerCase().includes(q));
  if (!rows.length) {
    listEl.innerHTML = '<div class="empty" style="padding:20px">' + esc(q ? t('没有匹配的文件') : t('当前目录为空')) + '</div>';
    return;
  }
  listEl.innerHTML = rows.map(({ e, idx }) => {
    if (e.isDir) {
      return '<div class="file-row" style="cursor:pointer" onclick="openFileDirByIdx(' + idx + ')">' +
        '<div class="file-main">' +
          '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" style="flex:none;color:var(--focus)"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>' +
          '<span class="file-name mono">' + esc(e.name) + '</span>' +
        '</div>' +
        '<span class="file-meta">' + esc(t('目录 →')) + '</span>' +
      '</div>';
    }
    return '<div class="file-row">' +
      '<div class="file-main">' +
        '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" style="flex:none;color:var(--text-3)"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6"/></svg>' +
        '<span class="file-name mono" title="' + esc(e.path) + '">' + esc(e.name) + '</span>' +
      '</div>' +
      '<span class="file-meta mono tnum">' + formatBytes(e.size) + '</span>' +
      '<div class="btn-group" style="flex:none">' +
        '<button type="button" class="btn sm" onclick="downloadFileByIdx(' + idx + ')">' + esc(t('下载')) + '</button>' +
        '<button type="button" class="btn sm primary" onclick="shareFileByIdx(' + idx + ', this)">' + esc(t('生成链接')) + '</button>' +
      '</div>' +
    '</div>';
  }).join('');
}

function openFileDirByIdx(idx) {
  const e = fileState.entries[idx];
  if (e && e.isDir) loadFileDir(e.path);
}

function downloadFileByIdx(idx) {
  const e = fileState.entries[idx];
  if (!e || e.isDir) return;
  window.open('/api/ui/admin/files/download?path=' + encodeURIComponent(e.path), '_blank');
}

async function shareFileByIdx(idx, btnEl) {
  const e = fileState.entries[idx];
  if (!e || e.isDir) return;
  const ttl = Number(document.getElementById('fileShareTtl')?.value || 30);
  try {
    const res = await api('/api/ui/admin/files/share', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: e.path, ttlMinutes: ttl, maxDownloads: 0 })
    });
    if (res && res.shares) updateFileSharesFromState(res.shares);
    const url = res?.share?.url || '';
    if (url) copyText(url, '已生成并复制临时下载链接', btnEl);
    else toast('已生成临时下载链接');
  } catch (err) {
    toast(err.message || '生成链接失败', true);
  }
}

async function loadFileShares() {
  try {
    const res = await api('/api/ui/admin/files/shares');
    if (res) updateFileSharesFromState(res.shares || []);
  } catch (_) {}
}

function renderFileShares() {
  const el = document.getElementById('fileSharesList');
  const lbl = document.getElementById('fileSharesCountLabel');
  const list = fileState.shares || [];
  if (lbl) lbl.textContent = t('{0} 个有效链接', list.length);
  if (!el) return;
  if (!list.length) {
    el.innerHTML = '<div class="empty" style="padding:20px">' + esc(t('暂无有效临时下载链接。在上方文件列表中点击「生成链接」创建。')) + '</div>';
    return;
  }
  el.innerHTML = list.map((s, idx) =>
    '<div class="row">' +
      '<div style="min-width:0;flex:1">' +
        '<div class="row-title">' +
          '<span class="mono">' + esc(s.fileName) + '</span>' +
          '<span class="tag tnum">' + formatBytes(s.size) + '</span>' +
          '<span class="tag tnum">' + esc(t('已下载 {0}', (s.downloads || 0) + (s.maxDownloads ? ('/' + s.maxDownloads) : ''))) + '</span>' +
        '</div>' +
        '<div class="row-desc mono" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="' + esc(s.url) + '">' + esc(s.url) + '</div>' +
        '<div style="font-size:11.5px;color:var(--text-3);margin-top:2px">' + esc(t('到期：{0}', formatExpiry(s.expiresAt))) + '</div>' +
      '</div>' +
      '<div class="btn-group" style="flex:none">' +
        '<button type="button" class="btn sm primary" onclick="copyShareUrlByIdx(' + idx + ', this)">' + esc(t('复制链接')) + '</button>' +
        '<a class="btn sm" href="' + esc(s.url) + '" target="_blank" rel="noopener">' + esc(t('下载')) + '</a>' +
        '<button type="button" class="btn sm danger" onclick="revokeFileShareByIdx(' + idx + ')">' + esc(t('撤销')) + '</button>' +
      '</div>' +
    '</div>'
  ).join('');
}

function copyShareUrlByIdx(idx, btnEl) {
  const s = fileState.shares[idx];
  if (s && s.url) copyText(s.url, '已复制临时下载链接', btnEl);
}

async function revokeFileShareByIdx(idx) {
  const s = fileState.shares[idx];
  if (!s) return;
  try {
    const res = await api('/api/ui/admin/files/revoke', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ token: s.token })
    });
    if (res && res.shares) updateFileSharesFromState(res.shares);
    toast('已撤销分享链接');
  } catch (err) {
    toast(err.message || '撤销失败', true);
  }
}

async function handleFileUploadSelection(fileList) {
  if (!fileList || !fileList.length) return;
  const targetDir = fileState.path || '';
  if (!targetDir) { toast('请先在上方点击进入一个目标文件夹', true); return; }
  const statusEl = document.getElementById('fileUploadStatus');
  if (statusEl) {
    statusEl.style.display = '';
    statusEl.innerHTML = '<span class="spin"></span> ' + esc(t('正在上传 {0} 个文件至', fileList.length)) + ' <span class="mono">' + esc(targetDir) + '</span>...';
  }
  const fd = new FormData();
  fd.append('dir', targetDir);
  for (let i = 0; i < fileList.length; i++) fd.append('file', fileList[i]);
  try {
    const res = await api('/api/ui/admin/files/upload', { method: 'POST', body: fd });
    const n = (res?.uploaded || []).length;
    if (statusEl) statusEl.textContent = t('上传成功：{0} 个文件已保存至 {1}', n, res?.dir || targetDir);
    toast(t('成功上传 {0} 个文件', n));
    document.getElementById('fileUploadInput').value = '';
    loadFileDir(res?.dir || targetDir);
  } catch (err) {
    if (statusEl) statusEl.textContent = t('上传失败：{0}', err.message || t('未知错误'));
    toast(err.message || '上传失败', true);
  }
}

(function initFileDropzone() {
  const dz = document.getElementById('fileDropzone');
  if (!dz) return;
  ['dragenter', 'dragover'].forEach(ev => dz.addEventListener(ev, e => {
    e.preventDefault();
    if (fileState.path) dz.classList.add('dragover');
  }));
  ['dragleave', 'drop'].forEach(ev => dz.addEventListener(ev, e => { e.preventDefault(); dz.classList.remove('dragover'); }));
  dz.addEventListener('drop', e => {
    if (!fileState.path) { toast('请先在上方点击进入一个目标文件夹', true); return; }
    const files = e.dataTransfer?.files;
    if (files && files.length) handleFileUploadSelection(files);
  });
})();

/* ===== External Local MCP Management ===== */
const mcpState = { servers: [], expanded: {}, errExpanded: {}, toolQuery: {}, discovered: [], filter: 'all', pollTimer: null };

function updateMcpNavBadge(summary) {
  const el = document.getElementById('navMcpCount');
  if (!el || !summary) return;
  const total = Number(summary.total || 0);
  const conn = Number(summary.connected || 0);
  el.textContent = total > 0 ? (conn + '/' + total) : '0';
}

function scheduleMcpPoll() {
  if (mcpState.pollTimer) { clearTimeout(mcpState.pollTimer); mcpState.pollTimer = null; }
  const hasConnecting = (mcpState.servers || []).some(s => s.status === 'connecting');
  const hasOffline = (mcpState.servers || []).some(s => s.status === 'offline');
  if (hasConnecting) {
    mcpState.pollTimer = setTimeout(loadMcpServers, 1200);
  } else if (hasOffline) {
    mcpState.pollTimer = setTimeout(loadMcpServers, 5000);
  }
}

async function loadMcpServers() {
  try {
    const res = await api('/api/ui/admin/mcp');
    if (!res) return;
    mcpState.servers = Array.isArray(res.servers) ? res.servers : [];
    const pathEl = document.getElementById('mcpConfigPathLabel');
    if (pathEl && res.configPath) pathEl.textContent = res.configPath;
    updateMcpNavBadge(res.summary);
    renderMcpServers();
    scheduleMcpPoll();
  } catch (_) {}
}

function setMcpFilter(st) {
  mcpState.filter = st || 'all';
  document.querySelectorAll('#mcpStatusTabs .tab').forEach(t => t.classList.toggle('active', t.dataset.st === mcpState.filter));
  renderMcpServers();
}

function renderMcpServers() {
  const el = document.getElementById('mcpServerList');
  if (!el) return;
  const list = mcpState.servers || [];
  const toolbar = document.getElementById('mcpToolbar');
  if (toolbar) toolbar.style.display = list.length ? '' : 'none';

  const connCnt = list.filter(s => s.status === 'connected').length;
  const offlineCnt = list.filter(s => s.status === 'offline').length;
  const errCnt = list.filter(s => s.status === 'error').length;
  const offCnt = list.filter(s => s.status === 'disabled').length;
  const exposedTools = list.reduce((acc, s) => acc + (s.status === 'connected' ? Number(s.enabledToolCount || 0) : 0), 0);
  const mTot = document.getElementById('mcpMetricTotal');
  const mConn = document.getElementById('mcpMetricConn');
  const mTools = document.getElementById('mcpMetricTools');
  const mErr = document.getElementById('mcpMetricErr');
  if (mTot) mTot.textContent = String(list.length);
  if (mConn) mConn.textContent = String(connCnt);
  if (mTools) mTools.textContent = String(exposedTools);
  if (mErr) {
    mErr.textContent = String(errCnt);
    mErr.style.color = errCnt > 0 ? 'var(--err)' : '';
  }
  const tAll = document.getElementById('mcpTabAll');
  const tConn = document.getElementById('mcpTabConn');
  const tOffline = document.getElementById('mcpTabOffline');
  const tErr = document.getElementById('mcpTabErr');
  const tOff = document.getElementById('mcpTabOff');
  if (tAll) tAll.textContent = t('全部 ({0})', list.length);
  if (tConn) tConn.textContent = t('已连接 ({0})', connCnt);
  if (tOffline) {
    tOffline.textContent = t('待启动 ({0})', offlineCnt);
    tOffline.style.display = offlineCnt > 0 || mcpState.filter === 'offline' ? '' : 'none';
  }
  if (tErr) tErr.textContent = t('异常 ({0})', errCnt);
  if (tOff) tOff.textContent = t('已停用 ({0})', offCnt);
  const disErrBtn = document.getElementById('mcpDisableErrBtn');
  if (disErrBtn) disErrBtn.style.display = errCnt > 0 ? '' : 'none';
  const disAllBtn = document.getElementById('mcpDisableAllBtn');
  if (disAllBtn) disAllBtn.style.display = (list.length - offCnt) > 0 ? '' : 'none';

  if (!list.length) {
    mcpState.filteredNames = [];
    el.innerHTML = '<div class="empty">' + esc(t('尚未挂载外部 MCP 服务。可点击右上角「+ 添加 MCP」、「粘贴 JSON 导入」或「扫描本机客户端」一键接入。')) + '</div>';
    return;
  }

  const q = (document.getElementById('mcpSearch')?.value || '').trim().toLowerCase();
  const rows = list.map((item, idx) => ({ item, idx })).filter(({ item }) => {
    if (mcpState.filter !== 'all' && item.status !== mcpState.filter) return false;
    if (q) {
      const cfg = item.config || {};
      const hay = ((cfg.name || '') + ' ' + (cfg.command || '') + ' ' + (cfg.url || '') + ' ' + (cfg.args || []).join(' ')).toLowerCase();
      if (!hay.includes(q)) return false;
    }
    return true;
  });
  mcpState.filteredNames = rows.map(({ item }) => item.config?.name).filter(Boolean);

  if (!rows.length) {
    el.innerHTML = '<div class="empty" style="padding:20px">' + esc(t('当前筛选条件下暂无 MCP 服务')) + '</div>';
    return;
  }

  el.innerHTML = rows.map(({ item, idx }) => {
    const cfg = item.config || {};
    const name = cfg.name || '';
    const st = item.status || 'disabled';
    const stLabel = st === 'connected' ? t('已连接') : st === 'connecting' ? t('连接中...') : st === 'offline' ? t('待启动') : st === 'error' ? t('异常') : t('已停用');
    const stClass = st === 'connected' ? 'ok' : st === 'error' ? 'err' : st === 'connecting' ? 'warn' : '';
    const target = cfg.transport === 'stdio'
      ? (cfg.command + (cfg.args && cfg.args.length ? ' ' + cfg.args.join(' ') : ''))
      : (cfg.url || '');
    const tools = Array.isArray(item.tools) ? item.tools : [];
    const isExp = !!mcpState.expanded[name];
    const isErrExp = !!mcpState.errExpanded[name];

    let toolsHtml = '';
    if (isExp && tools.length > 0) {
      const tq = (mcpState.toolQuery[name] || '').trim().toLowerCase();
      const filteredTools = tools.map((tool, tIdx) => ({ tool, tIdx })).filter(({ tool }) =>
        !tq || String(tool.prefixedName || '').toLowerCase().includes(tq) || String(tool.description || '').toLowerCase().includes(tq)
      );
      toolsHtml = '<div style="margin-top:10px;padding:10px 12px;border:1px solid var(--border);border-radius:var(--radius-sm);background:var(--bg)">' +
        '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:8px">' +
          '<input id="mcpToolSearch_' + idx + '" class="input" type="text" value="' + esc(mcpState.toolQuery[name] || '') + '" placeholder="' + esc(t('筛选工具名或描述...')) + '" oninput="setMcpToolQuery(' + idx + ',this.value)" style="height:28px;max-width:240px;font-size:12px" />' +
          '<div class="btn-group">' +
            '<button type="button" class="btn sm" style="height:26px;font-size:11.5px" onclick="setAllMcpTools(' + idx + ',true)">' + esc(t('全选')) + '</button>' +
            '<button type="button" class="btn sm" style="height:26px;font-size:11.5px" onclick="setAllMcpTools(' + idx + ',false)">' + esc(t('全不选')) + '</button>' +
          '</div>' +
        '</div>' +
        (filteredTools.length ? filteredTools.map(({ tool, tIdx }) =>
          '<label style="display:flex;align-items:flex-start;gap:8px;padding:5px 0;border-bottom:1px solid var(--border);cursor:pointer">' +
            '<input type="checkbox" ' + (tool.enabled ? 'checked' : '') + ' onchange="toggleMcpTool(' + idx + ',' + tIdx + ',this.checked)" style="margin-top:3px" />' +
            '<div style="min-width:0">' +
              '<div class="mono" style="font-size:12.5px">' + esc(tool.prefixedName) + '</div>' +
              (tool.description ? '<div style="font-size:12px;color:var(--text-3)">' + esc(tool.description) + '</div>' : '') +
            '</div>' +
          '</label>'
        ).join('') : '<div class="empty" style="padding:12px">' + esc(t('无匹配工具')) + '</div>') +
      '</div>';
    }

    const auth = item.auth || null;
    let authBadgeHtml = '';
    if (auth && auth.label) {
      const aSt = auth.status || '';
      const aCls = (aSt === 'oauth_authorized' || aSt === 'header_configured') ? 'ok'
        : aSt === 'claude_oauth_active' ? 'rec'
        : (aSt === 'claude_oauth_expired' || aSt === 'anonymous_limited' || aSt === 'oauth_expired') ? 'warn'
        : aSt === 'oauth_required' ? 'err' : '';
      authBadgeHtml = '<span class="tag ' + aCls + '" title="' + esc(auth.detail || '') + '">' + esc(auth.label) + '</span>';
    }

    let authNoticeHtml = '';
    if (st === 'connected' && auth && (auth.status === 'claude_oauth_expired' || auth.status === 'anonymous_limited' || auth.status === 'oauth_expired') && auth.detail) {
      authNoticeHtml = '<div style="margin-top:8px;padding:7px 10px;border-radius:var(--radius-sm);border:1px solid var(--warn-border, rgba(217,119,6,0.35));background:var(--warn-bg, rgba(245,158,11,0.08));color:var(--text-2);font-size:12px;display:flex;align-items:center;justify-content:space-between;gap:10px">' +
        '<span style="flex:1;min-width:0;line-height:1.45">' + esc(auth.detail) + '</span>' +
        '<button type="button" class="btn sm primary" style="height:24px;padding:0 10px;font-size:11.5px;flex:none" onclick="startMcpOAuth(' + idx + ')">' + esc(t('立即 OAuth 授权')) + '</button>' +
      '</div>';
    }

    const fullErr = (item.lastError || '') + (item.stderrTail && !String(item.lastError || '').includes(item.stderrTail) ? ('\n' + item.stderrTail) : '');
    let errHtml = '';
    if (st === 'offline') {
      errHtml = '<div style="margin-top:8px;padding:6px 10px;border-radius:var(--radius-sm);border:1px solid var(--border);background:var(--bg);color:var(--text-3);font-size:12px">' +
        esc(t('目标端口未监听，宿主应用启动后将自动连接')) +
      '</div>';
    } else if (st === 'disabled' && fullErr.trim()) {
      const firstLine = fullErr.trim().split(/\r?\n/)[0];
      errHtml = '<div style="margin-top:8px;padding:6px 10px;border-radius:var(--radius-sm);border:1px dashed var(--border);background:var(--bg);color:var(--text-2);font-size:12px;display:flex;align-items:center;justify-content:space-between;gap:8px">' +
        '<span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1;min-width:0">' + esc(firstLine) + '</span>' +
        '<div class="btn-group" style="flex:none">' +
          ((auth && auth.supportsOAuth) ? '<button type="button" class="btn sm primary" style="height:22px;padding:0 8px;font-size:11px" onclick="startMcpOAuth(' + idx + ')">' + esc(t('OAuth 授权')) + '</button>' : '') +
          '<button type="button" class="btn sm" style="height:22px;padding:0 8px;font-size:11px" onclick="openMcpModal(' + idx + ')">' + esc(t('配置凭据')) + '</button>' +
        '</div>' +
      '</div>';
    } else if (st === 'error' && fullErr.trim()) {
      const firstLine = fullErr.trim().split(/\r?\n/)[0];
      const isCmdMissing = /not found|executable|找不到|no such file/i.test(fullErr);
      errHtml = '<div style="margin-top:8px;padding:7px 10px;border-radius:var(--radius-sm);border:1px solid var(--err-border);background:var(--err-bg);color:var(--err);font-size:12px">' +
        '<div style="display:flex;align-items:center;justify-content:space-between;gap:8px">' +
          '<span class="mono" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;flex:1;min-width:0">' + esc(firstLine) + '</span>' +
          '<div class="btn-group" style="flex:none">' +
            ((auth && auth.supportsOAuth) ? '<button type="button" class="btn sm primary" style="height:22px;padding:0 8px;font-size:11px" onclick="startMcpOAuth(' + idx + ')">' + esc(t('OAuth 授权')) + '</button>' : '') +
            (isCmdMissing ? '<button type="button" class="btn sm" style="height:22px;padding:0 8px;font-size:11px" onclick="openMcpModal(' + idx + ')">' + esc(t('修改命令')) + '</button>' : '') +
            '<button type="button" class="btn sm" style="height:22px;padding:0 8px;font-size:11px" onclick="toggleMcpErr(' + idx + ')">' + esc(isErrExp ? t('收起') : t('详情')) + '</button>' +
          '</div>' +
        '</div>' +
        (isErrExp ? '<pre class="mono" style="margin:6px 0 0;white-space:pre-wrap;word-break:break-all;max-height:160px;overflow:auto">' + esc(fullErr.trim()) + '</pre>' : '') +
      '</div>';
    }

    let oauthActionHtml = '';
    if (auth && auth.supportsOAuth) {
      if (auth.status === 'oauth_authorized') {
        oauthActionHtml =
          '<button type="button" class="btn sm" onclick="startMcpOAuth(' + idx + ')">' + esc(t('重新授权')) + '</button>' +
          '<button type="button" class="btn sm danger" onclick="disconnectMcpOAuth(' + idx + ')">' + esc(t('断开授权')) + '</button>';
      } else {
        const isUrgent = auth.status === 'claude_oauth_expired' || auth.status === 'anonymous_limited' || auth.status === 'oauth_required' || auth.status === 'oauth_expired';
        oauthActionHtml = '<button type="button" class="btn sm' + (isUrgent ? ' primary' : '') + '" onclick="startMcpOAuth(' + idx + ')">' + esc(t('OAuth 授权')) + '</button>';
      }
    }

    return '<div class="mcp-card st-' + esc(st) + '">' +
      '<div class="row" style="padding:0;border:0">' +
        '<div style="min-width:0;flex:1">' +
          '<div class="row-title">' +
            '<span>' + esc(name) + '</span>' +
            '<span class="tag mono">' + esc(cfg.transport || 'stdio') + '</span>' +
            '<span class="tag ' + stClass + '">' + esc(stLabel) + '</span>' +
            (st === 'connected' ? '<span class="tag tnum">' + esc(t('{0}/{1} 工具', item.enabledToolCount || 0, item.toolCount || 0)) + '</span>' : '') +
            authBadgeHtml +
          '</div>' +
          '<div class="row-desc mono" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap" title="' + esc(target) + '">' + esc(target) + '</div>' +
        '</div>' +
        '<div class="btn-group" style="flex:none">' +
          oauthActionHtml +
          (tools.length > 0 ? '<button type="button" class="btn sm" onclick="toggleMcpExpand(' + idx + ')">' + esc(isExp ? t('收起工具') : t('工具 ({0})', tools.length)) + '</button>' : '') +
          '<button type="button" class="btn sm" onclick="reconnectMcpByIdx(' + idx + ')">' + esc(t('重连')) + '</button>' +
          '<button type="button" class="btn sm" onclick="openMcpModal(' + idx + ')">' + esc(t('编辑')) + '</button>' +
          '<button type="button" class="btn sm danger" onclick="confirmDeleteMcp(' + idx + ')">' + esc(t('删除')) + '</button>' +
          '<button type="button" class="switch" role="switch" aria-checked="' + (cfg.enabled ? 'true' : 'false') + '" onclick="toggleMcpServer(' + idx + ')"></button>' +
        '</div>' +
      '</div>' +
      authNoticeHtml +
      errHtml +
      toolsHtml +
    '</div>';
  }).join('');
}

let mcpOAuthWatchTimer = null;

window.addEventListener('message', ev => {
  const data = ev && ev.data;
  if (!data || data.type !== 'lmcp_mcp_oauth_done') return;
  if (mcpOAuthWatchTimer) { clearInterval(mcpOAuthWatchTimer); mcpOAuthWatchTimer = null; }
  loadMcpServers();
  if (data.ok) {
    toast(t('已完成 {0} 的 OAuth 授权并自动重连', data.server || 'MCP'));
  } else if (data.error) {
    toast(t('OAuth 授权失败：{0}', data.error), true);
  }
});

function watchMcpOAuthCompletion(serverName, prevUpdatedAt, popup) {
  if (mcpOAuthWatchTimer) { clearInterval(mcpOAuthWatchTimer); mcpOAuthWatchTimer = null; }
  let ticks = 0;
  mcpOAuthWatchTimer = setInterval(async () => {
    ticks++;
    if (ticks > 90) {
      clearInterval(mcpOAuthWatchTimer);
      mcpOAuthWatchTimer = null;
      return;
    }
    try {
      const res = await api('/api/ui/admin/mcp');
      if (!res || !Array.isArray(res.servers)) return;
      mcpState.servers = res.servers;
      updateMcpNavBadge(res.summary);
      renderMcpServers();
      const hit = res.servers.find(s => s.config && s.config.name === serverName);
      const curAuth = hit && hit.auth;
      if (curAuth && curAuth.status === 'oauth_authorized' && curAuth.authorizedAt && curAuth.authorizedAt !== prevUpdatedAt) {
        clearInterval(mcpOAuthWatchTimer);
        mcpOAuthWatchTimer = null;
        toast(t('已完成 {0} 的 OAuth 授权并自动重连（加载 {1} 个工具）', serverName, hit.toolCount || 0));
        return;
      }
      if (popup && popup.closed && ticks > 2) {
        clearInterval(mcpOAuthWatchTimer);
        mcpOAuthWatchTimer = null;
      }
    } catch (_) {}
  }, 1500);
}

async function startMcpOAuth(idx, manualClientId) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  const prevUpdatedAt = (item.auth && item.auth.authorizedAt) || '';

  let popup = null;
  if (!manualClientId) {
    popup = window.open('about:blank', 'lmcp_mcp_oauth', 'width=620,height=740,menubar=no,toolbar=no,location=yes');
    if (popup && popup.document) {
      try {
        popup.document.write('<!doctype html><meta charset="utf-8"><title>OAuth 2.1 授权准备中...</title><body style="font-family:system-ui,-apple-system,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0;background:#0f172a;color:#e2e8f0"><div style="text-align:center"><div style="font-size:16px;font-weight:600;margin-bottom:8px">正在连接授权服务器 (' + esc(name) + ')...</div><div style="font-size:13px;color:#94a3b8">正在自动发现 OAuth 2.1 端点并注册本机 PKCE 安全回调，请稍候</div></div></body>');
        popup.document.close();
      } catch (_) {}
    }
  }

  try {
    const res = await api('/api/ui/admin/mcp/oauth/start', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name, clientId: manualClientId || '' })
    });
    if (!res || !res.ok || !res.authUrl) {
      if (popup && !popup.closed) popup.close();
      toast((res && res.error) || '发起 OAuth 授权失败', true);
      return;
    }
    if (popup && !popup.closed) {
      popup.location.href = res.authUrl;
    } else {
      popup = window.open(res.authUrl, '_blank');
    }
    toast(t('已在浏览器打开 {0} 授权页面，登录完成后将自动回调并重连', name));
    watchMcpOAuthCompletion(name, prevUpdatedAt, popup);
  } catch (err) {
    if (popup && !popup.closed) popup.close();
    const msg = (err && err.message) || '发起 OAuth 授权失败';
    if (!manualClientId && /Client ID/i.test(msg)) {
      const cid = window.prompt(msg + '\n\n请输入该平台分配的 OAuth Client ID：', '');
      if (cid && cid.trim()) {
        return startMcpOAuth(idx, cid.trim());
      }
      return;
    }
    toast(msg, true);
  }
}

async function disconnectMcpOAuth(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  try {
    const res = await api('/api/ui/admin/mcp/oauth/disconnect', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name })
    });
    if (res && Array.isArray(res.servers)) {
      mcpState.servers = res.servers;
      updateMcpNavBadge(res.summary);
      renderMcpServers();
    } else {
      await loadMcpServers();
    }
    toast(t('已断开 {0} 的本机 OAuth 授权', name));
  } catch (err) {
    toast(err.message || '断开授权失败', true);
  }
}

function toggleMcpErr(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  mcpState.errExpanded[name] = !mcpState.errExpanded[name];
  renderMcpServers();
}

function setMcpToolQuery(idx, val) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  mcpState.toolQuery[item.config.name] = val || '';
  renderMcpServers();
  const el = document.getElementById('mcpToolSearch_' + idx);
  if (el) {
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }
}

async function setAllMcpTools(idx, enableAll) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const tools = Array.isArray(item.tools) ? item.tools : [];
  const disabledTools = enableAll ? [] : tools.map(t => t.name);
  try {
    await api('/api/ui/admin/mcp/toggle', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: item.config.name, disabledTools })
    });
    await loadMcpServers();
    toast(enableAll ? t('已全选 {0} 的工具', item.config.name) : t('已取消勾选 {0} 的全部工具', item.config.name));
  } catch (err) {
    toast(err.message || '批量更新工具失败', true);
  }
}

async function batchToggleMcpNames(names, enabled, msg) {
  if (!names || !names.length) { toast('当前列表没有可操作的 MCP 服务'); return; }
  const set = new Set(names);
  (mcpState.servers || []).forEach(s => {
    if (s.config && set.has(s.config.name)) {
      s.config.enabled = enabled;
      s.status = enabled ? 'connecting' : 'disabled';
      if (!enabled) { s.lastError = ''; s.tools = []; s.toolCount = 0; s.enabledToolCount = 0; }
    }
  });
  renderMcpServers();
  try {
    const res = await api('/api/ui/admin/mcp/batch-toggle', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ names, enabled })
    });
    if (res && Array.isArray(res.servers)) {
      mcpState.servers = res.servers;
      updateMcpNavBadge(res.summary);
      renderMcpServers();
      scheduleMcpPoll();
    }
    if (msg) toast(msg);
  } catch (err) {
    toast(err.message || '批量操作失败', true);
    loadMcpServers();
  }
}

function batchToggleMcp(enabled) {
  const names = mcpState.filteredNames || [];
  batchToggleMcpNames(names, enabled, enabled ? t('正在启用 {0} 个 MCP', names.length) : t('已停用 {0} 个 MCP', names.length));
}

function disableAllMcp() {
  const names = (mcpState.servers || []).filter(s => s.config && s.config.enabled).map(s => s.config.name);
  batchToggleMcpNames(names, false, t('已停用全部 {0} 个 MCP', names.length));
}

function disableAllErrorMcp() {
  const names = (mcpState.servers || []).filter(s => s.status === 'error' && s.config && s.config.enabled).map(s => s.config.name);
  batchToggleMcpNames(names, false, t('已停用 {0} 个异常 MCP', names.length));
}

function toggleMcpExpand(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  mcpState.expanded[name] = !mcpState.expanded[name];
  renderMcpServers();
}

function updateMcpTransportFields() {
  const tr = document.getElementById('mcpTransportInput').value;
  document.getElementById('mcpStdioFields').style.display = tr === 'stdio' ? '' : 'none';
  document.getElementById('mcpHttpFields').style.display = tr === 'stdio' ? 'none' : '';
}

function openMcpModal(idx) {
  const editing = typeof idx === 'number' && mcpState.servers[idx];
  const cfg = editing ? (mcpState.servers[idx].config || {}) : {};
  document.getElementById('mcpModalTitle').textContent = editing ? t('编辑 MCP：{0}', cfg.name) : t('添加外部 MCP 服务');
  document.getElementById('mcpPrevName').value = editing ? (cfg.name || '') : '';
  document.getElementById('mcpNameInput').value = cfg.name || '';
  document.getElementById('mcpPrefixInput').value = cfg.prefix || '';
  document.getElementById('mcpTransportInput').value = cfg.transport || 'stdio';
  document.getElementById('mcpTimeoutInput').value = cfg.timeoutMs || 30000;
  document.getElementById('mcpCommandInput').value = cfg.command || '';
  document.getElementById('mcpArgsInput').value = Array.isArray(cfg.args) ? cfg.args.join('\n') : '';
  document.getElementById('mcpCwdInput').value = cfg.cwd || '';
  document.getElementById('mcpEnvInput').value = cfg.env ? Object.entries(cfg.env).map(([k, v]) => k + '=' + v).join('\n') : '';
  document.getElementById('mcpUrlInput').value = cfg.url || '';
  document.getElementById('mcpHeadersInput').value = cfg.headers ? Object.entries(cfg.headers).map(([k, v]) => k + ': ' + v).join('\n') : '';
  document.getElementById('mcpEnabledInput').checked = editing ? !!cfg.enabled : true;
  updateMcpTransportFields();
  document.getElementById('mcpEditModal').classList.add('open');
}

function closeMcpModal() {
  document.getElementById('mcpEditModal')?.classList.remove('open');
}

function collectMcpFormServer() {
  const name = document.getElementById('mcpNameInput').value.trim();
  const transport = document.getElementById('mcpTransportInput').value;
  const env = {};
  document.getElementById('mcpEnvInput').value.split(/\r?\n/).forEach(line => {
    const t = line.trim();
    const eq = t.indexOf('=');
    if (eq > 0) env[t.slice(0, eq).trim()] = t.slice(eq + 1).trim();
  });
  const headers = {};
  document.getElementById('mcpHeadersInput').value.split(/\r?\n/).forEach(line => {
    const t = line.trim();
    const col = t.indexOf(':');
    if (col > 0) headers[t.slice(0, col).trim()] = t.slice(col + 1).trim();
  });
  const args = document.getElementById('mcpArgsInput').value.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
  return {
    name,
    transport,
    prefix: document.getElementById('mcpPrefixInput').value.trim(),
    timeoutMs: Number(document.getElementById('mcpTimeoutInput').value) || 30000,
    command: document.getElementById('mcpCommandInput').value.trim(),
    args,
    cwd: document.getElementById('mcpCwdInput').value.trim(),
    env: Object.keys(env).length ? env : undefined,
    url: document.getElementById('mcpUrlInput').value.trim(),
    headers: Object.keys(headers).length ? headers : undefined,
    enabled: !!document.getElementById('mcpEnabledInput').checked
  };
}

async function testMcpForm() {
  const server = collectMcpFormServer();
  if (!server.name) { toast('请填写服务名称', true); return; }
  const btn = document.getElementById('mcpTestBtn');
  if (btn) { btn.disabled = true; btn.textContent = t('测试中...'); }
  try {
    const res = await api('/api/ui/admin/mcp/test', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ server })
    });
    if (res.ok) {
      toast(t('连接成功：发现 {0} 个工具（{1} ms）', res.toolCount || 0, res.latencyMs || 0));
    } else {
      toast(t('连接失败：{0}', res.error || t('未知错误')), true);
    }
  } catch (err) {
    toast(err.message || '测试失败', true);
  } finally {
    if (btn) { btn.disabled = false; btn.textContent = t('测试连接'); }
  }
}

async function saveMcpForm() {
  const prevName = document.getElementById('mcpPrevName').value.trim();
  const server = collectMcpFormServer();
  const name = server.name;
  if (!name) { toast('请填写服务名称', true); return; }

  const btn = document.getElementById('mcpSaveBtn');
  if (btn) btn.disabled = true;
  try {
    const res = await api('/api/ui/admin/mcp/save', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ previousName: prevName, server })
    });
    closeMcpModal();
    await loadMcpServers();
    if (res.server && res.server.status === 'error') {
      toast(t('已保存，但连接失败：{0}', res.server.lastError || t('请查看错误详情')), true);
    } else {
      toast(t('已保存 MCP 服务 {0}', name));
    }
  } catch (err) {
    toast(err.message || '保存失败', true);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function toggleMcpServer(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  const enabled = !item.config.enabled;
  // Optimistic instant update
  item.config.enabled = enabled;
  item.status = enabled ? 'connecting' : 'disabled';
  if (!enabled) { item.lastError = ''; item.tools = []; item.toolCount = 0; item.enabledToolCount = 0; }
  renderMcpServers();
  try {
    const res = await api('/api/ui/admin/mcp/toggle', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name, enabled })
    });
    if (res && res.server) {
      const curIdx = (mcpState.servers || []).findIndex(s => s.config?.name === name);
      if (curIdx >= 0) mcpState.servers[curIdx] = res.server;
      updateMcpNavBadge(res.summary);
      renderMcpServers();
    }
    if (enabled) scheduleMcpPoll();
  } catch (err) {
    toast(err.message || '切换失败', true);
    loadMcpServers();
  }
}

async function toggleMcpTool(serverIdx, toolIdx, enabled) {
  const item = mcpState.servers[serverIdx];
  if (!item || !item.config) return;
  const tool = (item.tools || [])[toolIdx];
  if (!tool) return;
  const toolName = tool.name;
  const cfg = item.config;
  const disabled = new Set(cfg.disabledTools || []);
  if (enabled) disabled.delete(toolName); else disabled.add(toolName);
  // Optimistic instant update
  cfg.disabledTools = Array.from(disabled);
  tool.enabled = enabled;
  item.enabledToolCount = (item.tools || []).filter(t => t.enabled).length;
  renderMcpServers();
  try {
    const res = await api('/api/ui/admin/mcp/toggle', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: cfg.name, disabledTools: cfg.disabledTools })
    });
    if (res && res.summary) updateMcpNavBadge(res.summary);
  } catch (err) {
    toast(err.message || '更新工具状态失败', true);
    loadMcpServers();
  }
}

function reconnectMcpByIdx(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  reconnectMcp(item.config.name);
}

async function reconnectMcp(name) {
  try {
    toast(name ? t('正在重连 {0}...', name) : '正在重连全部 MCP...');
    const res = await api('/api/ui/admin/mcp/reconnect', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name })
    });
    mcpState.servers = res.servers || [];
    updateMcpNavBadge(res.summary);
    renderMcpServers();
    if (res.warning) toast(t('重连异常：{0}', res.warning), true);
    else toast('重连完成');
  } catch (err) {
    toast(err.message || '重连失败', true);
  }
}

function confirmDeleteMcp(idx) {
  const item = mcpState.servers[idx];
  if (!item || !item.config) return;
  const name = item.config.name;
  openConfirm('移除外部 MCP？', t('将停止并移除外部 MCP 服务「{0}」（不会删除你的本地程序文件）。', name), async () => {
    try {
      await api('/api/ui/admin/mcp/delete', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name })
      });
      await loadMcpServers();
      toast(t('已移除 {0}', name));
    } catch (err) {
      toast(err.message || '移除失败', true);
    }
  }, '确认移除');
}

function openMcpImportModal() {
  document.getElementById('mcpImportJson').value = '';
  document.getElementById('mcpImportModal').classList.add('open');
}

function closeMcpImportModal() {
  document.getElementById('mcpImportModal')?.classList.remove('open');
}

async function submitMcpImport() {
  const raw = document.getElementById('mcpImportJson').value.trim();
  if (!raw) { toast('请粘贴 JSON 配置', true); return; }
  const overwrite = !!document.getElementById('mcpImportOverwrite').checked;
  try {
    const res = await api('/api/ui/admin/mcp/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ json: raw, overwrite })
    });
    closeMcpImportModal();
    await loadMcpServers();
    setTimeout(loadMcpServers, 1800);
    toast(t('已导入 {0} 个 MCP 服务', (res.imported || []).length));
  } catch (err) {
    toast(err.message || '导入失败', true);
  }
}

async function openMcpDiscoverModal() {
  const listEl = document.getElementById('mcpDiscoverList');
  listEl.innerHTML = '<div class="empty" style="padding:20px">' + esc(t('正在扫描本机客户端配置...')) + '</div>';
  document.getElementById('mcpDiscoverModal').classList.add('open');
  try {
    const res = await api('/api/ui/admin/mcp/discover');
    const sources = Array.isArray(res.sources) ? res.sources : [];
    const existing = new Set((mcpState.servers || []).map(x => String(x.config?.name || '').toLowerCase()));
    mcpState.discovered = [];
    if (!sources.length) {
      listEl.innerHTML = '<div class="empty" style="padding:20px">' + esc(t('未在本机常见客户端中发现可导入的外部 MCP 配置。')) + '</div>';
      return;
    }
    let html = '';
    sources.forEach(src => {
      html += '<div style="margin-bottom:12px">' +
        '<div style="font-size:12.5px;font-weight:600;margin-bottom:4px">' + esc(src.source) + ' <span class="mono" style="font-weight:400;color:var(--text-3)">' + esc(src.path) + '</span></div>';
      (src.servers || []).forEach(s => {
        const i = mcpState.discovered.length;
        const isExisting = existing.has(String(s.name || '').toLowerCase());
        const isAvail = s.available !== false;
        mcpState.discovered.push({ ...s, _available: isAvail, _existing: isExisting });
        const target = s.transport === 'stdio' ? (s.command + ' ' + (s.args || []).join(' ')) : (s.url || '');
        const checked = isAvail && !isExisting;
        html += '<label style="display:flex;align-items:flex-start;gap:8px;padding:7px 10px;border:1px solid var(--border);border-radius:var(--radius-sm);margin-bottom:6px;cursor:pointer;background:var(--bg);opacity:' + (isAvail ? '1' : '0.72') + '">' +
          '<input type="checkbox" class="mcp-disc-chk" data-idx="' + i + '" ' + (checked ? 'checked' : '') + ' style="margin-top:3px" />' +
          '<div style="min-width:0;flex:1">' +
            '<div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">' +
              '<span class="mono" style="font-weight:600">' + esc(s.name) + '</span>' +
              '<span class="tag mono">' + esc(s.transport || 'stdio') + '</span>' +
              (isAvail ? '<span class="tag ok">' + esc(t('可执行')) + '</span>' : '<span class="tag warn">' + esc(s.issue || t('路径缺失')) + '</span>') +
              (isExisting ? '<span class="tag">' + esc(t('已导入')) + '</span>' : '') +
            '</div>' +
            '<div class="mono" style="font-size:12px;color:var(--text-3);word-break:break-all">' + esc(target) + '</div>' +
          '</div>' +
        '</label>';
      });
      html += '</div>';
    });
    listEl.innerHTML = html;
  } catch (err) {
    listEl.innerHTML = '<div class="empty" style="padding:20px;color:var(--err)">' + esc(err.message || t('扫描失败')) + '</div>';
  }
}

function selectMcpDiscover(mode) {
  document.querySelectorAll('.mcp-disc-chk').forEach(chk => {
    const idx = Number(chk.dataset.idx);
    const item = mcpState.discovered[idx];
    if (!item) return;
    if (mode === 'all') chk.checked = true;
    else if (mode === 'none') chk.checked = false;
    else chk.checked = !!item._available && !item._existing;
  });
}

function closeMcpDiscoverModal() {
  document.getElementById('mcpDiscoverModal')?.classList.remove('open');
}

async function submitMcpDiscover() {
  const autoEnable = !!document.getElementById('mcpDiscoverAutoEnable')?.checked;
  const selected = [];
  document.querySelectorAll('.mcp-disc-chk:checked').forEach(chk => {
    const idx = Number(chk.dataset.idx);
    const item = mcpState.discovered[idx];
    if (item) {
      const copy = { ...item, enabled: autoEnable };
      delete copy._available;
      delete copy._existing;
      delete copy.available;
      delete copy.issue;
      selected.push(copy);
    }
  });
  if (!selected.length) { toast('请至少勾选一个 MCP 服务', true); return; }
  try {
    const res = await api('/api/ui/admin/mcp/import', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ servers: selected, overwrite: true })
    });
    closeMcpDiscoverModal();
    await loadMcpServers();
    toast(t('已导入 {0} 个本机 MCP 服务', (res.imported || []).length));
  } catch (err) {
    toast(err.message || '导入失败', true);
  }
}

document.getElementById('mcpEditModal')?.addEventListener('click', (e) => { if (e.target.id === 'mcpEditModal') closeMcpModal(); });
document.getElementById('mcpImportModal')?.addEventListener('click', (e) => { if (e.target.id === 'mcpImportModal') closeMcpImportModal(); });
document.getElementById('mcpDiscoverModal')?.addEventListener('click', (e) => { if (e.target.id === 'mcpDiscoverModal') closeMcpDiscoverModal(); });
document.getElementById('skillPreviewModal')?.addEventListener('click', (e) => { if (e.target.id === 'skillPreviewModal') closeSkillPreviewModal(); });
document.getElementById('confirmModal').addEventListener('click', (e) => {
  if (e.target.id === 'confirmModal') closeModal();
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') closeModal();
  if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey) {
    const tag = (document.activeElement?.tagName || '').toLowerCase();
    if (tag !== 'input' && tag !== 'textarea' && tag !== 'select') {
      const activeSec = document.querySelector('.section.active')?.id;
      const target = activeSec === 'sec-skills' ? document.getElementById('skillSearch')
        : activeSec === 'sec-mcp' ? document.getElementById('mcpSearch')
        : activeSec === 'sec-files' ? document.getElementById('fileFilterInput')
        : activeSec === 'sec-logs' ? document.getElementById('logSearch')
        : null;
      if (target) { e.preventDefault(); target.focus(); target.select(); }
    }
  }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') {
    if (document.querySelector('.modal-backdrop.open')) return;
    if (document.activeElement && document.activeElement.id === 'guideEditor') return;
    e.preventDefault();
    const activeSec = document.querySelector('.section.active')?.id;
    if (activeSec === 'sec-planmode') { savePlanModeConfig(); return; }
    saveAllConfig();
  }
});
window.addEventListener('beforeunload', (e) => {
  if (state._guideDirty) { e.preventDefault(); e.returnValue = ''; }
});

const maskKindLabels = {
  ssn: '社会安全号 (SSN)',
  passport: '护照号 (Passport)',
  iban: '国际银行账号 (IBAN)',
  birthday: '生日日期 (Birthday)',
  mac: 'MAC 地址',
  serial: '设备序列号 (Serial)',
  home: '主目录用户名 (Home)',
  userhost: 'SSH user@host',
  ip: '公网 IP 地址',
  bucket: '云存储桶名 (Bucket)'
};

function getMaskState() {
  return (state.data && state.data.masking) || {
    wanted: false,
    settings: {},
    categories: [],
    imageEngine: '',
    summary: { totalRecords: 0, totalHits: 0, blockedCount: 0, kinds: [] },
    records: []
  };
}

function renderMasking() {
  const m = getMaskState();
  const s = m.settings || {};
  const wanted = !!m.wanted;
  const badge = document.getElementById('navMaskBadge');
  if (badge) badge.textContent = wanted ? '开' : '关';
  const stBadge = document.getElementById('maskStatusBadge');
  if (stBadge) {
    stBadge.textContent = wanted ? '已开启' : '未开启';
    stBadge.className = 'tag ' + (wanted ? 'ok' : '');
  }
  const setSw = (id, on) => {
    const el = document.getElementById(id);
    if (el) el.setAttribute('aria-checked', on ? 'true' : 'false');
  };
  setSw('swRedact', !!s.redact);
  setSw('swRedactShape', !!s.redactShape);
  setSw('swRedactPersonal', !!s.redactPersonal);
  setSw('swRedactImages', !s.redactImagesOff);
  setSw('swRedactImagesStrict', !!s.redactImagesStrict);
  setSw('swRedactWordsAnyCase', !!s.redactWordsAnyCase);
  setSw('swRedactWordsWhole', !!s.redactWordsWhole);

  const rowShape = document.getElementById('rowRedactShape');
  if (rowShape) rowShape.style.display = s.redact ? '' : 'none';
  const rowStrict = document.getElementById('rowRedactImagesStrict');
  if (rowStrict) rowStrict.style.display = s.redactImagesOff ? 'none' : '';
  const engEl = document.getElementById('maskImgEngine');
  if (engEl) engEl.textContent = m.imageEngine || '无可用 OCR';

  const kindsWrap = document.getElementById('maskKindsWrap');
  const kindsGrid = document.getElementById('maskKindsGrid');
  if (kindsWrap && kindsGrid) {
    kindsWrap.style.display = s.redactPersonal ? '' : 'none';
    const curKinds = s.redactKinds || {};
    kindsGrid.innerHTML = (m.categories || []).map(c => {
      const on = Object.prototype.hasOwnProperty.call(curKinds, c.id) ? !!curKinds[c.id] : !!c.on;
      const label = maskKindLabels[c.id] || c.id;
      return '<div class="engine-item"><span class="engine-name">' + esc(label) + '</span>' +
        '<button type="button" class="switch" role="switch" aria-checked="' + (on ? 'true' : 'false') + '" onclick="toggleMaskKind(\'' + esc(c.id) + '\',' + (!on) + ')"></button></div>';
    }).join('');
  }

  const wordsEl = document.getElementById('maskWordsInput');
  if (wordsEl && document.activeElement !== wordsEl) {
    wordsEl.value = (s.redactWords || []).join('\n');
  }
  const allowEl = document.getElementById('maskAllowInput');
  if (allowEl && document.activeElement !== allowEl) {
    allowEl.value = (s.redactAllow || []).join('\n');
  }

  const rulesEl = document.getElementById('maskRulesList');
  if (rulesEl) {
    const rules = s.redactRules || [];
    rulesEl.innerHTML = rules.length ? rules.map((r, idx) =>
      '<div class="file-row"><div class="file-main"><span class="tag mono">' + esc(r.kind || 'CUSTOM') + '</span>' +
      '<span class="mono file-name">' + esc(r.prefix ? ('prefix: ' + r.prefix) : ('regex: ' + (r.regex || ''))) + '</span></div>' +
      '<button class="btn sm danger" onclick="removeMaskRule(' + idx + ')">删除</button></div>'
    ).join('') : '<div class="sub">暂无自定义规则</div>';
  }

  const actionsEl = document.getElementById('maskActionsList');
  if (actionsEl) {
    const entries = Object.entries(s.redactActions || {});
    actionsEl.innerHTML = entries.length ? entries.map(([k, v]) =>
      '<div class="file-row"><div class="file-main"><span class="tag mono">' + esc(k) + '</span><span class="tag ' + (v === 'block' ? 'err' : 'warn') + '">' + esc(v) + '</span></div>' +
      '<button class="btn sm danger" onclick="removeMaskAction(\'' + esc(k) + '\')">恢复默认</button></div>'
    ).join('') : '<div class="sub">所有类型默认执行脱敏替换 (mask)</div>';
  }

  const sum = m.summary || { totalRecords: 0, totalHits: 0, blockedCount: 0 };
  const sumEl = document.getElementById('maskSummaryText');
  if (sumEl) sumEl.textContent = '记录 ' + sum.totalRecords + ' 条 · 命中 ' + sum.totalHits + ' 处 · 拦截 ' + sum.blockedCount + ' 次（仅内存保存，不落盘）';

  const bodyEl = document.getElementById('maskRecordsBody');
  if (bodyEl) {
    const recs = m.records || [];
    if (!recs.length) {
      bodyEl.innerHTML = '<tr><td colspan="4" class="empty">暂无脱敏记录</td></tr>';
    } else {
      bodyEl.innerHTML = recs.map(r => {
        const ts = r.timestamp ? new Date(r.timestamp).toLocaleTimeString() : '-';
        const stTag = r.blocked ? '<span class="tag err">已拦截</span>' : '<span class="tag ok">已脱敏</span>';
        const chips = (r.hits || []).map(h => {
          const ph = h.placeholder ? (' ' + h.placeholder) : '';
          const allowBtn = h.placeholder ? (' <button class="btn sm" style="padding:1px 6px;height:20px;font-size:11px" onclick="allowMaskPlaceholder(\'' + esc(h.placeholder) + '\')">放行</button>') : '';
          return '<span class="chip mono">' + esc(h.kind + (h.image ? '[IMG]' : '') + ph) + allowBtn + '</span>';
        }).join(' ');
        return '<tr><td class="mono tnum">' + esc(ts) + '</td><td class="mono">' + esc(r.tool || '') + '</td><td>' + stTag + '</td><td>' + chips + '</td></tr>';
      }).join('');
    }
  }
}

async function applyMaskPatch(patch) {
  try {
    const res = await api('/api/ui/masking/settings', { method: 'POST', body: JSON.stringify(patch) });
    if (res && res.ok) {
      if (!state.data) state.data = {};
      state.data.masking = res;
      renderMasking();
      toast('脱敏配置已保存');
    }
  } catch (e) {
    toast(e.message || '保存脱敏配置失败', true);
  }
}

function toggleMaskBool(field) {
  const s = (getMaskState().settings) || {};
  const patch = {};
  patch[field] = !s[field];
  applyMaskPatch(patch);
}

function toggleMaskImagesOn() {
  const s = (getMaskState().settings) || {};
  applyMaskPatch({ redactImagesOff: !s.redactImagesOff });
}

function toggleMaskKind(id, nextVal) {
  const s = (getMaskState().settings) || {};
  const kinds = Object.assign({}, s.redactKinds || {});
  kinds[id] = nextVal;
  applyMaskPatch({ redactKinds: kinds });
}

function splitMaskList(raw) {
  return String(raw || '').split(/[,，\r\n]+/).map(x => x.trim()).filter(Boolean);
}

function saveMaskWords() {
  const val = document.getElementById('maskWordsInput')?.value || '';
  applyMaskPatch({ redactWords: splitMaskList(val) });
}

function saveMaskAllow() {
  const val = document.getElementById('maskAllowInput')?.value || '';
  applyMaskPatch({ redactAllow: splitMaskList(val) });
}

function addMaskRule() {
  const kind = (document.getElementById('maskRuleKind')?.value || '').trim();
  const mode = document.getElementById('maskRuleMode')?.value || 'prefix';
  const expr = (document.getElementById('maskRuleExpr')?.value || '').trim();
  if (!expr) return toast('请填写前缀或正则表达式', true);
  const rules = ((getMaskState().settings || {}).redactRules || []).slice();
  const rule = { kind: kind || 'CUSTOM' };
  if (mode === 'prefix') rule.prefix = expr; else rule.regex = expr;
  rules.push(rule);
  applyMaskPatch({ redactRules: rules }).then(() => {
    const e1 = document.getElementById('maskRuleExpr');
    if (e1) e1.value = '';
  });
}

function removeMaskRule(idx) {
  const rules = ((getMaskState().settings || {}).redactRules || []).slice();
  rules.splice(idx, 1);
  applyMaskPatch({ redactRules: rules });
}

function addMaskAction() {
  const kind = (document.getElementById('maskActionKind')?.value || '').trim().toUpperCase();
  const val = document.getElementById('maskActionVal')?.value || 'warn';
  if (!kind) return toast('请输入类型名称（如 API_KEY、EMAIL）', true);
  const actions = Object.assign({}, (getMaskState().settings || {}).redactActions || {});
  if (val === 'mask') delete actions[kind]; else actions[kind] = val;
  applyMaskPatch({ redactActions: actions }).then(() => {
    const e1 = document.getElementById('maskActionKind');
    if (e1) e1.value = '';
  });
}

function removeMaskAction(kind) {
  const actions = Object.assign({}, (getMaskState().settings || {}).redactActions || {});
  delete actions[kind];
  applyMaskPatch({ redactActions: actions });
}

async function runMaskPreview() {
  const text = document.getElementById('maskPreviewInput')?.value || '';
  if (!text.trim()) return toast('请输入要测试的文本', true);
  try {
    const res = await api('/api/ui/masking/preview', { method: 'POST', body: JSON.stringify({ text }) });
    const outEl = document.getElementById('maskPreviewOut');
    const hitsEl = document.getElementById('maskPreviewHits');
    const noteEl = document.getElementById('maskPreviewNote');
    if (outEl) {
      outEl.style.display = '';
      outEl.textContent = res.text || '';
    }
    if (noteEl) noteEl.textContent = res.off ? '当前脱敏总开关未开，本次按默认规则试跑' : ('命中 ' + (res.hits || []).length + ' 处');
    if (hitsEl) {
      hitsEl.innerHTML = (res.hits || []).map(h =>
        '<span class="chip mono">' + esc(h.kind + ' · ' + (h.action || 'mask') + (h.placeholder ? (' → ' + h.placeholder) : '')) + '</span>'
      ).join('');
    }
  } catch (e) {
    toast(e.message || '测试失败', true);
  }
}

async function exportMaskSet() {
  try {
    const res = await api('/api/ui/masking/export');
    if (res && res.text) {
      await navigator.clipboard.writeText(res.text);
      toast('已复制 Magpie 兼容脱敏配置 JSON 到剪贴板');
    }
  } catch (e) {
    toast(e.message || '导出失败', true);
  }
}

function openMaskImport() {
  const raw = prompt('粘贴 Magpie 导出的 magpie-masking JSON 配置：');
  if (!raw || !raw.trim()) return;
  api('/api/ui/masking/import', { method: 'POST', body: JSON.stringify({ text: raw }) }).then(res => {
    if (res && res.ok) {
      if (!state.data) state.data = {};
      state.data.masking = res;
      renderMasking();
      toast('已导入脱敏配置');
    }
  }).catch(e => toast(e.message || '导入失败', true));
}

async function refreshMaskingState() {
  try {
    const res = await api('/api/ui/masking/state');
    if (res && res.ok) {
      if (!state.data) state.data = {};
      state.data.masking = res;
      renderMasking();
    }
  } catch (e) {
    toast(e.message || '刷新失败', true);
  }
}

async function clearMaskRecords() {
  try {
    const res = await api('/api/ui/masking/clear', { method: 'POST', body: '{}' });
    if (res && res.ok) {
      if (!state.data) state.data = {};
      state.data.masking = res;
      renderMasking();
      toast('已清空脱敏记录');
    }
  } catch (e) {
    toast(e.message || '清空失败', true);
  }
}

async function allowMaskPlaceholder(ph) {
  try {
    const res = await api('/api/ui/masking/allow', { method: 'POST', body: JSON.stringify({ p: ph }) });
    if (res && res.ok) {
      if (!state.data) state.data = {};
      state.data.masking = res;
      renderMasking();
      toast('已将原始值加入永不脱敏白名单');
    }
  } catch (e) {
    toast(e.message || '加入白名单失败', true);
  }
}

function toggleAutoRefresh() {
  state.autoRefresh = !state.autoRefresh;
  document.getElementById('autoRefreshSwitch').setAttribute('aria-checked', state.autoRefresh ? 'true' : 'false');
  clearInterval(state.autoTimer);
  if (state.autoRefresh) {
    state.autoTimer = setInterval(() => loadAll(false), 3000);
    toast('已开启 3 秒自动刷新');
  }
}

function switchSection(sec, skipHash) {
  if (!sectionTitles[sec]) sec = 'overview';
  document.querySelectorAll('.section').forEach(el => el.classList.toggle('active', el.id === 'sec-' + sec));
  document.querySelectorAll('.nav-btn[data-sec]').forEach(el => el.classList.toggle('active', el.dataset.sec === sec));
  const activeMobile = document.querySelector('#mobileNav .nav-btn.active');
  if (activeMobile && activeMobile.scrollIntoView) activeMobile.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'center' });
  window.scrollTo({ top: 0 });
  document.getElementById('topTitle').textContent = t(sectionTitles[sec] || '控制台');
  if (sec === 'files' && !fileState.loaded) {
    loadFileDir('');
    loadFileShares();
  }
  if (!skipHash && location.hash !== '#' + sec) {
    history.replaceState(null, '', '#' + sec);
  }
}
document.querySelectorAll('.nav-btn[data-sec]').forEach(btn => {
  btn.addEventListener('click', () => switchSection(btn.dataset.sec));
});
window.addEventListener('hashchange', () => {
  const sec = (location.hash || '').replace(/^#/, '');
  if (sectionTitles[sec]) switchSection(sec, true);
});
if (location.hash) {
  const initSec = location.hash.replace(/^#/, '');
  if (sectionTitles[initSec]) switchSection(initSec, true);
}

document.querySelectorAll('#snippetTabs .tab').forEach(tab => {
  tab.addEventListener('click', () => {
    state.snippet = tab.dataset.snip;
    document.querySelectorAll('#snippetTabs .tab').forEach(t => t.classList.toggle('active', t === tab));
    renderOverview();
  });
});

document.querySelectorAll('#logStatusTabs .tab').forEach(tab => {
  tab.addEventListener('click', () => {
    state.logFilter = tab.dataset.st;
    document.querySelectorAll('#logStatusTabs .tab').forEach(t => t.classList.toggle('active', t === tab));
    renderLogs();
  });
});

function setTheme(mode) {
  localStorage.setItem('localmcp-admin-theme', mode);
  localStorage.setItem('lmcp_ui_theme', mode);
  if (mode === 'auto') document.documentElement.removeAttribute('data-theme');
  else document.documentElement.setAttribute('data-theme', mode);
  document.querySelectorAll('#themeSeg button').forEach(b => b.classList.toggle('active', b.dataset.theme === mode));
}
function cycleTheme() {
  const cur = localStorage.getItem('localmcp-admin-theme') || localStorage.getItem('lmcp_ui_theme') || 'auto';
  const next = cur === 'auto' ? 'dark' : (cur === 'dark' ? 'light' : 'auto');
  setTheme(next);
  toast(t('主题已切换：{0}', t(next === 'dark' ? '深色' : next === 'light' ? '浅色' : '跟随系统')));
}
document.querySelectorAll('#themeSeg button').forEach(b => b.addEventListener('click', () => setTheme(b.dataset.theme)));
setTheme(localStorage.getItem('localmcp-admin-theme') || localStorage.getItem('lmcp_ui_theme') || 'auto');

setInterval(() => {
  if (!state.data || state.clientStopped) return;
  const elapsed = (Date.now() - state.uptimeFetchedAt) / 1000;
  document.getElementById('mUptime').textContent = formatUptime(state.uptimeBase + elapsed);
}, 1000);

renderLangSelectors();
applyI18n(document.body);
renderTunnel();
loadAll(false);
</script>
</body>
</html>`
