package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func probeExistingInstance(listenAddr string) bool {
	client := &http.Client{Timeout: 1200 * time.Millisecond}
	resp, err := client.Get("http://" + listenAddr + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var parsed map[string]string
	if json.Unmarshal(raw, &parsed) == nil && parsed["service"] == "claude-bridge-mcp" {
		return true
	}
	return false
}

func main() {
	var workspaceFlag string
	var listenFlag string
	var publicURLFlag string
	var noGUIFlag bool
	var funnelFlag bool
	flag.StringVar(&workspaceFlag, "workspace", "", "指定安全工作目录路径（保存至同目录 config.json）")
	flag.StringVar(&listenFlag, "listen", "", "本机监听地址（默认 127.0.0.1:8765）")
	flag.StringVar(&publicURLFlag, "public-url", "", "自定义公网 HTTPS 根地址（留空可使用内置 Tailscale Funnel）")
	flag.BoolVar(&noGUIFlag, "no-gui", false, "启动时不自动弹出图形界面窗口")
	flag.BoolVar(&funnelFlag, "funnel", false, "启动时立即自动开启 Tailscale Funnel 公网穿透")
	flag.Parse()

	paths, err := ResolveAppPaths()
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化目录失败: %v\n", err)
		os.Exit(1)
	}

	logger := NewLogger(paths.LogDir, true)

	cfgMgr, firstRun, err := LoadOrInitConfig(paths)
	if err != nil {
		logger.Error("加载配置文件失败: %v", err)
		os.Exit(1)
	}

	if workspaceFlag != "" || listenFlag != "" || publicURLFlag != "" || funnelFlag {
		cur := cfgMgr.Get()
		if workspaceFlag != "" {
			cur.WorkspaceDir = workspaceFlag
		}
		if listenFlag != "" {
			cur.ListenAddr = listenFlag
		}
		if publicURLFlag != "" {
			cur.PublicURL = strings.TrimRight(strings.TrimSpace(publicURLFlag), "/")
		}
		if funnelFlag {
			cur.AutoStartTailscaleFunnel = true
		}
		if err := cfgMgr.Save(cur); err != nil {
			logger.Error("保存启动参数至 config.json 失败: %v", err)
		}
	}

	cfg := cfgMgr.Get()
	guiURL := "http://" + cfg.ListenAddr + "/admin"

	// Single-instance convenience: if claude-bridge-mcp is already running in background,
	// double-clicking the .exe simply re-opens the Graphical Control Center window and exits cleanly!
	ln, listenErr := net.Listen("tcp", cfg.ListenAddr)
	if listenErr != nil {
		if probeExistingInstance(cfg.ListenAddr) {
			fmt.Printf("检测到 Claude-Bridge MCP 已在后台运行，正在为您唤出图形控制台: %s\n", guiURL)
			openGUIWindow(guiURL)
			os.Exit(0)
		}
		logger.Error("监听地址 %s 已被其他程序占用: %v", cfg.ListenAddr, listenErr)
		os.Exit(1)
	}

	tsMgr := NewTailscaleManager(cfgMgr, logger)
	oauth, err := NewOAuthServer(paths, cfgMgr, tsMgr, logger)
	if err != nil {
		logger.Error("初始化 OAuth 2.1 服务失败: %v", err)
		os.Exit(1)
	}

	guard := NewWorkspaceGuard(cfgMgr, logger)
	hub := NewClaudeHub(paths, cfgMgr, guard, logger)
	submcp := NewSubMCPManager(paths, cfgMgr, hub, logger)
	dispatcher := NewToolDispatcher(paths, cfgMgr, guard, hub, submcp, logger)
	mcpHandler := NewMCPHTTPHandler(oauth, dispatcher, hub, logger)

	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, os.Interrupt, syscall.SIGTERM)
	triggerShutdown := func() {
		select {
		case stopCh <- syscall.SIGTERM:
		default:
		}
	}

	mux := http.NewServeMux()

	// Health probe for single-instance detection
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"service": "claude-bridge-mcp", "status": "ok"})
	})

	// RFC 9728 Protected Resource Metadata
	mux.HandleFunc("/.well-known/oauth-protected-resource", oauth.HandleProtectedResourceMetadata)
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", oauth.HandleProtectedResourceMetadata)

	// RFC 8414 & OIDC Discovery Metadata
	mux.HandleFunc("/.well-known/oauth-authorization-server", oauth.HandleAuthServerMetadata)
	mux.HandleFunc("/.well-known/oauth-authorization-server/mcp", oauth.HandleAuthServerMetadata)
	mux.HandleFunc("/.well-known/openid-configuration", oauth.HandleAuthServerMetadata)
	mux.HandleFunc("/.well-known/openid-configuration/mcp", oauth.HandleAuthServerMetadata)

	// OAuth 2.1 DCR, Pairing & Token Endpoints
	mux.HandleFunc("/register", oauth.HandleRegister)
	mux.HandleFunc("/authorize", oauth.HandleAuthorize)
	mux.HandleFunc("/token", oauth.HandleToken)
	mux.HandleFunc("/revoke", oauth.HandleRevoke)

	// Streamable HTTP MCP Endpoint
	mux.Handle("/mcp", mcpHandler)
	mux.Handle("/mcp/", mcpHandler)

	// Local-only Graphical Control Center & JSON APIs
	adminSrv := NewAdminServer(paths, cfgMgr, oauth, tsMgr, hub, submcp, logger, triggerShutdown)
	adminSrv.RegisterRoutes(mux)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && IsDirectLoopbackRequest(r) {
			http.Redirect(w, r, "/admin", http.StatusFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"service": "claude-bridge-mcp",
			"status":  "ok",
			"mcp_url": oauth.PublicBaseURL(r) + "/mcp",
		})
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	skills := hub.ScanSkills()
	plugins := hub.ScanPlugins()
	subs := submcp.ListServersSummary()

	logger.Info("Claude-Bridge MCP v1.2 已启动 (监听 %s, 工作区 %s)", cfg.ListenAddr, cfg.WorkspaceDir)

	fmt.Println("======================================================================")
	fmt.Println("  Claude-Bridge MCP v1.2 (内置 Tailscale 自动穿透 + 图形控制台)")
	fmt.Println("======================================================================")
	fmt.Printf("  便携零污染目录 : %s %s\n", paths.BaseDir, map[bool]string{true: "(首次运行自动初始化)", false: ""}[firstRun])
	fmt.Printf("  免确认工作区   : %s\n", cfg.WorkspaceDir)
	fmt.Printf("  已发现资产     : %d 个 Skill | %d 个 Plugin | %d 个嵌套子 MCP\n", len(skills), len(plugins), len(subs))
	fmt.Printf("  图形控制台窗口 : %s\n", guiURL)
	fmt.Printf("  【6 位配对码】  : %s\n", oauth.PairingPIN())
	fmt.Println("======================================================================")

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP 服务异常退出: %v", err)
			os.Exit(1)
		}
	}()

	// Optional auto-start Tailscale Funnel in background
	if cfg.AutoStartTailscaleFunnel {
		go func() {
			if _, fErr := tsMgr.EnableFunnel(context.Background()); fErr != nil {
				logger.Warn("启动时自动开启 Tailscale Funnel 未完成: %v", fErr)
			}
		}()
	} else {
		// Prime Tailscale status cache asynchronously so PublicBaseURL knows if Funnel was already left on
		go func() {
			_ = tsMgr.GetStatus(context.Background())
		}()
	}

	// Auto-open Graphical Control Center window on launch
	if !noGUIFlag && cfg.ShouldAutoOpenGUI() {
		go func() {
			time.Sleep(180 * time.Millisecond)
			openGUIWindow(guiURL)
			if cfg.HideConsoleWindow {
				setConsoleVisible(false)
			}
		}()
	}

	<-stopCh
	logger.Info("正在安全停止网关并清理所有子 MCP 进程...")
	submcp.CloseAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
