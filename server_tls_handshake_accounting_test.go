// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The TLS callbacks of a tcp+tls server and the context they run with:
// rows C1 (a callback that blocks), C5 (every slot taken), C6 (the account
// kept across a restart) and C11 (a shutdown while a callback runs) of the
// concurrency matrix of otfabric/engineering. A connection closed during its
// handshake to make room for a newer one stays counted while its callback
// runs; the server runs inside a testing/synctest bubble on in-memory
// connections (see server_shutdown_close_test.go), which fails the test if a
// goroutine is left when it ends.

// tlsGate is a TLS callback of the server that blocks until it is released.
// honour: it returns when the handshake's context ends, too.
type tlsGate struct {
	honour  bool
	release chan struct{}
	// entered and running count the calls made and the calls not returned.
	entered, running atomic.Int64
	// causes receives the cause of the handshake's context of every call
	// that returned because it ended.
	causes chan error
}

func newTLSGate(honour bool) *tlsGate {
	return &tlsGate{honour: honour, release: make(chan struct{}), causes: make(chan error, 64)}
}

func (g *tlsGate) wait(ctx context.Context) error {
	g.entered.Add(1)
	g.running.Add(1)
	defer g.running.Add(-1)
	var done <-chan struct{}
	if g.honour {
		done = ctx.Done()
	}
	select {
	case <-g.release:
		return nil
	case <-done:
		g.causes <- context.Cause(ctx)
		return ctx.Err()
	}
}

// tlsCallback installs g as one TLS callback of the server's configuration.
type tlsCallback struct {
	name    string
	install func(c *tls.Config, g *tlsGate)
}

var tlsCallbacks = []tlsCallback{
	{"GetCertificate", func(c *tls.Config, g *tlsGate) {
		cert := c.Certificates[0]
		c.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if err := g.wait(hello.Context()); err != nil {
				return nil, err
			}
			return &cert, nil
		}
	}},
	{"VerifyConnection", func(c *tls.Config, g *tlsGate) {
		// tls.ConnectionState carries no context: the callback cannot see
		// the handshake end.
		c.VerifyConnection = func(tls.ConnectionState) error {
			return g.wait(context.Background())
		}
	}},
}

// gatedServer is a pipeTLS server with g installed through cb, and rm as its
// ServerMetrics.
func gatedServer(t *testing.T, pki *e2ePKIData, now time.Time, maxClients uint, cb tlsCallback, g *tlsGate, rm *rejectMetrics) *pipeTLS {
	t.Helper()
	return startPipeTLSServer(t, pki, now, func(conf *ServerConfig) {
		conf.MaxClients = maxClients
		conf.Metrics = rm
		base := conf.ConfigureTLS
		conf.ConfigureTLS = TLSConfigurerFunc(func(c *tls.Config) error {
			if err := base.ConfigureTLS(c); err != nil {
				return err
			}
			cb.install(c, g)
			return nil
		})
	})
}

// start begins a TLS handshake with the server on a new connection and
// returns without waiting for it: the handshake ends when the server answers
// or closes the connection. The test ends it at its end.
func (p *pipeTLS) start(t *testing.T) {
	t.Helper()
	c := tls.Client(p.ln.dial(t), &tls.Config{
		RootCAs:      p.pki.ca.pool,
		Certificates: []tls.Certificate{p.pki.clientCert},
		ServerName:   "localhost",
		Time:         func() time.Time { return p.now },
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.HandshakeContext(ctx) }()
	synctest.Wait()
}

func (p *pipeTLS) evicted() uint {
	p.server.lock.Lock()
	defer p.server.lock.Unlock()
	return p.server.evictedHandshakes
}

func countReasons(rm *rejectMetrics, reason RejectReason) int {
	n := 0
	for _, r := range rm.snapshot() {
		if r.reason == reason {
			n++
		}
	}
	return n
}

// C1: the context of the handshake, which GetCertificate receives, ends when
// the connection is closed to make room for a newer one, when the server
// stops, and at TLSHandshakeTimeout.
func TestServerTLSHandshake_ContextEnds(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	getCert := tlsCallbacks[0]

	t.Run("replaced by a newer connection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newTLSGate(true)
			p := gatedServer(t, pki, now, 1, getCert, g, &rejectMetrics{})
			p.start(t)
			p.start(t) // replaces the first
			if cause := <-g.causes; !errors.Is(cause, ErrConnectionEnded) {
				t.Errorf("cause = %v, want ErrConnectionEnded", cause)
			}
			synctest.Wait()
			if n := p.evicted(); n != 0 {
				t.Errorf("evicted handshakes counted = %d after their goroutine ended, want 0", n)
			}
			if err := p.server.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
			if cause := <-g.causes; !errors.Is(cause, ErrServerStopped) {
				t.Errorf("cause on Stop = %v, want ErrServerStopped", cause)
			}
		})
	})

	t.Run("timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newTLSGate(true)
			p := gatedServer(t, pki, now, 1, getCert, g, &rejectMetrics{})
			start := time.Now()
			p.start(t)
			if cause := <-g.causes; !errors.Is(cause, context.DeadlineExceeded) {
				t.Errorf("cause = %v, want context.DeadlineExceeded", cause)
			}
			if d := time.Since(start); d != defaultTLSHandshakeTimeout {
				t.Errorf("the context ended after %v, want %v", d, defaultTLSHandshakeTimeout)
			}
			if err := p.server.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		})
	})
}

