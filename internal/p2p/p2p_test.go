package p2p

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSTUNEncodeDecodeRoundtrip(t *testing.T) {
	var txID [12]byte
	_, _ = rand.Read(txID[:])
	req := BuildSTUNBindingRequest(txID)
	gotTx, ok := IsSTUNBindingRequest(req)
	if !ok || gotTx != txID {
		t.Fatalf("IsSTUNBindingRequest failed: ok=%v", ok)
	}

	clientAddr := &net.UDPAddr{IP: net.IPv4(203, 0, 113, 42), Port: 54321}
	resp, err := BuildSTUNBindingResponse(txID, clientAddr)
	if err != nil {
		t.Fatalf("BuildSTUNBindingResponse: %v", err)
	}
	parsed, err := ParseSTUNBindingResponse(resp, txID)
	if err != nil {
		t.Fatalf("ParseSTUNBindingResponse: %v", err)
	}
	if !parsed.IP.Equal(clientAddr.IP) || parsed.Port != clientAddr.Port {
		t.Fatalf("mismatch: got %v, want %v", parsed, clientAddr)
	}
}

func TestPeerCipherAEADAndReplayWindow(t *testing.T) {
	hostKP, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	clientKP, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	secret := "test-secret-key-12345"
	sid := uint64(0xdeadbeef01020304)

	hostCipher, err := NewPeerCipher(sid, true, hostKP.Private, clientKP.Public, secret)
	if err != nil {
		t.Fatal(err)
	}
	clientCipher, err := NewPeerCipher(sid, false, clientKP.Private, hostKP.Public, secret)
	if err != nil {
		t.Fatal(err)
	}

	// Normal encrypt/decrypt
	pkt1 := clientCipher.Seal([]byte("hello p2p"))
	pkt2 := clientCipher.Seal([]byte("second packet"))
	pkt3 := clientCipher.Seal([]byte("third packet"))

	// Out-of-order delivery: pkt3 before pkt1 and pkt2
	p3, err := hostCipher.Open(pkt3)
	if err != nil || string(p3) != "third packet" {
		t.Fatalf("open pkt3 failed: %q err=%v", p3, err)
	}
	p1, err := hostCipher.Open(pkt1)
	if err != nil || string(p1) != "hello p2p" {
		t.Fatalf("open pkt1 failed: %q err=%v", p1, err)
	}
	p2, err := hostCipher.Open(pkt2)
	if err != nil || string(p2) != "second packet" {
		t.Fatalf("open pkt2 failed: %q err=%v", p2, err)
	}

	// Replay rejection
	if _, err := hostCipher.Open(pkt1); err == nil {
		t.Fatalf("expected replay rejection for pkt1")
	}

	// Tampered packet rejection
	tampered := append([]byte(nil), pkt2...)
	tampered[len(tampered)-1] ^= 0xFF
	if _, err := hostCipher.Open(tampered); err == nil {
		t.Fatalf("expected AEAD auth failure for tampered packet")
	}
}

