// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Row L15 of the lifecycle matrix in TESTING.md, server: Shutdown closes the
// client sockets outside the server's lock and concurrently, and it returns
// when its context ends however many TLS peers do not read the close_notify
// of their connection; the closes it gives up on are counted and their
// sockets closed, so that no goroutine of the server outlives them. The
// server runs on in-memory connections, inside a testing/synctest bubble:
// time is the bubble's fake clock, and the bubble fails the test if a
// goroutine is left when it ends.

// closeNotifyTimeout is the write deadline crypto/tls sets for the
// close_notify of tls.Conn.Close.
const closeNotifyTimeout = 5 * time.Second

// pipeListener is a net.Listener whose connections are the server ends of
// net.Pipe pairs that dial creates. A net.Pipe has no buffer: a write waits
// until the peer reads.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeListenerAddr{} }

type pipeListenerAddr struct{}

func (pipeListenerAddr) Network() string { return "pipe" }
func (pipeListenerAddr) String() string  { return "pipe" }

// dial returns the client end of a new connection, once the server accepted it.
func (l *pipeListener) dial(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	select {
	case l.conns <- server:
	case <-l.done:
		t.Fatal("dial: the listener is closed")
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// pipeTLS is a tcp+tls server on a pipeListener with the PKI of the
// end-to-end tests. now is the time the certificates are checked against: the
// bubble's clock starts in 2000.
type pipeTLS struct {
	server *Server
	ln     *pipeListener
	pki    *e2ePKIData
	now    time.Time
}

func startPipeTLSServer(t *testing.T, pki *e2ePKIData, now time.Time, mut func(*ServerConfig)) *pipeTLS {
	t.Helper()
	conf := &ServerConfig{
		URL:        "tcp+tls://pipe",
		MaxClients: 16,
		// Every connection comes from one source, "pipe".
		MaxPendingPerHost: UnlimitedPendingPerHost,
		TLSServerCert:     &pki.serverCert,
		TLSClientCAs:      pki.ca.pool,
		ConfigureTLS: TLSConfigurerFunc(func(c *tls.Config) error {
			c.Time = func() time.Time { return now }
			// A session ticket is written after the handshake, and a peer
			// on a net.Pipe that does not read would hold it.
			c.SessionTicketsDisabled = true
			return nil
		}),
	}
	if mut != nil {
		mut(conf)
	}
	ms, err := NewServer(conf, &fnHandler{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln := newPipeListener()
	ms.listen = func(string, string) (net.Listener, error) { return ln, nil }
	if err := ms.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return &pipeTLS{server: ms, ln: ln, pki: pki, now: now}
}

// connect opens a TLS connection to the server and completes its handshake.
func (p *pipeTLS) connect(t *testing.T) *tls.Conn {
	t.Helper()
	c := tls.Client(p.ln.dial(t), &tls.Config{
		RootCAs:      p.pki.ca.pool,
		Certificates: []tls.Certificate{p.pki.clientCert},
		ServerName:   "localhost",
		Time:         func() time.Time { return p.now },
	})
	if err := c.HandshakeContext(context.Background()); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	return c
}

// connectSilent opens n TLS connections that never read after their handshake,
// and returns once the server serves all of them.
func (p *pipeTLS) connectSilent(t *testing.T, n int) {
	t.Helper()
	for range n {
		p.connect(t)
	}
	synctest.Wait()
	if got := e2eServerConns(p.server); got != n {
		t.Fatalf("the server serves %d connections, want %d", got, n)
	}
}

// Shutdown with four TLS peers that do not read returns when its context
// ends, not after a close_notify bound per peer, and does not hold the
// server's lock while it closes them. The four closes it gave up on are
// counted, and their sockets closed: every goroutine of the server ends.
func TestServerL15_ShutdownWithTLSPeersThatDoNotRead(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		const peers = 4
		p := startPipeTLSServer(t, pki, now, nil)
		p.connectSilent(t, peers)

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		var err error
		returned := make(chan struct{})
		go func() {
			err = p.server.Shutdown(ctx)
			close(returned)
		}()

		// Every close waits for its peer to read the close_notify.
		synctest.Wait()
		if !p.server.lock.TryLock() {
			t.Fatal("Shutdown holds the server's lock while it closes the connections")
		}
		p.server.lock.Unlock()

		<-returned
		if d := time.Since(start); d != time.Second {
			t.Errorf("Shutdown returned after %v, want 1s (its context)", d)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Shutdown = %v, want context.DeadlineExceeded", err)
		}
		if got := p.server.abandonedCloses.Load(); got != peers {
			t.Errorf("abandoned closes = %d, want %d", got, peers)
		}

		// The sockets are closed: the connections' goroutines end, without
		// waiting out the close_notify bound.
		synctest.Wait()
		if d := time.Since(start); d != time.Second {
			t.Errorf("the server's goroutines ended after %v, want 1s", d)
		}
		if got := e2eServerConns(p.server); got != 0 {
			t.Errorf("the server still tracks %d connections", got)
		}
	})
}

// Stop has no deadline: the closes run concurrently, so four TLS peers that
// do not read cost one close_notify bound, not four, and nothing is
// abandoned.
func TestServerL15_StopClosesTLSPeersConcurrently(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		const peers = 4
		p := startPipeTLSServer(t, pki, now, nil)
		p.connectSilent(t, peers)

		start := time.Now()
		if err := p.server.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if d := time.Since(start); d != closeNotifyTimeout {
			t.Errorf("Stop returned after %v, want %v (one close_notify bound)", d, closeNotifyTimeout)
		}
		if got := p.server.abandonedCloses.Load(); got != 0 {
			t.Errorf("abandoned closes = %d, want 0", got)
		}
	})
}

// Peers that read get their close_notify: a Shutdown with time to spare
// closes every connection in order, returns nil at once and abandons nothing.
func TestServerShutdown_TLSPeersReceiveCloseNotify(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		const peers = 3
		p := startPipeTLSServer(t, pki, now, nil)
		reads := make(chan error, peers)
		for range peers {
			c := p.connect(t)
			go func() {
				_, err := c.Read(make([]byte, 1))
				reads <- err
			}()
		}
		synctest.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		if err := p.server.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("Shutdown returned after %v, want at once", d)
		}
		for range peers {
			if err := <-reads; !errors.Is(err, io.EOF) {
				t.Errorf("peer read = %v, want io.EOF (close_notify)", err)
			}
		}
		if got := p.server.abandonedCloses.Load(); got != 0 {
			t.Errorf("abandoned closes = %d, want 0", got)
		}
	})
}
