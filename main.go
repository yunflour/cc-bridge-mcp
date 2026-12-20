package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	var workspaceFlag string
	var listenFlag string
	var publicURLFlag string
	flag.StringVar(&workspaceFlag, "workspace", "", "指定安全工作目录路径（将保存至同目录 config.json）")
	flag.StringVar(&listenFlag, "listen", "", "本机监听地址（例如 127.0.0.1:8765）")
	flag.StringVar(&publicURLFlag, "public-url", "", "公网 HTTPS 隧道根地址（例如 https://mcp.example.com）")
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

	// Apply optional CLI overrides and persist into portable config.json
	if workspaceFlag != "" || listenFlag != "" || publicURLFlag != "" {
		cur := cfgMgr.Get()
		if workspaceFlag != "" {
			cur.WorkspaceDir = workspaceFlag
		}
		if listenFlag != "" {
			cur.ListenAddr = listenFlag
		}
		if publicURLFlag != "" {
			cur.PublicURL = publicURLFlag
		}
		if err := cfgMgr.Save(cur); err != nil {
			logger.Error("保存启动参数至 config.json 失败: %v", err)
		}
	}

	oauth, err := NewOAuthServer(paths, cfgMgr, logger)
	if err != nil {
		logger.Error("初始化 OAuth 2.1 服务失败: %v", err)
		os.Exit(1)
	}

	guard := NewWorkspaceGuard(cfgMgr, logger)
	hub := NewClaudeHub(paths, cfgMgr, guard, logger)
	submcp := NewSubMCPManager(paths, cfgMgr, hub, logger)
	dispatcher := NewToolDispatcher(paths, cfgMgr, guard, hub, submcp, logger)
	mcpHandler := NewMCPHTTPHandler(oauth, dispatcher, hub, logger)

	mux := http.NewServeMux()

	// RFC 9728 Protected Resource Metadata
	mux.HandleFunc("/.well-known/oauth-protected-resource", oauth.HandleProtectedResourceMetadata)
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", oauth.HandleProtectedResourceMetadata)

	// RFC 8414 & OIDC Discovery Metadata (both root and /mcp variants)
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

	// Local-only Loopback Control Panel
	adminHandler := HandleLocalAdmin(paths, cfgMgr, oauth, guard, hub, submcp)
	mux.HandleFunc("/admin", adminHandler)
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

	cfg := cfgMgr.Get()
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}

	skills := hub.ScanSkills()
	plugins := hub.ScanPlugins()
	subs := submcp.ListServersSummary()

	fmt.Println("======================================================================")
	fmt.Println("  Claude-Bridge MCP 便携单文件网关已启动 (零 C 盘污染模式)")
	fmt.Println("======================================================================")
	fmt.Printf("  程序便携目录 : %s\n", paths.BaseDir)
	fmt.Printf("  配置文件路径 : %s %s\n", paths.ConfigFile, map[bool]string{true: "(首次运行自动生成)", false: ""}[firstRun])
	fmt.Printf("  日志审计目录 : %s\n", paths.LogDir)
	fmt.Printf("  免确认工作区 : %s\n", cfg.WorkspaceDir)
	fmt.Printf("  已发现资产   : %d 个 Skill | %d 个 Plugin | %d 个嵌套子 MCP\n", len(skills), len(plugins), len(subs))
	fmt.Println("----------------------------------------------------------------------")
	fmt.Printf("  本机监听地址 : http://%s\n", cfg.ListenAddr)
	fmt.Printf("  本机管理面板 : http://%s/admin  (可图形化修改工作目录与审批)\n", cfg.ListenAddr)
	fmt.Printf("  【6 位配对码】: %s\n", oauth.PairingPIN())
	fmt.Println("----------------------------------------------------------------------")
	fmt.Println("  Gemini 网页端配对步骤：")
	fmt.Printf("  1. 用您的 HTTPS 隧道转发本机 %s (如 cloudflared / Tailscale Funnel)\n", cfg.ListenAddr)
	fmt.Println("  2. 在 Gemini 打开【设置 -> 已连接的应用(Connectors) -> + 自定义(+ Custom)】")
	fmt.Println("  3. 填入 https://<您的隧道域名>/mcp （Client ID 与 Secret 保持留空）")
	fmt.Println("  4. 点击下一步，在弹出的配对页输入上方【6 位配对码】即可完成绑定！")
	fmt.Println("======================================================================")

	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, os.Interrupt, syscall.SIGTERM)

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP 服务异常退出: %v", err)
			os.Exit(1)
		}
	}()

	<-stopCh
	logger.Info("正在关闭服务并清理所有子 MCP 进程...")
	submcp.CloseAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