func TestMuxReliableUnderPacketLoss(t *testing.T) {
	hostKP, _ := GenerateKeyPair()
	clientKP, _ := GenerateKeyPair()
	secret := "mux-loss-secret"
	sid := uint64(42)

	hc, _ := NewPeerCipher(sid, true, hostKP.Private, clientKP.Public, secret)
	cc, _ := NewPeerCipher(sid, false, clientKP.Private, hostKP.Public, secret)

	dummyAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
	var hostSess, clientSess *Session
	var dropCounter atomic.Int32

	// Drop every 7th packet to exercise ARQ retransmission & reordering
	deliver := func(target **Session) func([]byte, *net.UDPAddr) error {
		return func(d []byte, _ *net.UDPAddr) error {
			if dropCounter.Add(1)%7 == 0 {
				return nil // simulated UDP drop
			}
			cp := append([]byte(nil), d...)
			go func() {
				time.Sleep(2 * time.Millisecond)
				if *target != nil {
					_ = (*target).HandlePacket(cp, dummyAddr)
				}
			}()
			return nil
		}
	}

	hostSess = NewSession(sid, true, "lan_direct", hc, dummyAddr, dummyAddr, deliver(&clientSess))
	clientSess = NewSession(sid, false, "lan_direct", cc, dummyAddr, dummyAddr, deliver(&hostSess))
	defer hostSess.Close()
	defer clientSess.Close()

	// Payload > 30 chunks (36 KiB) to test multi-chunk streaming + retransmission
	payload := make([]byte, 36*1024)
	for i := range payload {
		payload[i] = byte(i * 31)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	var got []byte
	var acceptErr error
	go func() {
		defer wg.Done()
		st, err := hostSess.AcceptStream()
		if err != nil {
			acceptErr = err
			return
		}
		defer st.Close()
		got, acceptErr = io.ReadAll(st)
	}()

	cs, err := clientSess.OpenStream()
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	if _, err := cs.Write(payload); err != nil {
		t.Fatalf("Write: %v", err)
	}
	_ = cs.Close()

	wg.Wait()
	if acceptErr != nil {
		t.Fatalf("host read err: %v", acceptErr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
	}
}

func TestEndToEndDirectP2PAndSignalingHolePunch(t *testing.T) {
	// 1. Start a local mock LocalMCP HTTP server
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"path":%q,"secret":%q}`, r.URL.Path, r.Header.Get("X-LocalMCP-Secret"))
	}))
	defer httpSrv.Close()
	localPort := httpSrv.Listener.Addr().(*net.TCPAddr).Port

	// 2. Start built-in Signaling + STUN server on loopback
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigSrv := NewSignalServer("127.0.0.1:0", "127.0.0.1:0")
	readyCh := make(chan [2]string, 1)
	go func() {
		_ = sigSrv.Start(ctx, func(httpAddr, stunAddr string) {
			readyCh <- [2]string{httpAddr, stunAddr}
		})
	}()
	addrs := <-readyCh
	signalURL := "http://" + addrs[0]
	stunAddr := addrs[1]

	// 3. Start P2P Host pointing at our local HTTP server + local Signaling + local STUN
	secret := "e2e-super-secret-key"
	deviceID := "win_test_p2p_01"
	host, err := StartHost(ctx, HostConfig{
		DeviceID:      deviceID,
		SecretKey:     secret,
		LocalHTTPPort: localPort,
		ListenPort:    0,
		SignalURL:     signalURL,
		STUNServers:   []string{stunAddr},
		EnableUPnP:    false,
	})
	if err != nil {
		t.Fatalf("StartHost: %v", err)
	}
	defer host.Close()

	// Wait briefly for Host to register on SignalServer
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if host.Snapshot().SignalOnline {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !host.Snapshot().SignalOnline {
		t.Fatalf("host did not come online on signal server: %+v", host.Snapshot())
	}

	// 4a. Test Mode 1: Direct IP P2P (zero signaling)
	directTarget := fmt.Sprintf("127.0.0.1:%d", host.ListenPort())
	cDirect, err := Dial(ctx, DialConfig{
		Target:    directTarget,
		SecretKey: secret,
		Timeout:   5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Direct Dial failed: %v", err)
	}
	defer cDirect.Close()

	resp, err := cDirect.HTTPClient().Get("http://p2p.local/health")
	if err != nil {
		t.Fatalf("Direct P2P HTTP GET failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"/health"`) {
		t.Fatalf("unexpected direct P2P HTTP response: %s", body)
	}

	// 4b. Test Mode 2: Signaling-coordinated UDP hole punching (via DeviceID + SignalURL)
	cSig, err := Dial(ctx, DialConfig{
		Target:      deviceID,
		SecretKey:   secret,
		SignalURL:   signalURL,
		STUNServers: []string{stunAddr},
		Timeout:     6 * time.Second,
	})
	if err != nil {
		t.Fatalf("Signaling Hole Punch Dial failed: %v", err)
	}
	defer cSig.Close()

	// Verify local HTTP bridge over punched P2P tunnel
	bridgeReady := make(chan string, 1)
	go func() {
		_ = cSig.ServeLocalBridge(ctx, "127.0.0.1:0", func(addr string) {
			bridgeReady <- addr
		})
	}()
	bridgeAddr := <-bridgeReady

	req, _ := http.NewRequest(http.MethodGet, "http://"+bridgeAddr+"/mcp", nil)
	req.Header.Set("X-LocalMCP-Secret", secret)
	bResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("Local Bridge HTTP GET failed: %v", err)
	}
	bBody, _ := io.ReadAll(bResp.Body)
	bResp.Body.Close()
	if !strings.Contains(string(bBody), `"/mcp"`) || !strings.Contains(string(bBody), secret) {
		t.Fatalf("unexpected bridge HTTP response: %s", bBody)
	}
}
