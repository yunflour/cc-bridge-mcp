package p2p

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Frame types inside PktEncrypted payload:
	// [frameType(1B) | flags(1B) | streamID(4B) | seq(4B) | ack(4B) | payload(...)] = 14B header
	frameHeaderLen = 14
	frameSyn       = 0x01
	frameData      = 0x02
	frameAck       = 0x03
	frameFin       = 0x04
	frameRst       = 0x05
	framePing      = 0x06
	framePong      = 0x07

	// 1160B plaintext payload + 14B frame hdr + 20B wire hdr + 16B AEAD tag = 1210B UDP payload,
	// safely below 1280B IPv6 / Clash / WireGuard / Sing-box TUN PMTU.
	maxChunkPayload = 1160

	// Sliding window & ARQ parameters
	maxInFlightFrames   = 64
	initialRTO          = 120 * time.Millisecond
	maxRTO              = 2 * time.Second
	maxRetransmits      = 12
	sessionKeepalive    = 15 * time.Second
	sessionIdleTimeout  = 50 * time.Second
)

type muxFrame struct {
	typ      byte
	flags    byte
	streamID uint32
	seq      uint32
	ack      uint32
	payload  []byte
}

func encodeFrame(f muxFrame) []byte {
	buf := make([]byte, frameHeaderLen+len(f.payload))
	buf[0] = f.typ
	buf[1] = f.flags
	binary.LittleEndian.PutUint32(buf[2:6], f.streamID)
	binary.LittleEndian.PutUint32(buf[6:10], f.seq)
	binary.LittleEndian.PutUint32(buf[10:14], f.ack)
	copy(buf[frameHeaderLen:], f.payload)
	return buf
}

func decodeFrame(b []byte) (muxFrame, bool) {
	if len(b) < frameHeaderLen {
		return muxFrame{}, false
	}
	f := muxFrame{
		typ:      b[0],
		flags:    b[1],
		streamID: binary.LittleEndian.Uint32(b[2:6]),
		seq:      binary.LittleEndian.Uint32(b[6:10]),
		ack:      binary.LittleEndian.Uint32(b[10:14]),
	}
	if len(b) > frameHeaderLen {
		f.payload = make([]byte, len(b)-frameHeaderLen)
		copy(f.payload, b[frameHeaderLen:])
	}
	return f, true
}

type sentEntry struct {
	frame    muxFrame
	sentAt   time.Time
	rto      time.Duration
	attempts int
}

// Session multiplexes reliable, ordered, ChaCha20-Poly1305 encrypted streams over a UDP transport.
type Session struct {
	ID         uint64
	IsHost     bool
	Route      string // "lan_direct", "wan_direct", "wan_p2p"
	CreatedAt  time.Time
	cipher     *PeerCipher
	sendRaw    func(datagram []byte, remote *net.UDPAddr) error
	localAddr  net.Addr
	remoteMu   sync.RWMutex
	remoteAddr *net.UDPAddr

	mu            sync.Mutex
	closed        bool
	nextStreamID  uint32
	streams       map[uint32]*Stream
	closedStreams map[uint32]struct{}
	acceptCh      chan *Stream
	closeCh       chan struct{}
	closeOnce     sync.Once

	lastRecvUnixNano atomic.Int64
	rttMicros        atomic.Int64
	pingSeq          atomic.Uint32
	pingSentMu       sync.Mutex
	pingSentAt       map[uint32]time.Time
}

