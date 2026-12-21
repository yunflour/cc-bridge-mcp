package core

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// builtinSSHTunnel runs a pure-Go SSH reverse port-forwarding tunnel (equivalent to
// `ssh -R 80:127.0.0.1:<localPort> <user>@<host> -p <port>`), enabling tunnl.gg and
// localhost.run on platforms without an external ssh binary (including Android).
type builtinSSHTunnel struct {
	client  *ssh.Client
	ln      net.Listener
	session *ssh.Session
	done    chan error
	once    sync.Once
}

func (t *builtinSSHTunnel) Close() {
	t.once.Do(func() {
		if t.session != nil {
			_ = t.session.Close()
		}
		if t.ln != nil {
			_ = t.ln.Close()
		}
		if t.client != nil {
			_ = t.client.Close()
		}
	})
}

func startBuiltinSSHTunnel(ctx context.Context, host string, port int, user string, localPort int, onLine func(string)) (*builtinSSHTunnel, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate ephemeral ssh key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, fmt.Errorf("create ssh signer: %w", err)
	}

	if user == "" {
		user = "localmcp"
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}

	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", addr, err)
	}
	client := ssh.NewClient(c, chans, reqs)

	// Open remote reverse forwarding on port 80.
	// Try 0.0.0.0:80 first, then localhost:80 to match OpenSSH `-R 80:...` across servers.
	ln, err := client.Listen("tcp", "0.0.0.0:80")
	if err != nil {
		ln, err = client.Listen("tcp", "localhost:80")
		if err != nil {
			_ = client.Close()
			return nil, fmt.Errorf("remote forward 80: %w", err)
		}
	}

	sess, err := client.NewSession()
	if err != nil {
		_ = ln.Close()
		_ = client.Close()
		return nil, fmt.Errorf("ssh session: %w", err)
	}

	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		_ = ln.Close()
		_ = client.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		_ = ln.Close()
		_ = client.Close()
		return nil, err
	}

	// Request a lightweight PTY when supported so tunnel servers print banner URLs immediately;
	// ignore PTY errors since some servers work with plain shell/exec.
	_ = sess.RequestPty("xterm", 24, 80, ssh.TerminalModes{
		ssh.ECHO: 0,
	})
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		_ = ln.Close()
		_ = client.Close()
		return nil, fmt.Errorf("ssh shell: %w", err)
	}

	tun := &builtinSSHTunnel{
		client:  client,
		ln:      ln,
		session: sess,
		done:    make(chan error, 1),
	}

	scanPipe := func(r io.Reader) {
		if r == nil || onLine == nil {
			return
		}
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			onLine(sc.Text())
		}
	}
	go scanPipe(stdout)
	go scanPipe(stderr)

	// Forward incoming remote connections to 127.0.0.1:<localPort>.
	localTarget := net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))
	go func() {
		for {
			remoteConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(rc net.Conn) {
				defer rc.Close()
				lc, err := net.DialTimeout("tcp", localTarget, 10*time.Second)
				if err != nil {
					return
				}
				defer lc.Close()
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, _ = io.Copy(lc, rc)
					if tc, ok := lc.(*net.TCPConn); ok {
						_ = tc.CloseWrite()
					}
				}()
				go func() {
					defer wg.Done()
					_, _ = io.Copy(rc, lc)
				}()
				wg.Wait()
			}(remoteConn)
		}
	}()

	// Periodic SSH keepalive (matching ServerAliveInterval=30).
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				tun.Close()
				return
			case <-ticker.C:
				_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				if err != nil {
					tun.Close()
					return
				}
			}
		}
	}()

	// Wait for connection exit.
	go func() {
		waitErr := client.Wait()
		tun.Close()
		tun.done <- waitErr
		close(tun.done)
	}()

	return tun, nil
}
