// SPDX-License-Identifier: MIT

package modbus

// Bounds the library owns where it waits for the application's code (v1.31.0).
// Each test fails at v1.30.0.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const boundHour = time.Hour

// released waits for a call the test held and then let go, and logs its
// outcome: what it returns after its release is not what the test checks.
func released(t *testing.T, what string, done <-chan error) {
	t.Helper()
	if err := <-done; err != nil {
		t.Logf("%s after its release: %v", what, err)
	}
}

// waitOrHour waits for done for up to an hour of the bubble's fake time and
// reports whether it came.
func waitOrHour(done <-chan error) (error, bool) {
	select {
	case err := <-done:
		return err, true
	case <-time.After(boundHour):
		return nil, false
	}
}

// Server.Stop, which is Shutdown(context.Background()), and a Shutdown whose
// context does not end, wait for a RequestHandler that ignores the stop at
// most ServerConfig.StopTimeout, also when Stop is called from another
// handler: they then return an error matching context.DeadlineExceeded,
// abandon the handler and count it in AbandonedCallbacks until it returns.
// Up to v1.30.0 they waited without a bound of the library.
func TestServerC4_StopBoundedWhileHandlerIgnoresTheStop(t *testing.T) {
	for _, name := range []string{"Stop", "Shutdown(Background)", "StopFromAnotherHandler"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newBlockFirst(1)
				var ms *Server
				stopFromHandler := make(chan error, 1)
				if name == "StopFromAnotherHandler" {
					h.inputRegs = func(*InputRegistersRequest) ([]uint16, error) {
						stopFromHandler <- ms.Stop()
						return []uint16{1}, nil
					}
				}
				ms, ln := startPipeServer(t, h, func(*ServerConfig) {})
				blocked := ln.offer(t)
				sendRead(blocked, 1)
				synctest.Wait()
				if h.calls.Load() != 1 {
					t.Fatalf("the handler was not entered")
				}
				start := time.Now()
				var done <-chan error
				switch name {
				case "Stop":
					done = isoGo(ms.Stop)
				case "Shutdown(Background)":
					done = isoGo(func() error { return ms.Shutdown(context.Background()) })
				default:
					other := ln.offer(t)
					go func() {
						_, _ = other.Write(rawRequestFrame(2, 1, byte(FCReadInputRegisters), u16(0, 1)))
					}()
					done = stopFromHandler
				}
				err, ok := waitOrHour(done)
				if !ok {
					t.Errorf("%s has not returned after %v: it waits, without a bound of the library, for a RequestHandler that ignores the stop", name, boundHour)
				} else {
					if d := time.Since(start); d != defaultStopTimeout {
						t.Errorf("%s returned after %v, want StopTimeout (%v)", name, d, defaultStopTimeout)
					}
					if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "StopTimeout") {
						t.Errorf("%s = %v, want context.DeadlineExceeded at StopTimeout", name, err)
					}
					// A Stop from a handler counts that handler too while it
					// runs (since v1.32.0 the server does not tell which
					// goroutine calls it): it returns now.
					synctest.Wait()
					if n := ms.AbandonedCallbacks(); n != 1 {
						t.Errorf("AbandonedCallbacks = %d, want 1 (the handler that ignores the stop)", n)
					}
				}
				close(h.release)
				if !ok {
					released(t, "done", done)
				}
				synctest.Wait()
				if n := ms.AbandonedCallbacks(); n != 0 {
					t.Errorf("AbandonedCallbacks = %d once the handler returned, want 0", n)
				}
			})
		})
	}
}

