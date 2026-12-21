package p2p

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultP2PPort is the default pinned UDP port for P2P direct connections.
const DefaultP2PPort = 18787

// HostConfig configures a P2P Host attached to a local LocalMCP HTTP server.
type HostConfig struct {
	DeviceID     string
	SecretKey    string
	LocalHTTPPort int
	ListenPort   int      // 0 => try DefaultP2PPort then ephemeral
	SignalURL    string   // optional signaling server URL (e.g. http://vps:8790)
	STUNServers  []string // optional override; defaults to DefaultSTUNServers
	EnableUPnP   bool     // opt-in UPnP-IGD / NAT-PMP router port mapping
	ExternalHost string   // optional manual WAN IP or DDNS hostname
	ExternalPort int      // optional manual forwarded external port
}

// PeerInfo summarizes an active P2P peer session.
type PeerInfo struct {
	SessionID  uint64 `json:"sessionId"`
	RemoteAddr string `json:"remoteAddr"`
	Route      string `json:"route"`
	RTTMs      int64  `json:"rttMs"`
	ConnectedAt string `json:"connectedAt"`
}

// HostSnapshot describes the live state of a running P2P Host for UI / CLI inspection.
type HostSnapshot struct {
	Running      bool        `json:"running"`
	DeviceID     string      `json:"deviceId"`
	ListenPort   int         `json:"listenPort"`
	NATType      NATType     `json:"natType"`
	PortStride   int         `json:"portStride,omitempty"`
	ExternalAddr string      `json:"externalAddr,omitempty"`
	UPnPAddr     string      `json:"upnpAddr,omitempty"`
	SignalURL    string      `json:"signalUrl,omitempty"`
	SignalOnline bool        `json:"signalOnline"`
	SignalError  string      `json:"signalError,omitempty"`
	ConnectURI   string      `json:"connectUri,omitempty"`
	Candidates   []Candidate `json:"candidates,omitempty"`
	Peers        []PeerInfo  `json:"peers,omitempty"`
}

// Host accepts direct and hole-punched encrypted P2P UDP sessions and forwards streams to localhost:<LocalHTTPPort>.
type Host struct {
	cfg     HostConfig
	keyPair *KeyPair
	conn    *net.UDPConn
	cancel  context.CancelFunc

	mu           sync.RWMutex
	stunRes      STUNProbeResult
	upnpMap      *PortMapping
	candidates   []Candidate
	signalOnline bool
	signalError  string
	sessions     map[uint64]*Session
	pendingRoute map[uint64]map[string]CandidateKind
	closed       bool
}

// StartHost initializes, probes NAT/STUN/UPnP, binds UDP, and starts accepting P2P connections.
func StartHost(parent context.Context, cfg HostConfig) (*Host, error) {
	if cfg.LocalHTTPPort <= 0 {
		return nil, fmt.Errorf("valid LocalHTTPPort is required")
	}
	if strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, fmt.Errorf("SecretKey is required for P2P encryption")
	}
	kp, err := GenerateKeyPair()
	if err != nil {
		return nil, err
	}

	var conn *net.UDPConn
	if cfg.ListenPort > 0 {
		conn, err = net.ListenUDP("udp", &net.UDPAddr{Port: cfg.ListenPort})
	} else {
		conn, err = net.ListenUDP("udp", &net.UDPAddr{Port: DefaultP2PPort})
		if err != nil {
			conn, err = net.ListenUDP("udp", &net.UDPAddr{Port: 0})
		}
	}
	if err != nil {
		return nil, fmt.Errorf("bind p2p udp socket: %w", err)
	}
	actualPort := conn.LocalAddr().(*net.UDPAddr).Port

	ctx, cancel := context.WithCancel(parent)
	h := &Host{
		cfg:          cfg,
		keyPair:      kp,
		conn:         conn,
		cancel:       cancel,
		sessions:     make(map[uint64]*Session),
		pendingRoute: make(map[uint64]map[string]CandidateKind),
	}

	// Probe STUN on the same UDP socket BEFORE starting the read loop so NAT mapping is identical.
	probeCtx, probeCancel := context.WithTimeout(ctx, 4*time.Second)
	stunRes := ProbeSTUNOnConn(probeCtx, conn, cfg.STUNServers)
	probeCancel()

	var upnpMap *PortMapping
	if cfg.EnableUPnP {
		uCtx, uCancel := context.WithTimeout(ctx, 4*time.Second)
		if m, uerr := TryAutoPortMap(uCtx, actualPort, 3600); uerr == nil {
			upnpMap = m
		}
		uCancel()
	}

	cands := GatherCandidates(ctx, actualPort, stunRes, upnpMap, cfg.ExternalHost, cfg.ExternalPort)

	h.mu.Lock()
	h.stunRes = stunRes
	h.upnpMap = upnpMap
	h.candidates = cands
	h.mu.Unlock()

	go h.readLoop()

	if strings.TrimSpace(cfg.SignalURL) != "" {
		go h.signalLoop(ctx)
	}
	return h, nil
}

