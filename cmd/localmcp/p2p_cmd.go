package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/x500x/local-mcp-go/internal/p2p"
)

func runSignalCmd(args []string) {
	fs := flag.NewFlagSet("localmcp signal", flag.ExitOnError)
	listenAddr := fs.String("listen", ":8790", "HTTP signaling listen address")
	udpPort := fs.Int("udp-port", 3478, "Built-in RFC 5389 UDP STUN port (0 to disable)")
	_ = fs.Parse(args)

	stunAddr := ""
	if *udpPort > 0 {
		stunAddr = fmt.Sprintf(":%d", *udpPort)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	srv := p2p.NewSignalServer(*listenAddr, stunAddr)
	err := srv.Start(ctx, func(httpAddr, actualSTUN string) {
		fmt.Printf("LocalMCP P2P Signaling Server listening on http://%s\n", httpAddr)
		if actualSTUN != "" {
			fmt.Printf("  Built-in UDP STUN responder listening on %s\n", actualSTUN)
		}
		fmt.Println("  Press Ctrl+C to stop.")
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Signal server error:", err)
		os.Exit(1)
	}
}

func runP2PCmd(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(`Usage: localmcp p2p <subcommand> [options]

Subcommands:
  connect    Punch a direct encrypted P2P UDP tunnel to a remote LocalMCP Host
             and expose a local HTTP/MCP bridge (or stdio MCP server)
  probe      Probe local NAT type, port stride, STUN external address, and UPnP

Examples:
  # Direct IP / LAN / DDNS P2P (zero signaling):
  localmcp p2p connect --target 192.168.1.20:18787 --secret-key <KEY>

  # WAN NAT Hole Punching via self-hosted signaling server:
  localmcp p2p connect --target <DEVICE_ID> --signal http://vps:8790 --secret-key <KEY>

  # Connect using a copied localmcp-p2p:// URI and expose as stdio MCP:
  localmcp p2p connect --target "localmcp-p2p://..." --secret-key <KEY> --stdio

  # Diagnose local NAT type & external UDP endpoint:
  localmcp p2p probe --upnp
`)
		return
	}

	switch args[0] {
	case "probe":
		runP2PProbe(args[1:])
	case "connect":
		runP2PConnect(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "Error: unknown p2p subcommand %q (expected 'connect' or 'probe')\n", args[0])
		os.Exit(2)
	}
}

func runP2PProbe(args []string) {
	fs := flag.NewFlagSet("localmcp p2p probe", flag.ExitOnError)
	port := fs.Int("port", 0, "Local UDP port to test (0 = ephemeral)")
	stunRaw := fs.String("stun", "", "Comma-separated STUN servers override")
	tryUPnP := fs.Bool("upnp", false, "Also test UPnP-IGD / NAT-PMP router port mapping")
	_ = fs.Parse(args)

	var stunServers []string
	if strings.TrimSpace(*stunRaw) != "" {
		for _, s := range strings.Split(*stunRaw, ",") {
			if t := strings.TrimSpace(s); t != "" {
				stunServers = append(stunServers, t)
			}
		}
	}

	conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: *port})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Bind UDP error:", err)
		os.Exit(1)
	}
	defer conn.Close()
	localPort := conn.LocalAddr().(*net.UDPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	stunRes := p2p.ProbeSTUNOnConn(ctx, conn, stunServers)
	var upnpMap *p2p.PortMapping
	var upnpErr string
	if *tryUPnP {
		if m, err := p2p.TryAutoPortMap(ctx, localPort, 300); err == nil {
			upnpMap = m
			defer func() { _ = m.Delete(context.Background()) }()
		} else {
			upnpErr = err.Error()
		}
	}
	cands := p2p.GatherCandidates(ctx, localPort, stunRes, upnpMap, "", 0)

	out := map[string]any{
		"localUdpPort": localPort,
		"natType":      stunRes.NATType,
		"externalAddr": stunRes.ExternalAddr,
		"portStride":   stunRes.PortStride,
		"stunSamples":  stunRes.Samples,
		"stunServers":  stunRes.ServersUsed,
		"stunError":    stunRes.Error,
		"upnpMapping":  upnpMap,
		"upnpError":    upnpErr,
		"candidates":   cands,
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
}

func runP2PConnect(args []string) {
	fs := flag.NewFlagSet("localmcp p2p connect", flag.ExitOnError)
	target := fs.String("target", "", "Remote host:port, deviceId, or localmcp-p2p:// URI")
	secretKey := fs.String("secret-key", "", "Remote Host SECRET_KEY")
	signalURL := fs.String("signal", "", "Signaling server URL (e.g. http://vps:8790)")
	stunRaw := fs.String("stun", "", "Comma-separated STUN servers override")
	listenAddr := fs.String("listen", "127.0.0.1:18788", "Local loopback HTTP/MCP bridge listen address")
	stdioMode := fs.Bool("stdio", false, "Bridge as a local stdio MCP server instead of HTTP listener")
	mcpPath := fs.String("mcp-path", "/mcp", "Remote MCP HTTP path (used in --stdio mode)")
	timeoutSec := fs.Int("timeout", 15, "Hole-punching timeout in seconds")
	_ = fs.Parse(args)

	if strings.TrimSpace(*target) == "" || strings.TrimSpace(*secretKey) == "" {
		fmt.Fprintln(os.Stderr, "Error: --target and --secret-key are required")
		os.Exit(2)
	}

	var stunServers []string
	if strings.TrimSpace(*stunRaw) != "" {
		for _, s := range strings.Split(*stunRaw, ",") {
			if t := strings.TrimSpace(s); t != "" {
				stunServers = append(stunServers, t)
			}
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if !*stdioMode {
		fmt.Printf("Connecting via P2P UDP to %s...\n", *target)
	}
	client, err := p2p.Dial(ctx, p2p.DialConfig{
		Target:      *target,
		SecretKey:   *secretKey,
		SignalURL:   *signalURL,
		STUNServers: stunServers,
		Timeout:     time.Duration(*timeoutSec) * time.Second,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "P2P connect failed:", err)
		os.Exit(1)
	}
	defer client.Close()

	if *stdioMode {
		if err := client.ServeStdioBridge(ctx, *mcpPath, *secretKey, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
			fmt.Fprintln(os.Stderr, "P2P stdio bridge error:", err)
			os.Exit(1)
		}
		return
	}

	err = client.ServeLocalBridge(ctx, *listenAddr, func(addr string) {
		fmt.Printf("P2P Direct Tunnel Connected! (route=%s, remote=%s)\n", client.Session.Route, client.Session.RemoteAddr())
		fmt.Printf("  Local MCP Bridge:  http://%s%s?secret-key=%s\n", addr, *mcpPath, *secretKey)
		fmt.Printf("  Local Admin UI:    http://%s/admin?secret-key=%s\n", addr, *secretKey)
		fmt.Println("  Press Ctrl+C to disconnect.")
	})
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "P2P local bridge error:", err)
		os.Exit(1)
	}
}
