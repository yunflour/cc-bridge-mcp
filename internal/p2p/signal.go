package p2p

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// SignalRegisterReq is sent by a P2P Host to register its device & candidates on the signaling server.
type SignalRegisterReq struct {
	DeviceID string         `json:"deviceId"`
	RoomHash string         `json:"roomHash"`
	Host     PeerDescriptor `json:"host"`
}

// SignalConnectReq is sent by a P2P Client to initiate a hole-punching rendezvous with a Host.
type SignalConnectReq struct {
	DeviceID  string         `json:"deviceId"`
	RoomHash  string         `json:"roomHash"`
	SessionID uint64         `json:"sessionId"`
	Client    PeerDescriptor `json:"client"`
}

// SignalConnectResp is returned to the Client with the Host's candidates and synchronized punch timestamp.
type SignalConnectResp struct {
	OK        bool           `json:"ok"`
	Error     string         `json:"error,omitempty"`
	SessionID uint64         `json:"sessionId,omitempty"`
	PunchAtMs int64          `json:"punchAtMs,omitempty"`
	Host      PeerDescriptor `json:"host,omitempty"`
}

// SignalPunchOrder is delivered to the Host via long-poll when a Client requests a P2P connection.
type SignalPunchOrder struct {
	SessionID uint64         `json:"sessionId"`
	PunchAtMs int64          `json:"punchAtMs"`
	Client    PeerDescriptor `json:"client"`
}

type signalHostEntry struct {
	deviceID  string
	roomHash  string
	host      PeerDescriptor
	updatedAt time.Time
	orders    chan SignalPunchOrder
}

// SignalServer is a lightweight, zero-dependency HTTP signaling + RFC 5389 UDP STUN rendezvous server.
// Users can self-host it on any VPS via `localmcp signal --listen :8790 --udp-port 3478`.
type SignalServer struct {
	HTTPAddr string
	STUNAddr string

	mu         sync.Mutex
	hosts      map[string]*signalHostEntry // keyed by deviceID + "|" + roomHash
	httpServer *http.Server
	udpConn    *net.UDPConn
}

// NewSignalServer creates a new SignalServer.
func NewSignalServer(httpAddr, stunAddr string) *SignalServer {
	return &SignalServer{
		HTTPAddr: httpAddr,
		STUNAddr: stunAddr,
		hosts:    make(map[string]*signalHostEntry),
	}
}

func hostKey(deviceID, roomHash string) string {
	return strings.TrimSpace(deviceID) + "|" + strings.TrimSpace(roomHash)
}

// Handler returns the HTTP signaling router (for testing or embedding).
func (s *SignalServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/v1/p2p/register", s.handleRegister)
	mux.HandleFunc("/v1/p2p/poll", s.handlePoll)
	mux.HandleFunc("/v1/p2p/connect", s.handleConnect)
	return mux
}

// Start launches both the HTTP signaling server and optional UDP STUN responder until ctx cancels.
func (s *SignalServer) Start(ctx context.Context, onReady func(httpAddr, stunAddr string)) error {
	ln, err := net.Listen("tcp", s.HTTPAddr)
	if err != nil {
		return err
	}
	actualHTTP := ln.Addr().String()

	actualSTUN := ""
	if strings.TrimSpace(s.STUNAddr) != "" {
		ua, err := net.ResolveUDPAddr("udp", s.STUNAddr)
		if err != nil {
			_ = ln.Close()
			return err
		}
		uc, err := net.ListenUDP("udp", ua)
		if err != nil {
			_ = ln.Close()
			return err
		}
		s.udpConn = uc
		actualSTUN = uc.LocalAddr().String()
		go s.serveSTUN(uc)
	}

	s.httpServer = &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	go s.pruneLoop(ctx)

	if onReady != nil {
		onReady(actualHTTP, actualSTUN)
	}

	select {
	case <-ctx.Done():
		s.Close()
		return nil
	case err := <-errCh:
		s.Close()
		return err
	}
}

// Close shuts down both HTTP and UDP listeners.
func (s *SignalServer) Close() {
	if s.udpConn != nil {
		_ = s.udpConn.Close()
	}
	if s.httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.httpServer.Shutdown(ctx)
		cancel()
	}
}

func (s *SignalServer) serveSTUN(uc *net.UDPConn) {
	buf := make([]byte, 1500)
	for {
		n, addr, err := uc.ReadFromUDP(buf)
		if err != nil {
			return
		}
		txID, ok := IsSTUNBindingRequest(buf[:n])
		if !ok {
			continue
		}
		resp, err := BuildSTUNBindingResponse(txID, addr)
		if err != nil {
			continue
		}
		_, _ = uc.WriteToUDP(resp, addr)
	}
}

