package server

import (
	"net"
	"sync"
	"time"
)

// prefixConn replays a single peeked byte before reading from the underlying net.Conn.
type prefixConn struct {
	net.Conn
	first byte
	used  bool
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if !c.used && len(p) > 0 {
		p[0] = c.first
		c.used = true
		return 1, nil
	}
	return c.Conn.Read(p)
}

type chanListener struct {
	addr   net.Addr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		ch:     make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case conn, ok := <-l.ch:
		if !ok {
			return nil, net.ErrClosed
		}
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return l.addr
}

// protocolMux splits incoming TCP connections on a single port into plain HTTP and TLS
// listeners by peeking the first byte (0x16 = TLS Handshake record) when TLS is enabled.
type protocolMux struct {
	root   net.Listener
	httpLn *chanListener
	tlsLn  *chanListener
	useTLS func() bool

	closeOnce sync.Once
	closed    chan struct{}
}

func newProtocolMux(root net.Listener, useTLS func() bool) *protocolMux {
	m := &protocolMux{
		root:   root,
		httpLn: newChanListener(root.Addr()),
		tlsLn:  newChanListener(root.Addr()),
		useTLS: useTLS,
		closed: make(chan struct{}),
	}
	go m.acceptLoop()
	return m
}

func (m *protocolMux) HTTPListener() net.Listener { return m.httpLn }
func (m *protocolMux) TLSListener() net.Listener  { return m.tlsLn }

func (m *protocolMux) Close() error {
	var err error
	m.closeOnce.Do(func() {
		close(m.closed)
		err = m.root.Close()
		_ = m.httpLn.Close()
		_ = m.tlsLn.Close()
	})
	return err
}

func (m *protocolMux) acceptLoop() {
	for {
		conn, err := m.root.Accept()
		if err != nil {
			select {
			case <-m.closed:
				return
			default:
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				_ = m.Close()
				return
			}
		}
		go m.dispatch(conn)
	}
}

func (m *protocolMux) dispatch(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var first [1]byte
	n, err := conn.Read(first[:])
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil || n == 0 {
		_ = conn.Close()
		return
	}

	wrapped := &prefixConn{Conn: conn, first: first[0]}
	target := m.httpLn
	if first[0] == 0x16 && m.useTLS != nil && m.useTLS() {
		target = m.tlsLn
	}
	select {
	case target.ch <- wrapped:
	case <-target.closed:
		_ = conn.Close()
	case <-m.closed:
		_ = conn.Close()
	}
}