// Client.Close reports the closes to ClientConnectionMetrics, and logs the
// failures of Dialer connection methods, on goroutines of the library's
// (since v1.31.0): an observer or a Logger that blocks does not hold Close
// past its bound. Up to v1.30.0 Close called them itself, after its bounded
// wait, and waited for them without a bound.
func TestClientC11_CloseBoundedWhileObserverBlocks(t *testing.T) {
	t.Run("ClientConnectionMetrics", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var entered atomic.Bool
			d := &isoDialer{}
			c := isoClient(t, Config{
				Dialer: d.Dial,
				Metrics: &isoMetrics{conn: func(ev ClientConnectionEvent) {
					if ev.Kind == ClientConnectionClosed && entered.CompareAndSwap(false, true) {
						<-release
					}
				}},
			})
			if _, err := isoRead(c); err != nil {
				t.Fatalf("read: %v", err)
			}
			done := isoGo(c.Close)
			_, ok := waitOrHour(done)
			if !ok {
				t.Errorf("Close has not returned after %v (Config.Timeout %v): it reports the closed connection to a ClientConnectionMetrics that blocks", boundHour, isoTimeout)
			}
			close(release)
			if !ok {
				released(t, "done", done)
			}
		})
	})
	t.Run("Logger", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var entered atomic.Bool
			d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
				c, peer := net.Pipe()
				go isoDevice(peer, nil)
				return &panickyCloseConn{Conn: c}, nil
			}}
			c := isoClient(t, Config{
				Dialer: d.Dial,
				Logger: &errorfLogger{errorf: func() {
					if entered.CompareAndSwap(false, true) {
						<-release
					}
				}},
			})
			if _, err := isoRead(c); err != nil {
				t.Fatalf("read: %v", err)
			}
			done := isoGo(c.Close)
			_, ok := waitOrHour(done)
			if !ok {
				t.Errorf("Close has not returned after %v (Config.Timeout %v): it logs a Dialer connection's failure through a Logger that blocks", boundHour, isoTimeout)
			}
			close(release)
			if !ok {
				released(t, "done", done)
			}
		})
	})
}

type panickyCloseConn struct{ net.Conn }

func (c *panickyCloseConn) Close() error {
	_ = c.Conn.Close()
	panic("Close panics")
}

type errorfLogger struct{ errorf func() }

func (*errorfLogger) Debugf(string, ...any) {}
func (*errorfLogger) Infof(string, ...any)  {}
func (*errorfLogger) Warnf(string, ...any)  {}
func (l *errorfLogger) Errorf(string, ...any) {
	if l.errorf != nil {
		l.errorf()
	}
}

// A pool request dials its connection with Config.Dialer while it holds a
// slot of the pool. Since v1.31.0 the dial runs on a goroutine of its own and
// the request waits for it at most Config.DialTimeout: a Dialer that does not
// honour its context then keeps neither the request nor the slot, and a
// request that found every slot so held gets one. Up to v1.30.0 both waited
// for the Dialer without a bound of the library (C5).
func TestClientC5_PoolDialerThatIgnoresItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var dials atomic.Int32
		dialer := func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials.Add(1)
			<-release // ignores ctx
			return nil, errors.New("dial refused")
		}
		c := isoClient(t, Config{Dialer: dialer, MaxConns: 2})
		read := func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 1)
			return err
		}
		a := isoGo(read)
		b := isoGo(read)
		synctest.Wait()
		third := isoGo(read)
		_, okA := waitOrHour(a)
		if !okA {
			t.Errorf("a pool request whose Dialer ignores its context has not returned after %v (DialTimeout %v, Timeout %v): the request waits for the Dialer without a bound (C1)", boundHour, isoDialTimeout, isoTimeout)
		}
		_, okThird := waitOrHour(third)
		if !okThird {
			t.Errorf("a request that finds both slots held by such dials has not returned after %v: it waits for a slot until its context ends (C5)", boundHour)
		}
		close(release)
		released(t, "b", b)
		if !okA {
			released(t, "a", a)
		}
		if !okThird {
			released(t, "third", third)
		}
	})
}