// NewSession creates a multiplexed reliable session over sendRaw.
// Callers must feed decrypted or raw incoming UDP datagrams via HandlePacket.
func NewSession(
	id uint64,
	isHost bool,
	route string,
	cipher *PeerCipher,
	localAddr net.Addr,
	remoteAddr *net.UDPAddr,
	sendRaw func(datagram []byte, remote *net.UDPAddr) error,
) *Session {
	now := time.Now()
	s := &Session{
		ID:         id,
		IsHost:     isHost,
		Route:      route,
		CreatedAt:  now,
		cipher:     cipher,
		sendRaw:    sendRaw,
		localAddr:  localAddr,
		remoteAddr: remoteAddr,
		streams:       make(map[uint32]*Stream),
		closedStreams: make(map[uint32]struct{}),
		acceptCh:      make(chan *Stream, 64),
		closeCh:    make(chan struct{}),
		pingSentAt: make(map[uint32]time.Time),
	}
	if isHost {
		s.nextStreamID = 2 // even IDs for host-initiated
	} else {
		s.nextStreamID = 1 // odd IDs for client-initiated
	}
	s.lastRecvUnixNano.Store(now.UnixNano())
	go s.maintenanceLoop()
	return s
}

// RemoteAddr returns the current UDP peer address (supporting NAT rebinding).
func (s *Session) RemoteAddr() *net.UDPAddr {
	s.remoteMu.RLock()
	defer s.remoteMu.RUnlock()
	return s.remoteAddr
}

// UpdateRemoteAddr updates the peer's UDP address when a valid authenticated packet arrives from a rebound port.
func (s *Session) UpdateRemoteAddr(addr *net.UDPAddr) {
	if addr == nil {
		return
	}
	s.remoteMu.Lock()
	s.remoteAddr = addr
	s.remoteMu.Unlock()
}

// RTT returns the last measured round-trip time.
func (s *Session) RTT() time.Duration {
	return time.Duration(s.rttMicros.Load()) * time.Microsecond
}

// IsClosed reports whether the session is closed.
func (s *Session) IsClosed() bool {
	select {
	case <-s.closeCh:
		return true
	default:
		return false
	}
}

// Done returns a channel closed when the session terminates.
func (s *Session) Done() <-chan struct{} {
	return s.closeCh
}

// Close shuts down the session and all active streams.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		streams := make([]*Stream, 0, len(s.streams))
		for _, st := range s.streams {
			streams = append(streams, st)
		}
		s.streams = make(map[uint32]*Stream)
		s.mu.Unlock()

		close(s.closeCh)
		for _, st := range streams {
			st.forceClose(io.EOF)
		}
	})
	return nil
}

func (s *Session) sendFrame(f muxFrame) error {
	if s.IsClosed() {
		return net.ErrClosed
	}
	raw := s.cipher.Seal(encodeFrame(f))
	return s.sendRaw(raw, s.RemoteAddr())
}

// HandlePacket processes an incoming raw UDP datagram belonging to this session.
func (s *Session) HandlePacket(pkt []byte, from *net.UDPAddr) error {
	plain, err := s.cipher.Open(pkt)
	if err != nil {
		return err
	}
	s.lastRecvUnixNano.Store(time.Now().UnixNano())
	if from != nil {
		s.UpdateRemoteAddr(from)
	}
	f, ok := decodeFrame(plain)
	if !ok {
		return errors.New("malformed mux frame")
	}

	switch f.typ {
	case framePing:
		_ = s.sendFrame(muxFrame{typ: framePong, seq: f.seq})
		return nil

	case framePong:
		s.pingSentMu.Lock()
		sent, ok := s.pingSentAt[f.seq]
		if ok {
			delete(s.pingSentAt, f.seq)
		}
		s.pingSentMu.Unlock()
		if ok {
			rtt := time.Since(sent)
			if rtt > 0 {
				s.rttMicros.Store(rtt.Microseconds())
			}
		}
		return nil

	case frameSyn:
		st := s.getOrAcceptPeerStream(f.streamID)
		if st == nil {
			return nil
		}
		_ = s.sendFrame(muxFrame{typ: frameAck, streamID: f.streamID, ack: st.expectedRecvSeq()})
		return nil

	case frameData, frameFin:
		st := s.getOrAcceptPeerStream(f.streamID)
		if st == nil {
			_ = s.sendFrame(muxFrame{typ: frameRst, streamID: f.streamID})
			return nil
		}
		st.onIncomingDataOrFin(f)
		return nil

	case frameAck:
		s.mu.Lock()
		st := s.streams[f.streamID]
		s.mu.Unlock()
		if st != nil {
			st.onAck(f.ack)
		}
		return nil

	case frameRst:
		s.mu.Lock()
		st := s.streams[f.streamID]
		delete(s.streams, f.streamID)
		s.mu.Unlock()
		if st != nil {
			st.forceClose(io.EOF)
		}
		return nil
	}
	return nil
}