// C5: with every slot taken by handshakes whose callback does not return,
// newer connections replace them only while the connections replaced, still
// in their callback, number fewer than MaxClients; after that they are
// refused. The callbacks running never exceed twice MaxClients. Once they
// return, the account is empty.
func TestServerTLSHandshake_ReplacedHandshakesStayCounted(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	for _, cb := range tlsCallbacks {
		t.Run(cb.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const maxClients = 2
				g := newTLSGate(false)
				rm := &rejectMetrics{}
				p := gatedServer(t, pki, now, maxClients, cb, g, rm)
				for range 10 {
					p.start(t)
				}
				if n := g.running.Load(); n != 2*maxClients {
					t.Errorf("%d callbacks running, want %d", n, 2*maxClients)
				}
				if n := p.evicted(); n != maxClients {
					t.Errorf("evicted handshakes counted = %d, want %d", n, maxClients)
				}
				if n := countReasons(rm, RejectTLSHandshakeEvicted); n != maxClients {
					t.Errorf("%d connections replaced, want %d", n, maxClients)
				}
				if n := countReasons(rm, RejectMaxClients); n != 10-2*maxClients {
					t.Errorf("%d connections refused, want %d", n, 10-2*maxClients)
				}

				// The two handshakes that were not replaced complete and are
				// served; the replaced ones end.
				close(g.release)
				synctest.Wait()
				if n := p.evicted(); n != 0 {
					t.Errorf("evicted handshakes counted = %d after the callbacks returned, want 0", n)
				}
				if got := e2eServerConns(p.server); got != maxClients {
					t.Errorf("the server serves %d connections, want %d", got, maxClients)
				}
				if err := p.server.Stop(); err != nil {
					t.Fatalf("Stop: %v", err)
				}
			})
		})
	}
}

// C6 and C11: a Shutdown whose context ends while callbacks still run
// returns at its end; a server started again still counts the connections
// of the earlier cycle whose callback runs, so a new connection is refused
// rather than replacing one. Once the callbacks return, every goroutine of
// the server ends.
func TestServerTLSHandshake_AccountKeptAcrossRestart(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	for _, cb := range tlsCallbacks {
		t.Run(cb.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newTLSGate(false)
				rm := &rejectMetrics{}
				p := gatedServer(t, pki, now, 1, cb, g, rm)
				p.server.listen = func(string, string) (net.Listener, error) {
					p.ln = newPipeListener()
					return p.ln, nil
				}
				// The first Start used the listener of startPipeTLSServer.
				p.start(t)
				p.start(t) // replaces the first
				if n := g.running.Load(); n != 2 {
					t.Fatalf("%d callbacks running, want 2", n)
				}

				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				start := time.Now()
				if err := p.server.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("Shutdown = %v, want context.DeadlineExceeded", err)
				}
				if d := time.Since(start); d != time.Second {
					t.Errorf("Shutdown returned after %v, want 1s", d)
				}

				if err := p.server.Start(); err != nil {
					t.Fatalf("Start again: %v", err)
				}
				p.start(t)
				if n := g.running.Load(); n != 2 {
					t.Errorf("%d callbacks running after the restart, want 2", n)
				}
				if n := countReasons(rm, RejectMaxClients); n != 1 {
					t.Errorf("%d connections refused after the restart, want 1", n)
				}

				close(g.release)
				synctest.Wait()
				if n := p.evicted(); n != 0 {
					t.Errorf("evicted handshakes counted = %d after the callbacks returned, want 0", n)
				}
				if got := e2eServerConns(p.server); got != 0 {
					t.Errorf("the server still tracks %d connections", got)
				}
				if c := p.connect(t); c == nil {
					t.Fatal("no connection after the callbacks returned")
				}
				if err := p.server.Stop(); err != nil {
					t.Fatalf("Stop: %v", err)
				}
			})
		})
	}
}

// A connection replaced before its goroutine made its context starts with
// that context cancelled: its handshake does not begin, it is reported failed
// with a cause matching ErrConnectionEnded, and once its goroutine ends it is
// no longer counted.
func TestServerTLSHandshake_ReplacedBeforeContext(t *testing.T) {
	pki := e2ePKI(t)
	rec := &secRecorder{}
	ms, err := NewServer(&ServerConfig{
		URL: "tcp+tls://127.0.0.1:0", TLSServerCert: &pki.serverCert, TLSClientCAs: pki.ca.pool,
		Logger: NopLogger(), Metrics: rec,
	}, holdingOne())
	if err != nil {
		t.Fatal(err)
	}
	run := &serverRun{wg: &sync.WaitGroup{}}
	run.ctx, run.cancel = context.WithCancelCause(context.Background())
	defer run.cancel(nil)
	c1, c2 := net.Pipe()
	defer func() { _ = c2.Close() }()
	sc := &serverConn{conn: c1, evicted: true, lingering: true}
	ms.evictedHandshakes = 1
	run.wg.Add(1)
	ms.handleTCPClient(run, c1, 9, sc)
	if ms.evictedHandshakes != 0 {
		t.Errorf("evicted handshakes counted = %d after the goroutine ended, want 0", ms.evictedHandshakes)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.handshakes) != 1 || !errors.Is(rec.handshakes[0].Err, ErrConnectionEnded) {
		t.Fatalf("handshakes reported = %+v, want one failed with ErrConnectionEnded", rec.handshakes)
	}
}
