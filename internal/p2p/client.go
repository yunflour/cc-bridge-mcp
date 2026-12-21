package p2p

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// DialConfig configures a P2P Client connection to a remote LocalMCP Host.
type DialConfig struct {
	Target      string   // "ip:port", "ddns:port", deviceID, or "localmcp-p2p://..."
	SecretKey   string   // Host's SECRET_KEY
	SignalURL   string   // optional signaling server URL (auto-populated if Target is localmcp-p2p://)
	STUNServers []string // optional STUN server override
	Timeout     time.Duration
}

// Client manages an active encrypted P2P UDP session to a remote LocalMCP Host.
type Client struct {
	Session    *Session
	LocalNAT   STUNProbeResult
	RemoteDesc PeerDescriptor
	conn       *net.UDPConn
	cancel     context.CancelFunc
	closeOnce  sync.Once
}

// Dial establishes an encrypted P2P UDP session using Direct IP/DDNS and/or Signaling-coordinated
// simultaneous UDP hole punching (Happy-Eyeballs + Symmetric NAT stride spray).
func Dial(parent context.Context, cfg DialConfig) (*Client, error) {
	if strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, errors.New("secret key is required")
	}
	target := strings.TrimSpace(cfg.Target)
	signalURL := strings.TrimSpace(cfg.SignalURL)
	directAddr := ""
	deviceID := ""

	if dID, sURL, dAddr, ok := ParseConnectURI(target); ok {
		deviceID = dID
		if signalURL == "" {
			signalURL = sURL
		}
		directAddr = dAddr
	} else if _, _, err := net.SplitHostPort(target); err == nil {
		directAddr = target
	} else {
		deviceID = target
	}

	if directAddr == "" && (signalURL == "" || deviceID == "") {
		return nil, errors.New("provide either --target host:port (direct) or --target <deviceId> --signal <url> (hole punch)")
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	kp, err := GenerateKeyPair()
	if err != nil {
		return nil, err
	}

	var sidBuf [8]byte
	if _, err := rand.Read(sidBuf[:]); err != nil {
		return nil, err
	}
	sessionID := binary.LittleEndian.Uint64(sidBuf[:])
	if sessionID == 0 {
		sessionID = 1
	}

	conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: 0})
	if err != nil {
		return nil, fmt.Errorf("bind client udp socket: %w", err)
	}
	localPort := conn.LocalAddr().(*net.UDPAddr).Port

	var stunRes STUNProbeResult
	var targets []*net.UDPAddr
	kinds := make(map[string]CandidateKind)
	var remoteDesc PeerDescriptor
	var punchAtMs int64

	// Add direct IP/DDNS candidate first (Tier 0a/0b)
	if directAddr != "" {
		if ua, err := resolveUDPAddrNoFakeIP(ctx, directAddr); err == nil {
			targets = append(targets, ua)
			if ua.IP.IsLoopback() || ua.IP.IsPrivate() {
				kinds[ua.String()] = CandLAN
			} else {
				kinds[ua.String()] = CandManual
			}
		}
	}

	// If signaling is configured, probe STUN and exchange candidates for simultaneous UDP hole punching
	if signalURL != "" && deviceID != "" {
		pctx, pcancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		stunRes = ProbeSTUNOnConn(pctx, conn, cfg.STUNServers)
		pcancel()

		myCands := GatherCandidates(ctx, localPort, stunRes, nil, "", 0)
		myDesc := PeerDescriptor{
			NATType:    stunRes.NATType,
			PortStride: stunRes.PortStride,
			PubKey:     EncodePubKey(kp.Public),
			Candidates: myCands,
		}
		sc := NewSignalClient(signalURL)
		resp, err := sc.Connect(ctx, SignalConnectReq{
			DeviceID:  deviceID,
			RoomHash:  DeriveRoomHash(deviceID, cfg.SecretKey),
			SessionID: sessionID,
			Client:    myDesc,
		})
		if err != nil {
			if len(targets) == 0 {
				_ = conn.Close()
				return nil, fmt.Errorf("signaling connect failed: %w", err)
			}
		} else {
			remoteDesc = resp.Host
			punchAtMs = resp.PunchAtMs
			sigTargets, sigKinds := ExpandPunchTargets(resp.Host)
			seen := make(map[string]struct{}, len(targets))
			for _, t := range targets {
				seen[t.String()] = struct{}{}
			}
			for _, t := range sigTargets {
				k := t.String()
				if _, ok := seen[k]; !ok {
					seen[k] = struct{}{}
					targets = append(targets, t)
					kinds[k] = sigKinds[k]
				}
			}
		}
	}

	if len(targets) == 0 {
		_ = conn.Close()
		return nil, errors.New("no reachable UDP candidate addresses")
	}

	// Wait briefly for synchronized punch start if signaling requested it
	if punchAtMs > 0 {
		wait := time.Until(time.UnixMilli(punchAtMs))
		if wait > 0 && wait <= time.Second {
			select {
			case <-ctx.Done():
				_ = conn.Close()
				return nil, ctx.Err()
			case <-time.After(wait):
			}
		}
	}

	// Happy-Eyeballs UDP hole-punch race: send authenticated PUNCH_SYN to all candidates until PUNCH_ACK arrives
	synPkt := EncodePunchPacket(PktPunchSyn, sessionID, kp.Public, cfg.SecretKey)
	type punchWin struct {
		from      *net.UDPAddr
		remotePub [32]byte
	}
	winCh := make(chan punchWin, 1)
	stopPunch := make(chan struct{})

	// Sender goroutine
	go func() {
		ticker := time.NewTicker(140 * time.Millisecond)
		defer ticker.Stop()
		for {
			for _, t := range targets {
				_, _ = conn.WriteToUDP(synPkt, t)
			}
			select {
			case <-stopPunch:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	// Reader goroutine for handshake phase
	go func() {
		buf := make([]byte, 2048)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				select {
				case <-stopPunch:
					return
				case <-ctx.Done():
					return
				default:
					continue
				}
			}
			kind, sid, remotePub, ok := DecodePunchPacket(buf[:n], cfg.SecretKey)
			if !ok || kind != PktPunchAck || sid != sessionID {
				continue
			}
			select {
			case winCh <- punchWin{from: from, remotePub: remotePub}:
			default:
			}
			return
		}
	}()

	var winner punchWin
	select {
	case winner = <-winCh:
		close(stopPunch)
	case <-ctx.Done():
		close(stopPunch)
		_ = conn.Close()
		return nil, fmt.Errorf("p2p hole punch timed out (%d candidates tried, local NAT=%s)", len(targets), stunRes.NATType)
	}

	_ = conn.SetReadDeadline(time.Time{})

	// Send one final PUNCH_SYN directly to the winning address to ensure Host has our exact source addr
	_, _ = conn.WriteToUDP(synPkt, winner.from)

	pc, err := NewPeerCipher(sessionID, false, kp.Private, winner.remotePub, cfg.SecretKey)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}

	route := ClassifyRoute(winner.from, kinds[winner.from.String()])
	sessCtx, sessCancel := context.WithCancel(parent)
	sess := NewSession(sessionID, false, route, pc, conn.LocalAddr(), winner.from, func(d []byte, r *net.UDPAddr) error {
		_, err := conn.WriteToUDP(d, r)
		return err
	})

	c := &Client{
		Session:    sess,
		LocalNAT:   stunRes,
		RemoteDesc: remoteDesc,
		conn:       conn,
		cancel:     sessCancel,
	}

	go func() {
		defer c.Close()
		buf := make([]byte, 2048)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < wireHeaderLen || buf[0] != WireMagic0 || buf[1] != WireMagic1 || buf[2] != PktEncrypted {
				continue
			}
			pkt := make([]byte, n)
			copy(pkt, buf[:n])
			_ = sess.HandlePacket(pkt, from)
		}
	}()

	go func() {
		select {
		case <-sessCtx.Done():
			_ = c.Close()
		case <-sess.Done():
			_ = c.Close()
		}
	}()

	return c, nil
}