// OpenStream opens a new reliable bidirectional stream to the remote peer.
func (s *Session) OpenStream() (*Stream, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, net.ErrClosed
	}
	id := s.nextStreamID
	s.nextStreamID += 2
	st := newStream(s, id)
	s.streams[id] = st
	s.mu.Unlock()

	if err := st.sendReliable(muxFrame{typ: frameSyn, streamID: id, seq: 0}); err != nil {
		s.removeStream(id)
		return nil, err
	}
	return st, nil
}

// AcceptStream blocks until the remote peer opens a new stream or the session closes.
func (s *Session) AcceptStream() (*Stream, error) {
	select {
	case st := <-s.acceptCh:
		return st, nil
	case <-s.closeCh:
		return nil, net.ErrClosed
	}
}

func (s *Session) getOrAcceptPeerStream(streamID uint32) *Stream {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	if st, exists := s.streams[streamID]; exists {
		s.mu.Unlock()
		return st
	}
	if _, wasClosed := s.closedStreams[streamID]; wasClosed {
		s.mu.Unlock()
		return nil
	}
	// Only implicitly accept streams initiated by the remote side (odd for client->host, even for host->client)
	isPeerInitiated := (s.IsHost && streamID%2 == 1) || (!s.IsHost && streamID > 0 && streamID%2 == 0)
	if !isPeerInitiated {
		s.mu.Unlock()
		return nil
	}
	st := newStream(s, streamID)
	s.streams[streamID] = st
	s.mu.Unlock()

	select {
	case s.acceptCh <- st:
		return st
	default:
		st.forceClose(errors.New("accept queue full"))
		s.removeStream(streamID)
		_ = s.sendFrame(muxFrame{typ: frameRst, streamID: streamID})
		return nil
	}
}

func (s *Session) removeStream(id uint32) {
	s.mu.Lock()
	delete(s.streams, id)
	s.closedStreams[id] = struct{}{}
	if len(s.closedStreams) > 2048 {
		clear(s.closedStreams)
	}
	s.mu.Unlock()
}

// SendPing sends a keepalive ping to measure RTT and keep NAT mappings alive.
func (s *Session) SendPing() {
	seq := s.pingSeq.Add(1)
	s.pingSentMu.Lock()
	if len(s.pingSentAt) > 16 {
		clear(s.pingSentAt)
	}
	s.pingSentAt[seq] = time.Now()
	s.pingSentMu.Unlock()
	_ = s.sendFrame(muxFrame{typ: framePing, seq: seq})
}

func (s *Session) maintenanceLoop() {
	rtoTicker := time.NewTicker(40 * time.Millisecond)
	keepTicker := time.NewTicker(sessionKeepalive)
	defer rtoTicker.Stop()
	defer keepTicker.Stop()

	// Send an immediate ping so RTT is populated right away
	s.SendPing()

	for {
		select {
		case <-s.closeCh:
			return
		case now := <-rtoTicker.C:
			s.mu.Lock()
			streams := make([]*Stream, 0, len(s.streams))
			for _, st := range s.streams {
				streams = append(streams, st)
			}
			s.mu.Unlock()
			for _, st := range streams {
				st.retransmitDue(now)
			}
		case <-keepTicker.C:
			last := time.Unix(0, s.lastRecvUnixNano.Load())
			if time.Since(last) > sessionIdleTimeout {
				_ = s.Close()
				return
			}
			s.SendPing()
		}
	}
}