func (s *SignalServer) pruneLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cutoff := time.Now().Add(-90 * time.Second)
			s.mu.Lock()
			for k, v := range s.hosts {
				if v.updatedAt.Before(cutoff) {
					delete(s.hosts, k)
				}
			}
			s.mu.Unlock()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *SignalServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	count := len(s.hosts)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"service":     "localmcp-p2p-signal",
		"onlineHosts": count,
	})
}

func (s *SignalServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var req SignalRegisterReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if strings.TrimSpace(req.DeviceID) == "" || strings.TrimSpace(req.RoomHash) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "deviceId and roomHash required"})
		return
	}

	k := hostKey(req.DeviceID, req.RoomHash)
	s.mu.Lock()
	entry, exists := s.hosts[k]
	if !exists {
		entry = &signalHostEntry{
			deviceID: req.DeviceID,
			roomHash: req.RoomHash,
			orders:   make(chan SignalPunchOrder, 16),
		}
		s.hosts[k] = entry
	}
	entry.host = req.Host
	entry.updatedAt = time.Now()
	s.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *SignalServer) handlePoll(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
	roomHash := strings.TrimSpace(r.URL.Query().Get("roomHash"))
	if deviceID == "" || roomHash == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "deviceId and roomHash required"})
		return
	}
	k := hostKey(deviceID, roomHash)
	s.mu.Lock()
	entry := s.hosts[k]
	if entry != nil {
		entry.updatedAt = time.Now()
	}
	s.mu.Unlock()
	if entry == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "host not registered"})
		return
	}

	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	select {
	case order := <-entry.orders:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "order": order})
	case <-timer.C:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case <-r.Context().Done():
		return
	}
}

func (s *SignalServer) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST required"})
		return
	}
	var req SignalConnectReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, SignalConnectResp{OK: false, Error: err.Error()})
		return
	}
	k := hostKey(req.DeviceID, req.RoomHash)
	s.mu.Lock()
	entry := s.hosts[k]
	var hostDesc PeerDescriptor
	if entry != nil {
		hostDesc = entry.host
	}
	s.mu.Unlock()
	if entry == nil {
		writeJSON(w, http.StatusNotFound, SignalConnectResp{OK: false, Error: "target device offline or secret key mismatch"})
		return
	}

	// Synchronized punch start 150ms in the future so both peers punch simultaneously
	punchAt := time.Now().Add(150 * time.Millisecond).UnixMilli()
	order := SignalPunchOrder{
		SessionID: req.SessionID,
		PunchAtMs: punchAt,
		Client:    req.Client,
	}
	select {
	case entry.orders <- order:
	default:
		writeJSON(w, http.StatusTooManyRequests, SignalConnectResp{OK: false, Error: "host busy"})
		return
	}

	writeJSON(w, http.StatusOK, SignalConnectResp{
		OK:        true,
		SessionID: req.SessionID,
		PunchAtMs: punchAt,
		Host:      hostDesc,
	})
}

// SignalClient communicates with a SignalServer over HTTP(S).
type SignalClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewSignalClient constructs a SignalClient for baseURL.
func NewSignalClient(baseURL string) *SignalClient {
	return &SignalClient{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		HTTP:    &http.Client{Timeout: 35 * time.Second},
	}
}

// Register registers or refreshes a Host's descriptor on the signaling server.
func (c *SignalClient) Register(ctx context.Context, req SignalRegisterReq) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/p2p/register", bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("signal register failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

// Poll waits for an incoming SignalPunchOrder for the given host.
func (c *SignalClient) Poll(ctx context.Context, deviceID, roomHash string) (*SignalPunchOrder, error) {
	u := fmt.Sprintf("%s/v1/p2p/poll?deviceId=%s&roomHash=%s", c.BaseURL, deviceID, roomHash)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var payload struct {
		OK    bool              `json:"ok"`
		Error string            `json:"error"`
		Order *SignalPunchOrder `json:"order"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&payload); err != nil {
		return nil, err
	}
	if !payload.OK {
		return nil, errors.New(payload.Error)
	}
	return payload.Order, nil
}

// Connect initiates a signaling rendezvous from a Client to a Host.
func (c *SignalClient) Connect(ctx context.Context, req SignalConnectReq) (*SignalConnectResp, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/p2p/connect", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out SignalConnectResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&out); err != nil {
		return nil, err
	}
	if !out.OK {
		return nil, errors.New(out.Error)
	}
	return &out, nil
}