// ClientConnectionMetrics events are delivered on a goroutine of the
// library's, in order (since v1.31.0): an observer that blocks on request
// B's event does not hold request A. Up to v1.30.0 whichever request first
// drained the events delivered them, and A, whose own events were all
// delivered, could be held delivering B's (C1).
func TestClientC1_ConnObserverHoldsOnlyItsOwnRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gateA := make(chan struct{})
		gateB := make(chan struct{})
		var mu sync.Mutex
		blockedOn := map[ClientConnectionEventKind]int{}
		d := &isoDialer{}
		var opened atomic.Bool
		c := isoClient(t, Config{
			Dialer: d.Dial,
			Metrics: &isoMetrics{conn: func(ev ClientConnectionEvent) {
				if !opened.Load() {
					return // Open's dial
				}
				mu.Lock()
				blockedOn[ev.Kind]++
				first := blockedOn[ev.Kind] == 1
				mu.Unlock()
				switch {
				case ev.Kind == ClientConnectionDiscarded && first:
					<-gateA // A's own event
				case ev.Kind == ClientConnectionDialed && first:
					<-gateB // B's event
				}
			}},
		})
		opened.Store(true)
		d.drop(0)
		// A: fails on the dropped connection and delivers its discard,
		// where the observer blocks.
		a := isoGo(func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 1)
			return err
		})
		synctest.Wait()
		// B: re-dials and is served; its dial event is left to A.
		if _, err := isoRead(c); err != nil {
			t.Fatalf("B: %v", err)
		}
		close(gateA)
		synctest.Wait()
		returned := false
		select {
		case err := <-a:
			returned = true
			if err == nil {
				t.Error("request A succeeded on the connection the device dropped")
			}
		default:
			t.Errorf("request A, whose own events are all delivered, is held by ClientConnectionMetrics blocking on request B's dial event")
		}
		close(gateB)
		if !returned {
			released(t, "a", a)
		}
	})
}

// The methods of an error a Config.Dialer connection returns are the
// application's code. The client calls them on the connection's goroutine,
// never while a request holds the turn: a Timeout that blocks is bound like
// the Read that returned the error (the request's deadline plus the grace),
// and another request is served once the connection is abandoned. One that
// panics fails its request, one that calls runtime.Goexit fails it with
// ErrCallbackExited; either way the client goes on. Up to v1.30.0 the
// request called them itself, holding the turn, and a panic reached its
// caller.
func TestClientC1_ErrorMethodsRunWithoutTheTurn(t *testing.T) {
	for _, mode := range []string{"blocks", "panics", "exits"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				entered := make(chan struct{})
				var once atomic.Bool
				e := &slowTimeoutError{block: func() {
					if !once.CompareAndSwap(false, true) {
						return
					}
					close(entered)
					switch mode {
					case "blocks":
						<-release
					case "panics":
						panic("Timeout panics")
					default:
						runtime.Goexit()
					}
				}}
				d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
					if n == 0 {
						return &failingReadConn{err: e}, nil
					}
					return nil, nil
				}}
				c := isoClient(t, Config{Dialer: d.Dial})
				a := make(chan error, 1)
				go func() {
					var err error
					defer func() {
						if v := recover(); v != nil {
							err = fmt.Errorf("the request panicked: %v", v)
						}
						a <- err
					}()
					_, err = c.ReadHoldingRegisters(context.Background(), 1, 0, 1)
				}()
				<-entered
				start := time.Now()
				ctx, cancel := context.WithTimeout(context.Background(), boundHour)
				defer cancel()
				if _, err := c.ReadHoldingRegisters(ctx, 1, 0, 2); err != nil || time.Since(start) > isoTimeout+dialerConnGrace {
					t.Errorf("another request: %v after %v while the first request's error method %s, want served within %v", err, time.Since(start), mode, isoTimeout+dialerConnGrace)
				}
				close(release)
				err, ok := waitOrHour(a)
				switch {
				case !ok:
					t.Fatal("the first request has not returned")
				case mode == "blocks" && !errors.Is(err, ErrRequestTimedOut):
					t.Errorf("first request: %v, want ErrRequestTimedOut", err)
				case mode == "panics" && (err == nil || !strings.Contains(err.Error(), "did not return normally")):
					t.Errorf("first request: %v, want an error saying the method did not return normally", err)
				case mode == "exits" && !errors.Is(err, ErrCallbackExited):
					t.Errorf("first request: %v, want ErrCallbackExited", err)
				}
				synctest.Wait()
			})
		})
	}
}