// Stream implements net.Conn over a Session.
type Stream struct {
	session *Session
	id      uint32

	mu          sync.Mutex
	sendSeq     uint32 // next outgoing seq (starts at 1; 0 is SYN)
	unacked     map[uint32]*sentEntry
	recvNext    uint32 // next expected incoming seq (starts at 1)
	recvReorder map[uint32]muxFrame
	recvBuf     bytes.Buffer
	remoteFin   bool
	localFin    bool
	closed      bool
	err         error

	readNotify  chan struct{}
	writeNotify chan struct{}
	readDL      time.Time
	writeDL     time.Time
}

func newStream(s *Session, id uint32) *Stream {
	return &Stream{
		session:     s,
		id:          id,
		sendSeq:     1,
		unacked:     make(map[uint32]*sentEntry),
		recvNext:    1,
		recvReorder: make(map[uint32]muxFrame),
		readNotify:  make(chan struct{}, 1),
		writeNotify: make(chan struct{}, 1),
	}
}

func (st *Stream) expectedRecvSeq() uint32 {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.recvNext
}

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (st *Stream) sendReliable(f muxFrame) error {
	for {
		st.mu.Lock()
		if st.closed {
			err := st.err
			if err == nil {
				err = net.ErrClosed
			}
			st.mu.Unlock()
			return err
		}
		if len(st.unacked) < maxInFlightFrames {
			st.unacked[f.seq] = &sentEntry{
				frame:    f,
				sentAt:   time.Now(),
				rto:      initialRTO,
				attempts: 1,
			}
			st.mu.Unlock()
			return st.session.sendFrame(f)
		}
		dl := st.writeDL
		st.mu.Unlock()

		var timerCh <-chan time.Time
		if !dl.IsZero() {
			rem := time.Until(dl)
			if rem <= 0 {
				return osTimeoutErr{}
			}
			t := time.NewTimer(rem)
			timerCh = t.C
			defer t.Stop()
		}
		select {
		case <-st.writeNotify:
		case <-st.session.closeCh:
			return net.ErrClosed
		case <-timerCh:
			return osTimeoutErr{}
		}
	}
}

func (st *Stream) onIncomingDataOrFin(f muxFrame) {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return
	}
	if f.seq >= st.recvNext {
		if _, exists := st.recvReorder[f.seq]; !exists {
			st.recvReorder[f.seq] = f
		}
		for {
			next, ok := st.recvReorder[st.recvNext]
			if !ok {
				break
			}
			delete(st.recvReorder, st.recvNext)
			if len(next.payload) > 0 {
				st.recvBuf.Write(next.payload)
			}
			if next.typ == frameFin {
				st.remoteFin = true
			}
			st.recvNext++
		}
	}
	ack := st.recvNext
	st.mu.Unlock()

	signalChan(st.readNotify)
	_ = st.session.sendFrame(muxFrame{typ: frameAck, streamID: st.id, ack: ack})
}

func (st *Stream) onAck(ack uint32) {
	st.mu.Lock()
	freed := false
	for seq := range st.unacked {
		if seq < ack {
			delete(st.unacked, seq)
			freed = true
		}
	}
	canCleanup := st.localFin && st.remoteFin && len(st.unacked) == 0
	st.mu.Unlock()

	if freed {
		signalChan(st.writeNotify)
	}
	if canCleanup {
		st.session.removeStream(st.id)
	}
}

func (st *Stream) retransmitDue(now time.Time) {
	st.mu.Lock()
	if st.closed || len(st.unacked) == 0 {
		st.mu.Unlock()
		return
	}
	var toSend []muxFrame
	exceeded := false
	for _, e := range st.unacked {
		if now.Sub(e.sentAt) >= e.rto {
			if e.attempts >= maxRetransmits {
				exceeded = true
				break
			}
			e.attempts++
			e.sentAt = now
			e.rto = min(e.rto*2, maxRTO)
			toSend = append(toSend, e.frame)
		}
	}
	st.mu.Unlock()

	if exceeded {
		st.forceClose(errors.New("p2p stream retransmit timeout"))
		st.session.removeStream(st.id)
		return
	}
	for _, f := range toSend {
		_ = st.session.sendFrame(f)
	}
}