// Close terminates the P2P Client session and underlying UDP socket.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		if c.Session != nil {
			_ = c.Session.Close()
		}
		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
	return nil
}

// HTTPClient returns an *http.Client whose TCP transport dials streams directly over the P2P UDP session.
func (c *Client) HTTPClient() *http.Client {
	tr := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return c.Session.OpenStream()
		},
		MaxIdleConns:        8,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  false,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: 60 * time.Second}
}

// ServeLocalBridge binds a local TCP loopback listener (e.g. "127.0.0.1:18788") and tunnels every
// incoming connection over the encrypted P2P UDP session to the remote LocalMCP HTTP server.
func (c *Client) ServeLocalBridge(ctx context.Context, listenAddr string, onReady func(addr string)) error {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = "127.0.0.1:18788"
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	defer ln.Close()

	if onReady != nil {
		onReady(ln.Addr().String())
	}

	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-c.Session.Done():
			_ = ln.Close()
		}
	}()

	for {
		localConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || c.Session.IsClosed() {
				return nil
			}
			return err
		}
		go func(lc net.Conn) {
			defer lc.Close()
			stream, err := c.Session.OpenStream()
			if err != nil {
				return
			}
			defer stream.Close()

			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(stream, lc)
				_ = stream.Close()
			}()
			go func() {
				defer wg.Done()
				_, _ = io.Copy(lc, stream)
				if tc, ok := lc.(*net.TCPConn); ok {
					_ = tc.CloseWrite()
				}
			}()
			wg.Wait()
		}(localConn)
	}
}

// ServeStdioBridge bridges newline-delimited JSON-RPC MCP stdio (r/w) directly to the remote Host's /mcp endpoint over P2P.
func (c *Client) ServeStdioBridge(ctx context.Context, mcpPath, secretKey string, r io.Reader, w io.Writer) error {
	if strings.TrimSpace(mcpPath) == "" {
		mcpPath = "/mcp"
	}
	httpClient := c.HTTPClient()
	endpoint := "http://p2p.local" + mcpPath
	var sessionID string

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-LocalMCP-Secret", secretKey)
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return err
		}
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 {
			if _, err := w.Write(append(trimmed, '\n')); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}