type slowTimeoutError struct{ block func() }

func (e *slowTimeoutError) Error() string { return "read failed" }
func (e *slowTimeoutError) Timeout() bool { e.block(); return false }

type fixedAddr struct{}

func (fixedAddr) Network() string { return "tcp" }
func (fixedAddr) String() string  { return "192.0.2.1:502" }

// failingReadConn accepts every write and fails every read with err.
type failingReadConn struct{ err error }

func (c *failingReadConn) Read([]byte) (int, error)         { return 0, c.err }
func (c *failingReadConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *failingReadConn) Close() error                     { return nil }
func (c *failingReadConn) LocalAddr() net.Addr              { return fixedAddr{} }
func (c *failingReadConn) RemoteAddr() net.Addr             { return fixedAddr{} }
func (c *failingReadConn) SetDeadline(time.Time) error      { return nil }
func (c *failingReadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *failingReadConn) SetWriteDeadline(time.Time) error { return nil }

// At most MaxConns+1 Config.Dialer connections (2 for a single connection)
// are kept running abandoned, with a pool too: since v1.31.0 the client
// counts the connections in use and being dialled with the abandoned ones.
// Up to v1.30.0 the check counted only the abandoned ones, before each dial,
// so the requests holding the other slots dialled while the count was below
// the limit, and their connections were abandoned after it: 2*MaxConns.
func TestClientC6_PoolAbandonedConnsAtMostMaxConnsPlusOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
			return &stuckReadConn{release: release}, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial, MaxConns: 2})
		round := func() {
			x, y := isoGo(func() error { _, err := isoRead(c); return err }), isoGo(func() error { _, err := isoRead(c); return err })
			released(t, "x", x)
			released(t, "y", y)
		}
		round()
		round()
		if n := c.Info().AbandonedConns; n > 3 {
			t.Errorf("AbandonedConns = %d with MaxConns 2: the release note promises at most MaxConns+1 = 3", n)
		}
		close(release)
		synctest.Wait()
	})
}

// stuckReadConn's Read ignores its deadlines until release is closed.
type stuckReadConn struct{ release chan struct{} }

func (c *stuckReadConn) Read([]byte) (int, error) {
	<-c.release
	return 0, net.ErrClosed
}
func (c *stuckReadConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *stuckReadConn) Close() error                     { return nil }
func (c *stuckReadConn) LocalAddr() net.Addr              { return fixedAddr{} }
func (c *stuckReadConn) RemoteAddr() net.Addr             { return fixedAddr{} }
func (c *stuckReadConn) SetDeadline(time.Time) error      { return nil }
func (c *stuckReadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *stuckReadConn) SetWriteDeadline(time.Time) error { return nil }

