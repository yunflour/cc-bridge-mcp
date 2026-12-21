package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/x500x/local-mcp-go/internal/cli"
	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/server"
	"github.com/x500x/local-mcp-go/internal/tools"
	"github.com/x500x/local-mcp-go/internal/tray"
)

func printHelp() {
	fmt.Printf(`LocalMCP Go (v%s) — Guarded stateless MCP server & Multi-Engine Orchestrator

Usage: localmcp [command] [options]

Commands:
  start                       Start LocalMCP HTTP server (default)
  stdio                       Run LocalMCP as a local stdio MCP server (stdin/stdout JSON-RPC)
  tray                        Start LocalMCP with lightweight system tray & open browser console
  p2p connect | probe         Connect to a remote Host via P2P UDP hole punching or probe NAT
  signal                      Run lightweight P2P signaling + RFC 5389 UDP STUN rendezvous server
  status | url | stop         Inspect status, print MCP URL, or stop running instance
  update                      Check and apply online self-update from GitHub Releases
  mesh install | uninstall    Install/uninstall localmcp-mesh skill across 28 agent tools
  service install | uninstall Install/uninstall OS login autostart service

Options:
  --port N                    Listening port (default: 8787)
  --root PATH                 Authorized root directory (repeatable via OS path delimiter)
  --secret-key KEY            Custom connection authentication secret key (SECRET_KEY)
  --profile NAME              Isolated instance profile (alias: --instance)
  --lang auto|zh|en|ja|ko|fr|de|es  UI language preference (default: auto)
  --daemon | --foreground     Run in background daemon mode or foreground
  --resume                    Resume using saved .env settings
  --read-only                 Disable write/shell/gui tools
  --full-control              Enable write, shell, screenshot, open, gui, and agent tools
  --local-only                Loopback only (alias for --tunnel local)
  --local-https               Enable HTTPS on the local listening port (auto local CA or custom cert)
  --tls-cert PATH             Custom TLS certificate PEM path for local HTTPS
  --tls-key PATH              Custom TLS private key PEM path for local HTTPS
  --tls-hosts LIST            Comma-separated extra hostnames/IPs for auto-generated local TLS cert
  --tunnel MODE               auto|local|p2p_direct|tunnl_gg|localhost_run|cloudflare_quick|cloudflare_auth|frp_custom|tailscale_funnel
  --tray                      Run lightweight system tray icon (default: enabled on Windows and macOS)
  --no-tray                   Disable system tray icon
  --hide-window               Hide the Windows console window while running
  --hide-task-windows         Hide windows spawned during tasks on Windows (default: enabled)
  --debug                     Enable verbose debug logs (tunnel output, probes, diagnostics)
  --show-task-windows         Show windows spawned during tasks on Windows (run on interactive desktop)
  --open-admin                Open browser management console (/admin) on startup (default: enabled)
  --no-open                   Do not automatically open browser on startup
  --cf-token TOKEN            Cloudflare Tunnel token
  --cf-hostname HOST          Cloudflare custom hostname
  --frp-server HOST           Custom FRP server host
  --frp-port N                Custom FRP server port (default: 7000)
  --frp-token TOKEN           Custom FRP auth token
  --frp-domain DOMAIN         Custom FRP domain
  --ts-authkey KEY            Tailscale auth key
  --ts-hostname NAME          Tailscale node hostname
  --p2p-port N                Pinned P2P UDP listen port (default: 18787)
  --p2p-signal URL            P2P signaling server URL (e.g. http://vps:8790)
  --p2p-stun LIST             Comma-separated STUN servers override
  --p2p-upnp                  Enable UPnP-IGD / NAT-PMP router port mapping
  --p2p-external-host HOST    Manual external WAN IP or DDNS hostname
  --p2p-external-port N       Manual external forwarded UDP port
  -v, --version               Print version
  -h, --help                  Show help
`, core.Version)
}

type multiRootFlag []string

func (m *multiRootFlag) String() string {
	return strings.Join(*m, string(os.PathListSeparator))
}

func (m *multiRootFlag) Set(val string) error {
	for _, part := range strings.Split(val, string(os.PathListSeparator)) {
		if p := strings.TrimSpace(part); p != "" {
			*m = append(*m, p)
		}
	}
	return nil
}