// ListenPort returns the bound local UDP port.
func (h *Host) ListenPort() int {
	if h == nil || h.conn == nil {
		return 0
	}
	if ua, ok := h.conn.LocalAddr().(*net.UDPAddr); ok {
		return ua.Port
	}
	return 0
}

// Descriptor returns this Host's PeerDescriptor for signaling or diagnostics.
func (h *Host) Descriptor() PeerDescriptor {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cands := make([]Candidate, len(h.candidates))
	copy(cands, h.candidates)
	return PeerDescriptor{
		DeviceID:   h.cfg.DeviceID,
		NATType:    h.stunRes.NATType,
		PortStride: h.stunRes.PortStride,
		PubKey:     EncodePubKey(h.keyPair.Public),
		Candidates: cands,
	}
}

// Snapshot returns the current live state of the P2P Host.
func (h *Host) Snapshot() HostSnapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()

	port := h.ListenPort()
	extAddr := h.stunRes.ExternalAddr
	upnpAddr := ""
	if h.upnpMap != nil {
		upnpAddr = h.upnpMap.ExternalAddr()
	}
	directAddr := upnpAddr
	if directAddr == "" && strings.TrimSpace(h.cfg.ExternalHost) != "" {
		ep := h.cfg.ExternalPort
		if ep <= 0 {
			ep = port
		}
		directAddr = net.JoinHostPort(strings.TrimSpace(h.cfg.ExternalHost), strconv.Itoa(ep))
	}
	if directAddr == "" && h.stunRes.NATType == NATOpen && extAddr != "" {
		directAddr = extAddr
	}
	if directAddr == "" && len(h.candidates) > 0 {
		directAddr = h.candidates[0].Addr
	}

	peers := make([]PeerInfo, 0, len(h.sessions))
	for _, s := range h.sessions {
		if s.IsClosed() {
			continue
		}
		peers = append(peers, PeerInfo{
			SessionID:   s.ID,
			RemoteAddr:  s.RemoteAddr().String(),
			Route:       s.Route,
			RTTMs:       s.RTT().Milliseconds(),
			ConnectedAt: s.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	cands := make([]Candidate, len(h.candidates))
	copy(cands, h.candidates)

	return HostSnapshot{
		Running:      !h.closed,
		DeviceID:     h.cfg.DeviceID,
		ListenPort:   port,
		NATType:      h.stunRes.NATType,
		PortStride:   h.stunRes.PortStride,
		ExternalAddr: extAddr,
		UPnPAddr:     upnpAddr,
		SignalURL:    h.cfg.SignalURL,
		SignalOnline: h.signalOnline,
		SignalError:  h.signalError,
		ConnectURI:   ConnectURI(h.cfg.DeviceID, h.cfg.SignalURL, directAddr),
		Candidates:   cands,
		Peers:        peers,
	}
}

// Close stops the P2P Host, removes any UPnP lease, and closes all active sessions.
func (h *Host) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	upnp := h.upnpMap
	sessions := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		sessions = append(sessions, s)
	}
	h.sessions = make(map[uint64]*Session)
	h.mu.Unlock()

	if h.cancel != nil {
		h.cancel()
	}
	for _, s := range sessions {
		_ = s.Close()
	}
	if upnp != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = upnp.Delete(ctx)
		cancel()
	}
	if h.conn != nil {
		return h.conn.Close()
	}
	return nil
}

func (h *Host) sendRaw(datagram []byte, remote *net.UDPAddr) error {
	if remote == nil {
		return fmt.Errorf("nil remote udp addr")
	}
	_, err := h.conn.WriteToUDP(datagram, remote)
	return err
}

func (h *Host) readLoop() {
	buf := make([]byte, 2048)
	for {
		n, from, err := h.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 4 || buf[0] != WireMagic0 || buf[1] != WireMagic1 {
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])

		switch pkt[2] {
		case PktPunchSyn:
			h.handlePunchSyn(pkt, from)
		case PktEncrypted:
			if n < wireHeaderLen {
				continue
			}
			sid := binary.LittleEndian.Uint64(pkt[4:12])
			h.mu.RLock()
			sess := h.sessions[sid]
			h.mu.RUnlock()
			if sess != nil {
				_ = sess.HandlePacket(pkt, from)
			}
		}
	}
}