// On tcp+tls, crypto/tls calls ClientSessionCache.Put for a TLS 1.3
// NewSessionTicket inside Read, on the goroutine of the request that reads
// while it holds the single connection's turn. Since v1.31.0 the client
// runs Put on a goroutine of its own: a Put that blocks holds no request. Up
// to v1.30.0 it held every other request of the client until its context
// ended. Real loopback TCP (crypto/tls over net.Pipe would deadlock on the
// post-handshake write), with real-time bounds.
func TestClientC1_TLSSessionCacheRunsWithoutTheTurn(t *testing.T) {
	cert, pool := selfSignedCert(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() { _ = ln.Close() }()
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { isoDevice(conn, nil) })
		}
	})
	cache := &blockingSessionCache{entered: make(chan struct{}), release: make(chan struct{})}
	unblocked := false
	defer func() {
		if !unblocked {
			close(cache.release)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	c, err := New(Config{
		URL:           "tcp+tls://127.0.0.1:" + strconv.Itoa(port),
		Timeout:       2 * time.Second,
		TLSClientCert: &cert,
		TLSRootCAs:    pool,
		ConfigureTLS: TLSConfigurerFunc(func(cfg *tls.Config) error {
			cfg.ClientSessionCache = cache
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	a := isoGo(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := c.ReadHoldingRegisters(ctx, 1, 0, 1)
		return err
	})
	select {
	case <-cache.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("ClientSessionCache.Put was not called within 10s")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	_, err = c.ReadHoldingRegisters(ctx, 1, 0, 1)
	if d := time.Since(start); err != nil || d > time.Second {
		t.Errorf("another request took %v (%v) while ClientSessionCache.Put of the first blocks: the TLS callback runs while the request holds the connection's turn", d.Round(time.Millisecond), err)
	}
	close(cache.release)
	unblocked = true
	released(t, "a", a)
}

type blockingSessionCache struct {
	once     atomic.Bool
	entered  chan struct{}
	release  chan struct{}
	mu       sync.Mutex
	sessions map[string]*tls.ClientSessionState
}

func (c *blockingSessionCache) Get(key string) (*tls.ClientSessionState, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.sessions[key]
	return s, ok
}

func (c *blockingSessionCache) Put(key string, cs *tls.ClientSessionState) {
	if c.once.CompareAndSwap(false, true) {
		close(c.entered)
		<-c.release
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessions == nil {
		c.sessions = map[string]*tls.ClientSessionState{}
	}
	c.sessions[key] = cs
}

// selfSignedCert returns a self-signed certificate for 127.0.0.1 usable by both
// ends, and a pool that trusts it.
func selfSignedCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "modbus-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// A Dialer that calls runtime.Goexit during the single connection's re-dial
// must not leave the client unable to dial again (C10): the next request
// after it must get a connection.
func TestClientC10_RedialDialerThatExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n == 1 {
				runtime.Goexit()
			}
			return nil, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		d.drop(0)
		synctest.Wait()
		if _, err := isoRead(c); err == nil {
			t.Fatal("the request on the dropped connection succeeded")
		}
		_, _ = isoRead(c) // runs the exiting re-dial
		synctest.Wait()
		for i := range 3 {
			if took, err := isoRead(c); err != nil {
				t.Errorf("request %d after the re-dial's Dialer exited: %v after %v, want served (dials so far: %d)", i, err, took, d.dials())
			}
		}
	})
}

// Open, and the pre-warm of a pool's MinConns connections, wait for a
// Config.Dialer that does not honour its context at most Config.DialTimeout
// (since v1.31.0; up to v1.30.0 without a bound of the library): Open then
// fails with an error that reports a timeout, the client stays closed, and a
// connection the Dialer returns later is closed, not used.
func TestClientC6_OpenDialerThatIgnoresItsContext(t *testing.T) {
	for _, tc := range []struct {
		name               string
		minConns, maxConns int
	}{
		{"single", 0, 0},
		{"pool pre-warm", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				var closed atomic.Int32
				dialer := func(context.Context, string, string) (net.Conn, error) {
					<-release // ignores ctx
					c, peer := net.Pipe()
					_ = peer.Close()
					return &closeHookConn{Conn: c, onClose: func() { closed.Add(1) }}, nil
				}
				c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout, DialTimeout: isoDialTimeout,
					Dialer: dialer, MinConns: tc.minConns, MaxConns: tc.maxConns})
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				start := time.Now()
				opened := isoGo(c.Open)
				err, ok := waitOrHour(opened)
				if !ok {
					t.Fatalf("Open has not returned after %v: it waits for the Dialer without a bound of the library", boundHour)
				}
				if d := time.Since(start); d != isoDialTimeout {
					t.Errorf("Open returned after %v, want DialTimeout (%v)", d, isoDialTimeout)
				}
				var ne net.Error
				if !errors.Is(err, ErrRequestTimedOut) || !errors.Is(err, context.DeadlineExceeded) ||
					!errors.As(err, &ne) || !ne.Timeout() {
					t.Errorf("Open = %v, want a timeout", err)
				}
				if c.Info().IsOpen {
					t.Error("the client is open after Open failed")
				}
				close(release)
				synctest.Wait()
				if n := closed.Load(); n != 1 {
					t.Errorf("%d connections the Dialer returned late were closed, want 1", n)
				}
			})
		})
	}
}