func (st *Stream) forceClose(err error) {
	st.mu.Lock()
	if !st.closed {
		st.closed = true
		st.err = err
		st.unacked = nil
	}
	st.mu.Unlock()
	signalChan(st.readNotify)
	signalChan(st.writeNotify)
}

// Read implements net.Conn.
func (st *Stream) Read(p []byte) (int, error) {
	for {
		st.mu.Lock()
		if st.recvBuf.Len() > 0 {
			n, err := st.recvBuf.Read(p)
			st.mu.Unlock()
			return n, err
		}
		if st.remoteFin {
			st.mu.Unlock()
			return 0, io.EOF
		}
		if st.closed {
			err := st.err
			if err == nil {
				err = io.EOF
			}
			st.mu.Unlock()
			return 0, err
		}
		dl := st.readDL
		st.mu.Unlock()

		var timerCh <-chan time.Time
		if !dl.IsZero() {
			rem := time.Until(dl)
			if rem <= 0 {
				return 0, osTimeoutErr{}
			}
			t := time.NewTimer(rem)
			timerCh = t.C
			defer t.Stop()
		}
		select {
		case <-st.readNotify:
		case <-st.session.closeCh:
			return 0, io.EOF
		case <-timerCh:
			return 0, osTimeoutErr{}
		}
	}
}

// Write implements net.Conn, splitting payloads into PMTU-safe chunks.
func (st *Stream) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	total := 0
	for len(p) > 0 {
		chunkLen := len(p)
		if chunkLen > maxChunkPayload {
			chunkLen = maxChunkPayload
		}
		chunk := make([]byte, chunkLen)
		copy(chunk, p[:chunkLen])

		st.mu.Lock()
		if st.closed || st.localFin {
			st.mu.Unlock()
			return total, net.ErrClosed
		}
		seq := st.sendSeq
		st.sendSeq++
		st.mu.Unlock()

		if err := st.sendReliable(muxFrame{
			typ:      frameData,
			streamID: st.id,
			seq:      seq,
			payload:  chunk,
		}); err != nil {
			return total, err
		}
		total += chunkLen
		p = p[chunkLen:]
	}
	return total, nil
}

// Close sends FIN gracefully and releases the stream.
func (st *Stream) Close() error {
	st.mu.Lock()
	if st.closed {
		st.mu.Unlock()
		return nil
	}
	alreadyFin := st.localFin
	st.localFin = true
	seq := st.sendSeq
	if !alreadyFin {
		st.sendSeq++
	}
	st.mu.Unlock()

	if !alreadyFin {
		_ = st.sendReliable(muxFrame{typ: frameFin, streamID: st.id, seq: seq})
	}
	// Give remote a brief window to ACK FIN before tearing down local state
	time.AfterFunc(3*time.Second, func() {
		st.forceClose(net.ErrClosed)
		st.session.removeStream(st.id)
	})
	return nil
}

func (st *Stream) LocalAddr() net.Addr  { return st.session.localAddr }
func (st *Stream) RemoteAddr() net.Addr { return st.session.RemoteAddr() }

func (st *Stream) SetDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDL = t
	st.writeDL = t
	st.mu.Unlock()
	signalChan(st.readNotify)
	signalChan(st.writeNotify)
	return nil
}

func (st *Stream) SetReadDeadline(t time.Time) error {
	st.mu.Lock()
	st.readDL = t
	st.mu.Unlock()
	signalChan(st.readNotify)
	return nil
}

func (st *Stream) SetWriteDeadline(t time.Time) error {
	st.mu.Lock()
	st.writeDL = t
	st.mu.Unlock()
	signalChan(st.writeNotify)
	return nil
}

type osTimeoutErr struct{}

func (osTimeoutErr) Error() string   { return "i/o timeout" }
func (osTimeoutErr) Timeout() bool   { return true }
func (osTimeoutErr) Temporary() bool { return true }