func (h *Host) handlePunchSyn(pkt []byte, from *net.UDPAddr) {
	_, sid, remotePub, ok := DecodePunchPacket(pkt, h.cfg.SecretKey)
	if !ok {
		return
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	existing := h.sessions[sid]
	var routeKind CandidateKind
	if kinds, ok := h.pendingRoute[sid]; ok {
		routeKind = kinds[from.String()]
	}
	if existing == nil {
		pc, err := NewPeerCipher(sid, true, h.keyPair.Private, remotePub, h.cfg.SecretKey)
		if err != nil {
			h.mu.Unlock()
			return
		}
		route := ClassifyRoute(from, routeKind)
		sess := NewSession(sid, true, route, pc, h.conn.LocalAddr(), from, h.sendRaw)
		h.sessions[sid] = sess
		delete(h.pendingRoute, sid)
		h.mu.Unlock()

		go h.serveSession(sess)
	} else {
		existing.UpdateRemoteAddr(from)
		h.mu.Unlock()
	}

	// Reply with authenticated PUNCH_ACK carrying Host's X25519 public key
	ack := EncodePunchPacket(PktPunchAck, sid, h.keyPair.Public, h.cfg.SecretKey)
	_, _ = h.conn.WriteToUDP(ack, from)
}

func (h *Host) serveSession(sess *Session) {
	defer func() {
		_ = sess.Close()
		h.mu.Lock()
		if h.sessions[sess.ID] == sess {
			delete(h.sessions, sess.ID)
		}
		h.mu.Unlock()
	}()

	localTarget := net.JoinHostPort("127.0.0.1", strconv.Itoa(h.cfg.LocalHTTPPort))
	for {
		stream, err := sess.AcceptStream()
		if err != nil {
			return
		}
		go pipeStreamToLocal(stream, localTarget)
	}
}

func pipeStreamToLocal(stream *Stream, localTarget string) {
	defer stream.Close()
	lc, err := net.DialTimeout("tcp", localTarget, 8*time.Second)
	if err != nil {
		return
	}
	defer lc.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(lc, stream)
		if tc, ok := lc.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stream, lc)
		_ = stream.Close()
	}()
	wg.Wait()
}

func (h *Host) signalLoop(ctx context.Context) {
	sc := NewSignalClient(h.cfg.SignalURL)
	roomHash := DeriveRoomHash(h.cfg.DeviceID, h.cfg.SecretKey)

	registerOnce := func() error {
		return sc.Register(ctx, SignalRegisterReq{
			DeviceID: h.cfg.DeviceID,
			RoomHash: roomHash,
			Host:     h.Descriptor(),
		})
	}

	for {
		if ctx.Err() != nil {
			return
		}
		if err := registerOnce(); err != nil {
			h.mu.Lock()
			h.signalOnline = false
			h.signalError = err.Error()
			h.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-time.After(4 * time.Second):
				continue
			}
		}

		h.mu.Lock()
		h.signalOnline = true
		h.signalError = ""
		h.mu.Unlock()

		// Long-poll for incoming peer punch orders while periodically refreshing registration
		for {
			if ctx.Err() != nil {
				return
			}
			order, err := sc.Poll(ctx, h.cfg.DeviceID, roomHash)
			if err != nil {
				h.mu.Lock()
				h.signalOnline = false
				h.signalError = err.Error()
				h.mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
				break // re-register
			}
			if order != nil {
				go h.executePunchOrder(ctx, *order)
			}
		}
	}
}

// executePunchOrder performs coordinated simultaneous UDP hole punching toward the connecting Client.
func (h *Host) executePunchOrder(ctx context.Context, order SignalPunchOrder) {
	targets, kinds := ExpandPunchTargets(order.Client)
	if len(targets) == 0 {
		return
	}
	h.mu.Lock()
	h.pendingRoute[order.SessionID] = kinds
	h.mu.Unlock()

	// Wait until synchronized punch start time (bounded to 1s)
	if order.PunchAtMs > 0 {
		wait := time.Until(time.UnixMilli(order.PunchAtMs))
		if wait > 0 && wait <= time.Second {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}

	// Send bursts of authenticated PUNCH_ACK packets to open NAT pinholes toward all client candidates.
	// When the Client's PUNCH_SYN arrives through the opened pinhole, handlePunchSyn completes the session.
	ack := EncodePunchPacket(PktPunchAck, order.SessionID, h.keyPair.Public, h.cfg.SecretKey)
	for round := 0; round < 16; round++ {
		h.mu.RLock()
		_, established := h.sessions[order.SessionID]
		h.mu.RUnlock()
		if established || ctx.Err() != nil {
			return
		}
		for _, target := range targets {
			_, _ = h.conn.WriteToUDP(ack, target)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}