func main() {
	core.ConfigureMemoryProfile()
	core.ConfigureAndroidDNS()
	core.CleanupOldBinary()
	origEnv := os.Environ()
	// Strip macOS LaunchServices -psn_* argument passed when double-clicking a .app bundle.
	args := make([]string, 0, len(os.Args)-1)
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-psn_") {
			continue
		}
		args = append(args, a)
	}
	cmd := "start"
	var flagArgs []string

	// Parse leading subcommand(s)
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "p2p":
			runP2PCmd(args[1:])
			return
		case "signal":
			runSignalCmd(args[1:])
			return
		case "start", "stdio", "tray", "status", "url", "stop", "update":
			cmd = args[0]
			flagArgs = args[1:]
		case "mesh", "service":
			if len(args) > 1 && (args[1] == "install" || args[1] == "uninstall") {
				cmd = args[0] + " " + args[1]
				flagArgs = args[2:]
			} else if len(args) > 1 && (args[1] == "-h" || args[1] == "--help") {
				printHelp()
				return
			} else {
				fmt.Fprintf(os.Stderr, "Error: expected '%s install' or '%s uninstall'\n\n", args[0], args[0])
				printHelp()
				os.Exit(2)
			}
		default:
			fmt.Fprintf(os.Stderr, "Error: unknown command %q\n\n", args[0])
			printHelp()
			os.Exit(2)
		}
	} else {
		flagArgs = args
	}

	fs := flag.NewFlagSet("localmcp", flag.ContinueOnError)
	fs.Usage = printHelp
	port := fs.Int("port", 0, "")
	var rootFlags multiRootFlag
	fs.Var(&rootFlags, "root", "")
	secretKeyFlag := fs.String("secret-key", "", "")
	profile := fs.String("profile", "", "")
	instance := fs.String("instance", "", "")
	langFlag := fs.String("lang", "", "")
	daemonFlag := fs.Bool("daemon", false, "")
	foregroundFlag := fs.Bool("foreground", false, "")
	resumeFlag := fs.Bool("resume", false, "")
	readOnly := fs.Bool("read-only", false, "")
	fullControl := fs.Bool("full-control", false, "")
	localOnly := fs.Bool("local-only", false, "")
	localHTTPS := fs.Bool("local-https", false, "")
	tlsCert := fs.String("tls-cert", "", "")
	tlsKey := fs.String("tls-key", "", "")
	tlsHosts := fs.String("tls-hosts", "", "")
	tunnelMode := fs.String("tunnel", "", "")
	enableTray := fs.Bool("tray", false, "")
	noTray := fs.Bool("no-tray", false, "")
	hideWindowFlag := fs.Bool("hide-window", false, "")
	hideTaskWindowsFlag := fs.Bool("hide-task-windows", false, "")
	showTaskWindowsFlag := fs.Bool("show-task-windows", false, "")
	debugFlag := fs.Bool("debug", false, "")
	openAdmin := fs.Bool("open-admin", false, "")
	noOpen := fs.Bool("no-open", false, "")
	cfToken := fs.String("cf-token", "", "")
	cfHost := fs.String("cf-hostname", "", "")
	frpServer := fs.String("frp-server", "", "")
	frpPort := fs.Int("frp-port", 7000, "")
	frpToken := fs.String("frp-token", "", "")
	frpDomain := fs.String("frp-domain", "", "")
	tsAuthKey := fs.String("ts-authkey", "", "")
	tsHost := fs.String("ts-hostname", "", "")
	p2pPort := fs.Int("p2p-port", 0, "")
	p2pSignal := fs.String("p2p-signal", "", "")
	p2pStun := fs.String("p2p-stun", "", "")
	p2pUpnp := fs.Bool("p2p-upnp", false, "")
	p2pExtHost := fs.String("p2p-external-host", "", "")
	p2pExtPort := fs.Int("p2p-external-port", 0, "")
	showVer := fs.Bool("version", false, "")
	showVerShort := fs.Bool("v", false, "")
	showHelp := fs.Bool("help", false, "")
	showHelpShort := fs.Bool("h", false, "")

	if err := fs.Parse(flagArgs); err != nil {
		os.Exit(2)
	}
	if *showHelp || *showHelpShort {
		printHelp()
		return
	}
	if *showVer || *showVerShort {
		fmt.Println("local-mcp-go", core.Version)
		return
	}

	cwd, _ := os.Getwd()
	workDir := core.ResolvePortableAppDir(cwd)
	if workDir == "" || workDir == "/" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			workDir = home
		}
	}
	if workDir != "" && workDir != cwd {
		_ = os.Chdir(workDir)
	}
	var cliRoots []string
	if len(rootFlags) > 0 {
		cliRoots = core.NormalizeRoots(workDir, rootFlags)
		if len(cliRoots) == 1 {
			cand := cliRoots[0]
			_, hasEnv := os.Stat(filepath.Join(cand, ".env"))
			_, hasArt := os.Stat(filepath.Join(cand, ".mcp-artifacts"))
			if hasEnv == nil || hasArt == nil {
				workDir = cand
			}
		}
	}

	switch cmd {
	case "mesh install":
		res := core.InstallMeshSkills("")
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return

	case "mesh uninstall":
		res := core.UninstallMeshSkills("")
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
		return

	case "service install":
		msg, err := cli.InstallService(workDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
		fmt.Println(msg)
		return

	case "service uninstall":
		msg, err := cli.UninstallService()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
		fmt.Println(msg)
		return

	case "status":
		st, err := cli.ReadRuntimeState(workDir)
		if err != nil {
			fmt.Println("LocalMCP is not running (no state found).")
			return
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Println(string(b))
		return

	case "url":
		st, err := cli.ReadRuntimeState(workDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Not running:", err)
			os.Exit(1)
		}
		if st.PublicMcpURL != "" {
			fmt.Println(appendSecretKey(st.PublicMcpURL, st.SecretKey))
		} else {
			scheme := "http"
			if st.LocalHTTPS {
				scheme = "https"
			}
			fmt.Printf("%s://%s:%d%s?secret-key=%s\n", scheme, st.Host, st.Port, st.McpPath, st.SecretKey)
		}
		return

	case "stop":
		if err := cli.StopRunningInstance(workDir); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
		fmt.Println("LocalMCP stopped.")
		return

	case "update":
		fmt.Printf("Checking for updates (current v%s)...\n", core.Version)
		st := core.CheckSelfUpdate(context.Background())
		if !st.OK {
			fmt.Fprintln(os.Stderr, "Update check failed:", st.Error)
			os.Exit(1)
		}
		if !st.HasUpdate {
			fmt.Printf("Already up to date (v%s, latest v%s).\n", st.CurrentVersion, st.LatestVersion)
			return
		}
		if !st.CanSelfUpdate || st.DownloadURL == "" {
			fmt.Printf("New version v%s available, but no matching binary asset found. Download manually: %s\n", st.LatestVersion, st.ReleaseURL)
			return
		}
		fmt.Printf("Downloading %s (v%s)...\n", st.AssetName, st.LatestVersion)
		if err := core.DownloadAndSwapBinary(context.Background(), st.DownloadURL, st.ChecksumURL, st.AssetName, ""); err != nil {
			fmt.Fprintln(os.Stderr, "Self-update failed:", err)
			os.Exit(1)
		}
		fmt.Printf("Successfully updated to v%s! Please restart localmcp.\n", st.LatestVersion)
		return
	}

	if *daemonFlag && *foregroundFlag {
		fmt.Fprintln(os.Stderr, "Error: conflicting options --daemon and --foreground")
		os.Exit(2)
	}
	if *readOnly && *fullControl {
		fmt.Fprintln(os.Stderr, "Error: conflicting options --read-only and --full-control")
		os.Exit(2)
	}
	if *hideTaskWindowsFlag && *showTaskWindowsFlag {
		fmt.Fprintln(os.Stderr, "Error: conflicting options --hide-task-windows and --show-task-windows")
		os.Exit(2)
	}
	if *langFlag != "" {
		normLang := i18n.NormalizeSetting(*langFlag)
		if normLang == "" {
			fmt.Fprintf(os.Stderr, "Error: --lang must be auto|%s\n", strings.Join(i18n.SupportedCodes(), "|"))
			os.Exit(2)
		}
		_ = os.Setenv("LOCALMCP_UI_LANGUAGE", normLang)
		_ = os.Setenv("UI_LANGUAGE", normLang)
		i18n.SetDefault(normLang)
	}
	_ = *resumeFlag

	// Daemon mode: re-exec self in background with --foreground --no-open
	if *daemonFlag && (cmd == "start" || cmd == "tray") {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			os.Exit(1)
		}
		childArgs := make([]string, 0, len(os.Args))
		for _, a := range os.Args[1:] {
			if a == "--daemon" || a == "-daemon" {
				continue
			}
			childArgs = append(childArgs, a)
		}
		childArgs = append(childArgs, "--foreground", "--no-open", "--hide-window")
		c := core.HideWindow(exec.Command(exe, childArgs...))
		c.Dir = workDir
		c.Env = os.Environ()
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "Error starting daemon:", err)
			os.Exit(1)
		}
		fmt.Printf("LocalMCP started in background (PID %d)\n", c.Process.Pid)
		return
	}

	// Start or Tray mode
	if cmd == "tray" {
		*enableTray = true
		*openAdmin = true
	}
	if (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && (cmd == "start" || cmd == "tray") && !*noTray {
		*enableTray = true
	}

	overrides := make(map[string]string)
	prof := *profile
	if prof == "" {
		prof = *instance
	}
	if prof != "" {
		overrides["LOCALMCP_INSTANCE_ID"] = prof
	}
	if *port > 0 {
		overrides["PORT"] = fmt.Sprintf("%d", *port)
	}
	if len(cliRoots) > 0 {
		overrides["LOCAL_CONTROL_ROOTS"] = strings.Join(cliRoots, string(os.PathListSeparator))
	}
	if sk := strings.TrimSpace(*secretKeyFlag); sk != "" {
		overrides["SECRET_KEY"] = sk
	}
	if *langFlag != "" {
		if normLang := i18n.NormalizeSetting(*langFlag); normLang != "" {
			overrides["UI_LANGUAGE"] = normLang
		}
	}
	if *localOnly || *tunnelMode == "local" {
		overrides["CONNECTION_MODE"] = "local"
		overrides["TUNNEL_MODE"] = "local"
	} else if *tunnelMode != "" {
		overrides["CONNECTION_MODE"] = "tunnel"
		overrides["TUNNEL_MODE"] = *tunnelMode
	}
	if *localHTTPS || (strings.TrimSpace(*tlsCert) != "" && strings.TrimSpace(*tlsKey) != "") {
		overrides["LOCAL_HTTPS"] = "1"
	}
	if strings.TrimSpace(*tlsCert) != "" {
		overrides["LOCAL_TLS_CERT"] = strings.TrimSpace(*tlsCert)
	}
	if strings.TrimSpace(*tlsKey) != "" {
		overrides["LOCAL_TLS_KEY"] = strings.TrimSpace(*tlsKey)
	}
	if strings.TrimSpace(*tlsHosts) != "" {
		overrides["LOCAL_TLS_HOSTS"] = strings.TrimSpace(*tlsHosts)
	}
	if *cfToken != "" {
		overrides["CF_TUNNEL_TOKEN"] = strings.TrimSpace(*cfToken)
	}
	if *cfHost != "" {
		overrides["CF_TUNNEL_HOSTNAME"] = strings.TrimSpace(*cfHost)
	}
	if *frpServer != "" {
		overrides["FRP_SERVER_ADDR"] = strings.TrimSpace(*frpServer)
	}
	if *frpPort != 7000 && *frpPort > 0 {
		overrides["FRP_SERVER_PORT"] = fmt.Sprintf("%d", *frpPort)
	}
	if *frpToken != "" {
		overrides["FRP_AUTH_TOKEN"] = strings.TrimSpace(*frpToken)
	}
	if *frpDomain != "" {
		overrides["FRP_CUSTOM_DOMAIN"] = strings.TrimSpace(*frpDomain)
	}
	if *tsAuthKey != "" {
		overrides["TS_AUTHKEY"] = strings.TrimSpace(*tsAuthKey)
	}
	if *tsHost != "" {
		overrides["TS_HOSTNAME"] = strings.TrimSpace(*tsHost)
	}
	if *p2pPort > 0 {
		overrides["P2P_PORT"] = fmt.Sprintf("%d", *p2pPort)
	}
	if *p2pSignal != "" {
		overrides["P2P_SIGNAL_URL"] = strings.TrimSpace(*p2pSignal)
	}
	if *p2pStun != "" {
		overrides["P2P_STUN_SERVERS"] = strings.TrimSpace(*p2pStun)
	}
	if *p2pUpnp {
		overrides["P2P_UPNP"] = "1"
	}
	if *p2pExtHost != "" {
		overrides["P2P_EXTERNAL_HOST"] = strings.TrimSpace(*p2pExtHost)
	}
	if *p2pExtPort > 0 {
		overrides["P2P_EXTERNAL_PORT"] = fmt.Sprintf("%d", *p2pExtPort)
	}
	if *hideTaskWindowsFlag {
		overrides["HIDE_TASK_WINDOWS"] = "1"
	} else if *showTaskWindowsFlag {
		overrides["HIDE_TASK_WINDOWS"] = "0"
	}
	if *readOnly {
		overrides["ALLOW_WRITES"] = "0"
		overrides["ALLOW_SHELL"] = "0"
		overrides["ALLOW_UNSAFE_SHELL"] = "0"
		overrides["ALLOW_OPEN"] = "0"
		overrides["ALLOW_APPLESCRIPT"] = "0"
		overrides["ALLOW_GUI"] = "0"
		overrides["ALLOW_AGENTS"] = "0"
	} else if *fullControl {
		overrides["ALLOW_WRITES"] = "1"
		overrides["ALLOW_SHELL"] = "1"
		overrides["ALLOW_UNSAFE_SHELL"] = "1"
		overrides["ALLOW_SCREENSHOT"] = "1"
		overrides["ALLOW_OPEN"] = "1"
		overrides["ALLOW_GUI"] = "1"
		overrides["ALLOW_AGENTS"] = "1"
	}

	if *debugFlag {
		overrides["LOCAL_MCP_DEBUG"] = "1"
	}
	if os.Getenv("LOCALMCP_RUNTIME_DIR") == "" {
		overrides["LOCALMCP_RUNTIME_DIR"] = workDir
	}
	envPathCandidate := filepath.Join(workDir, ".env")
	if customEnv := strings.TrimSpace(os.Getenv("DOTENV_CONFIG_PATH")); customEnv != "" {
		if filepath.IsAbs(customEnv) {
			envPathCandidate = customEnv
		} else {
			envPathCandidate = filepath.Join(workDir, customEnv)
		}
	}
	if _, err := os.Stat(envPathCandidate); os.IsNotExist(err) {
		for k, v := range core.FirstRunPortableDefaults(workDir, *readOnly, *localOnly || *tunnelMode == "local") {
			if _, exists := overrides[k]; !exists && os.Getenv(k) == "" {
				overrides[k] = v
			}
		}
	}

	cfg := core.NewRuntimeConfigWithOverrides(workDir, overrides)

	// Local stdio MCP server mode (stdin/stdout JSON-RPC 2.0, zero HTTP ports, zero stdout logs)
	if cmd == "stdio" {
		srv := server.New(cfg)
		defer srv.Close()
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "[local-mcp-go] stdio error:", err)
			os.Exit(1)
		}
		return
	}

	// Ensure initial .env exists (or save CLI-provided overrides) so config persists across restarts
	if _, err := os.Stat(cfg.State().EnvFilePath); os.IsNotExist(err) || len(overrides) > 0 {
		_ = cfg.PersistToEnv()
	}
	srv := server.New(cfg)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	var restartRequested atomic.Bool
	var shutdownRequested atomic.Bool
	core.SetRestartHook(func() {
		if shutdownRequested.Load() {
			return
		}
		if restartRequested.CompareAndSwap(false, true) {
			time.Sleep(350 * time.Millisecond)
			cancel()
		}
	})
	core.SetShutdownHook(func() {
		if shutdownRequested.CompareAndSwap(false, true) {
			restartRequested.Store(false)
			time.Sleep(200 * time.Millisecond)
			cancel()
		}
	})

	// Start HTTP server immediately; start configured tunnel asynchronously so
	// port 8787 and /admin are reachable right away without blocking on network/tunnel setup.
	var cleanupOnce sync.Once
	cleanupResources := func() {
		cleanupOnce.Do(func() {
			srv.Tunnel.Stop()
			srv.Close()
			cli.ClearRuntimeState(workDir)
		})
	}
	defer cleanupResources()
	st := cfg.State()
	tMode := st.TunnelMode
	if st.ConnectionMode == "local" {
		tMode = "local"
	}

	localBase := fmt.Sprintf("http://%s:%d", st.Host, st.Port)
	adminURL := localBase + "/admin?secret-key=" + st.SecretKey
	writeRuntime := func() {
		cs := cfg.State()
		_ = cli.WriteRuntimeState(workDir, cli.RuntimeState{
			PID:          os.Getpid(),
			Port:         cs.Port,
			Host:         cs.Host,
			McpPath:      cs.McpPath,
			LocalHTTPS:   cs.LocalHTTPS,
			DeviceID:     cs.DeviceID,
			SecretKey:    cs.SecretKey,
			PublicMcpURL: cs.PublicMcpURL,
			AdminURL:     adminURL,
			TunnelMode:   func() string { if cs.ConnectionMode == "local" { return "local" }; return cs.TunnelMode }(),
			StartedAt:    time.Now().UTC().Format(time.RFC3339),
		})
	}
	printBanner := func() {
		cs := cfg.State()
		base := fmt.Sprintf("http://%s:%d", cs.Host, cs.Port)
		mcpScheme := "http"
		if cs.LocalHTTPS {
			mcpScheme = "https"
		}
		curMcpURL := fmt.Sprintf("%s://%s:%d%s?secret-key=%s", mcpScheme, cs.Host, cs.Port, cs.McpPath, cs.SecretKey)
		if cs.PublicMcpURL != "" {
			curMcpURL = appendSecretKey(cs.PublicMcpURL, cs.SecretKey)
		}
		curAdminURL := base + "/admin?secret-key=" + cs.SecretKey
		if cs.LocalHTTPS {
			fmt.Printf("LocalMCP Go v%s listening on %s (HTTP + HTTPS)\n", cs.Version, base)
		} else {
			fmt.Printf("LocalMCP Go v%s listening on %s\n", cs.Version, base)
		}
		fmt.Printf("  Device ID:        %s\n", cs.DeviceID)
		fmt.Printf("  MCP Endpoint:     %s\n", curMcpURL)
		fmt.Printf("  Admin Console:    %s\n", curAdminURL)
	}

	core.SetWindowVisibilityHook(func(hidden bool) {
		visible, allocated := core.SetConsoleWindowVisible(!hidden)
		if visible && allocated {
			printBanner()
		}
	})
	if *hideWindowFlag || st.HideWindow || (runtime.GOOS == "windows" && !*debugFlag) {
		core.SetConsoleWindowVisible(false)
	}

	shouldOpen := *openAdmin || (st.AutoOpenBrowser && !*noOpen && !core.IsAndroidRuntime())
	srv.Tunnel.SetOnStateChange(func(_ core.TunnelSnapshot) {
		writeRuntime()
	})
	onServerReady := func(_ string) {
		writeRuntime()
		printBanner()
		if shouldOpen {
			tray.MarkAdminOpened()
			go func() {
				_ = tools.OpenInOS(adminURL)
			}()
		}
		if tMode != "" && tMode != "local" {
			pick := func(cliVal, envVal string) string {
				if strings.TrimSpace(cliVal) != "" {
					return strings.TrimSpace(cliVal)
				}
				return envVal
			}
			effFrpPort := st.FRPServerPort
			if effFrpPort <= 0 || *frpPort != 7000 {
				effFrpPort = *frpPort
			}
			effP2PPort := st.P2PPort
			if *p2pPort > 0 {
				effP2PPort = *p2pPort
			}
			effP2PExtPort := st.P2PExternalPort
			if *p2pExtPort > 0 {
				effP2PExtPort = *p2pExtPort
			}
			tunnelOpts := core.TunnelOptions{
				Mode:            tMode,
				CFToken:         pick(*cfToken, st.CFTunnelToken),
				CFHostname:      pick(*cfHost, st.CFTunnelHostname),
				FRPServer:       pick(*frpServer, st.FRPServerAddr),
				FRPPort:         effFrpPort,
				FRPToken:        pick(*frpToken, st.FRPAuthToken),
				FRPDomain:       pick(*frpDomain, st.FRPCustomDomain),
				TSAuthKey:       pick(*tsAuthKey, st.TSAuthKey),
				TSHostname:      pick(*tsHost, st.TSHostname),
				P2PPort:         effP2PPort,
				P2PSignalURL:    pick(*p2pSignal, st.P2PSignalURL),
				P2PSTUNServers:  pick(*p2pStun, st.P2PSTUNServers),
				P2PUPnP:         *p2pUpnp || st.P2PUPnP,
				P2PExternalHost: pick(*p2pExtHost, st.P2PExternalHost),
				P2PExternalPort: effP2PExtPort,
			}
			go func() {
				if ctx.Err() != nil {
					return
				}
				fmt.Printf("  Tunnel (%s): starting in background...\n", tMode)
				_, err := srv.Tunnel.Start(ctx, tunnelOpts)
				if err != nil {
					if ctx.Err() == nil {
						fmt.Fprintf(os.Stderr, "[local-mcp-go] Tunnel (%s) warning: %v (continuing locally)\n", tMode, err)
					}
					return
				}
				writeRuntime()
			}()
		}
	}
	if *enableTray {
		go func() {
			if err := srv.StartWithReady(ctx, onServerReady); err != nil {
				fmt.Fprintln(os.Stderr, "[local-mcp-go] Server error:", err)
				cancel()
			}
		}()
		trayCfg := tray.Config{
			Tooltip:        fmt.Sprintf("Claude Bridge MCP (%s)", st.DeviceID),
			AdminURL:       func() string { return localBase + "/admin?secret-key=" + cfg.State().SecretKey },
			HasActiveAdmin: srv.UIRouter.HasActiveAdminClients,
			ConnectorMcpURL: func() string {
				cs := cfg.State()
				if cs.PublicMcpURL != "" {
					return appendSecretKey(cs.PublicMcpURL, cs.SecretKey)
				}
				scheme := "http"
				if cs.LocalHTTPS {
					scheme = "https"
				}
				return fmt.Sprintf("%s://%s:%d%s?secret-key=%s", scheme, cs.Host, cs.Port, cs.McpPath, cs.SecretKey)
			},
			IsHideTaskWindows: func() bool { return cfg.State().HideTaskWindows },
			OnToggleTaskWindows: func() {
				cfg.UpdateState(func(s *core.ConfigState) {
					s.HideTaskWindows = !s.HideTaskWindows
				})
				_ = cfg.PersistToEnv()
			},
			OnQuit:            cancel,
			OnBeforeTerminate: cleanupResources,
			ShowDockIcon:      detectShowDockIcon(*hideWindowFlag),
		}
		if runtime.GOOS != "windows" {
			trayCfg.IsWindowVisible = core.IsConsoleWindowVisible
			trayCfg.OnToggleWindow = func() {
				nextHidden := core.IsConsoleWindowVisible()
				visible, allocated := core.SetConsoleWindowVisible(!nextHidden)
				if visible && allocated {
					printBanner()
				}
				cfg.UpdateState(func(s *core.ConfigState) {
					s.HideWindow = nextHidden
				})
				_ = cfg.PersistToEnv()
			}
		}
		tray.Run(ctx, trayCfg)
	} else {
		if err := srv.StartWithReady(ctx, onServerReady); err != nil {
			fmt.Fprintln(os.Stderr, "[local-mcp-go] Server error:", err)
			os.Exit(1)
		}
	}

	if restartRequested.Load() {
		srv.Tunnel.Stop()
		cli.ClearRuntimeState(workDir)
		exe, err := os.Executable()
		if err == nil && exe != "" {
			exe = strings.TrimSuffix(exe, ".old")
			// Re-launch using saved .env state so /admin updates (port, secret key, roots, permissions) take effect.
			childArgs := []string{cmd, "--no-open"}
			if *enableTray && cmd != "tray" {
				childArgs = append(childArgs, "--tray")
			}
			if *noTray {
				childArgs = append(childArgs, "--no-tray")
			}
			if *foregroundFlag {
				childArgs = append(childArgs, "--foreground")
			}
			if *debugFlag {
				childArgs = append(childArgs, "--debug")
			}
			if *hideWindowFlag || (runtime.GOOS == "windows" && !*debugFlag) {
				childArgs = append(childArgs, "--hide-window")
			}
			if prof != "" {
				childArgs = append(childArgs, "--profile", prof)
			}
			if *langFlag != "" {
				childArgs = append(childArgs, "--lang", *langFlag)
			}
			hideOnRestart := (runtime.GOOS == "windows" && !*debugFlag) || cfg.State().HideWindow || *hideWindowFlag
			pid, err := core.StartRestartProcess(exe, childArgs, workDir, origEnv, hideOnRestart)
			if err != nil {
				fmt.Fprintln(os.Stderr, "[local-mcp-go] Restart failed:", err)
				os.Exit(1)
			}
			fmt.Printf("[local-mcp-go] Restarted with new process (PID %d)\n", pid)
		}
	}
}

func appendSecretKey(rawURL, key string) string {
	if strings.Contains(rawURL, "?") {
		return rawURL + "&secret-key=" + key
	}
	return rawURL + "?secret-key=" + key
}
