// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/lane"
)

// The client's callbacks and the connection a request holds: rows C1, C2, C3,
// C5, C6, C8, C10 and C11 of the concurrency matrix of otfabric/engineering
// (TESTING.md). A request of a single-connection client holds the
// connection's turn while it dials and exchanges, and one of a pool holds its
// slot; every other request waits for them. Up to v1.28.0 the observers
// (AttemptMetrics, ResponseAnomalyMetrics, ClientConnectionMetrics,
// TLSHandshakeMetrics), the Logger, the RetryPolicy, the wait between two
// attempts and the re-dial ran while the turn or slot was held. The tests run
// on in-memory connections inside a testing/synctest bubble: time is the
// bubble's fake clock, and the bubble fails the test if a goroutine is left
// when it ends. Each of them fails at v1.28.0; they use no identifier newer
// than v1.28.0, so that they can be run against it.

const (
	isoTimeout     = time.Second
	isoDialTimeout = 3 * time.Second
)

// isoDevice answers the Modbus/TCP requests it reads on conn (function codes
// 3 and 4) with zero registers, until conn is closed. For the n-th request
// (from 0) for which stale reports true, it first sends the answer under
// another transaction ID, which the client skips: a ResponseAnomaly, and a
// warning for the Logger.
func isoDevice(conn net.Conn, stale func(n int) bool) {
	defer func() { _ = conn.Close() }()
	hdr := make([]byte, 7)
	for n := 0; ; n++ {
		if _, err := io.ReadFull(conn, hdr); err != nil {
			return
		}
		body := make([]byte, int(binary.BigEndian.Uint16(hdr[4:6]))-1)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		qty := int(binary.BigEndian.Uint16(body[3:5]))
		res := make([]byte, 9+2*qty)
		copy(res[0:2], hdr[0:2])
		binary.BigEndian.PutUint16(res[4:6], uint16(3+2*qty))
		res[6] = hdr[6]
		res[7] = body[0]
		res[8] = byte(2 * qty)
		if stale != nil && stale(n) {
			old := append([]byte(nil), res...)
			binary.BigEndian.PutUint16(old[0:2], binary.BigEndian.Uint16(res[0:2])+0x100)
			if _, err := conn.Write(old); err != nil {
				return
			}
		}
		if _, err := conn.Write(res); err != nil {
			return
		}
	}
}

// isoDialer dials in-memory devices. dial(n), for the n-th dial from 0, may
// return a connection of its own, or nil for an isoDevice with stale.
type isoDialer struct {
	mu    sync.Mutex
	n     int
	stale func(dial, n int) bool
	dial  func(ctx context.Context, n int) (net.Conn, error)
	peers map[int]net.Conn
}

func (d *isoDialer) Dial(ctx context.Context, _, _ string) (net.Conn, error) {
	d.mu.Lock()
	n := d.n
	d.n++
	d.mu.Unlock()
	if d.dial != nil {
		if c, err := d.dial(ctx, n); c != nil || err != nil {
			return c, err
		}
	}
	c, peer := net.Pipe()
	d.mu.Lock()
	if d.peers == nil {
		d.peers = make(map[int]net.Conn)
	}
	d.peers[n] = peer
	d.mu.Unlock()
	var stale func(int) bool
	if d.stale != nil {
		stale = func(i int) bool { return d.stale(n, i) }
	}
	go isoDevice(peer, stale)
	return c, nil
}

func (d *isoDialer) dials() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.n
}

// drop closes the device end of the n-th connection: the next request on it
// fails and the client drops it.
func (d *isoDialer) drop(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_ = d.peers[n].Close()
}

// isoMetrics is a ClientMetrics with every client extension, each calling a
// function of its own when set.
type isoMetrics struct {
	attempt func(attempt int, err error)
	redial  func(err error)
	anomaly func(ResponseAnomaly)
	conn    func(ClientConnectionEvent)
	tls     func(TLSHandshakeInfo)
}

func (m *isoMetrics) OnRequest(uint8, FunctionCode)                     {}
func (m *isoMetrics) OnResponse(uint8, FunctionCode, time.Duration)     {}
func (m *isoMetrics) OnError(uint8, FunctionCode, time.Duration, error) {}
func (m *isoMetrics) OnTimeout(uint8, FunctionCode, time.Duration)      {}

func (m *isoMetrics) OnAttempt(_ uint8, _ FunctionCode, attempt int, _ time.Duration, err error) {
	if m.attempt != nil {
		m.attempt(attempt, err)
	}
}

func (m *isoMetrics) OnRetryDial(_ int, _ time.Duration, err error) {
	if m.redial != nil {
		m.redial(err)
	}
}

func (m *isoMetrics) OnResponseAnomaly(a ResponseAnomaly) {
	if m.anomaly != nil {
		m.anomaly(a)
	}
}

func (m *isoMetrics) OnClientConnection(ev ClientConnectionEvent) {
	if m.conn != nil {
		m.conn(ev)
	}
}

func (m *isoMetrics) OnTLSHandshake(info TLSHandshakeInfo) {
	if m.tls != nil {
		m.tls(info)
	}
}

// isoLogger is a Logger whose Warnf calls warn when set.
type isoLogger struct {
	warn func(msg string)
}

func (*isoLogger) Debugf(string, ...any) {}
func (*isoLogger) Infof(string, ...any)  {}
func (*isoLogger) Errorf(string, ...any) {}

func (l *isoLogger) Warnf(format string, args ...any) {
	if l.warn != nil {
		l.warn(format)
	}
}

// isoBlock blocks the first call of block until release is closed, and
// closes entered when that call begins.
type isoBlock struct {
	once    atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func newIsoBlock() *isoBlock {
	return &isoBlock{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *isoBlock) block() {
	if b.once.CompareAndSwap(false, true) {
		close(b.entered)
		<-b.release
	}
}

func isoClient(t *testing.T, conf Config) *Client {
	t.Helper()
	if conf.URL == "" {
		conf.URL = "tcp://device:502"
	}
	if conf.Timeout == 0 {
		conf.Timeout = isoTimeout
	}
	if conf.DialTimeout == 0 {
		conf.DialTimeout = isoDialTimeout
	}
	c, err := New(conf)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// isoRead reads two holding registers with a context of isoTimeout and
// returns the error and how long it took.
func isoRead(c *Client) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), isoTimeout)
	defer cancel()
	start := time.Now()
	_, err := c.ReadHoldingRegisters(ctx, 1, 0, 2)
	return time.Since(start), err
}

// waitLanes waits, for up to 10s of the clock it runs on, until no lane of
// the library delivers anything (connection events, the failure log, TLS
// sessions): they are delivered on goroutines of the library's. Inside a
// synctest bubble, synctest.Wait does the same.
func waitLanes() {
	for deadline := time.Now().Add(10 * time.Second); !lane.Idle() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
}

// isoGo runs fn on a goroutine and returns its error on a channel.
func isoGo(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	return done
}

func wantNotDone(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s returned (%v) while its callback still blocks", what, err)
	default:
	}
}

// C1, C8: an observer, the Logger or the RetryPolicy that blocks holds only
// its own request (ClientConnectionMetrics, since v1.31.0, not even that). Another request on the same single connection is served
// at once; the blocked one completes with its outcome unchanged once the
// callback returns. Up to v1.28.0 the other request waited for the
// connection until its context ended.
func TestClientC1_BlockingCallbackDoesNotHoldTheConnection(t *testing.T) {
	type setup struct {
		dialer *isoDialer
		conf   Config
		// prepare runs before the request that blocks.
		prepare func(t *testing.T, c *Client)
	}
	// dropFirst makes the request that blocks re-dial: the first connection
	// is closed by its device, and a request that fails on it drops it.
	dropFirst := func(t *testing.T, c *Client, d *isoDialer) {
		t.Helper()
		d.drop(0)
		synctest.Wait()
		if _, err := isoRead(c); err == nil {
			t.Fatal("the request on the dropped connection succeeded")
		}
	}
	for name, mk := range map[string]func(b *isoBlock) setup{
		"AttemptMetrics.OnAttempt": func(b *isoBlock) setup {
			return setup{dialer: &isoDialer{}, conf: Config{Metrics: &isoMetrics{attempt: func(int, error) { b.block() }}}}
		},
		"ResponseAnomalyMetrics.OnResponseAnomaly": func(b *isoBlock) setup {
			d := &isoDialer{stale: func(dial, n int) bool { return n == 0 }}
			return setup{dialer: d, conf: Config{Metrics: &isoMetrics{anomaly: func(ResponseAnomaly) { b.block() }}}}
		},
		"Logger": func(b *isoBlock) setup {
			d := &isoDialer{stale: func(dial, n int) bool { return n == 0 }}
			return setup{dialer: d, conf: Config{Logger: &isoLogger{warn: func(string) { b.block() }}}}
		},
		"AttemptMetrics.OnRetryDial": func(b *isoBlock) setup {
			d := &isoDialer{}
			return setup{dialer: d, conf: Config{Metrics: &isoMetrics{redial: func(error) { b.block() }}},
				prepare: func(t *testing.T, c *Client) { dropFirst(t, c, d) }}
		},
		"ClientConnectionMetrics": func(b *isoBlock) setup {
			d := &isoDialer{}
			return setup{dialer: d, conf: Config{Metrics: &isoMetrics{conn: func(ev ClientConnectionEvent) {
				if ev.Kind == ClientConnectionDialed && ev.Origin == ConnectionOriginRedial {
					b.block()
				}
			}}}, prepare: func(t *testing.T, c *Client) { dropFirst(t, c, d) }}
		},
		"RetryPolicy.ShouldRetry": func(b *isoBlock) setup {
			d := &isoDialer{}
			return setup{dialer: d, conf: Config{RetryPolicy: retryFunc(func(int, error) (bool, time.Duration) {
				b.block()
				return true, 0
			})}, prepare: func(t *testing.T, c *Client) { d.drop(0); synctest.Wait() }}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newIsoBlock()
				s := mk(b)
				s.conf.Dialer = s.dialer.Dial
				c := isoClient(t, s.conf)
				if s.prepare != nil {
					s.prepare(t, c)
				}
				blocked := isoGo(func() error {
					_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
					return err
				})
				<-b.entered
				synctest.Wait()

				took, err := isoRead(c)
				if err != nil || took != 0 {
					t.Errorf("another request while %s blocks: %v after %v, want served at once", name, err, took)
				}
				if name == "ClientConnectionMetrics" {
					// Since v1.31.0 the connection events are delivered on a
					// goroutine of the client's: the request does not wait
					// for them at all.
					if err := <-blocked; err != nil {
						t.Errorf("the request whose %s blocks: %v, want served", name, err)
					}
					close(b.release)
					return
				}
				wantNotDone(t, "the request whose "+name+" blocks", blocked)

				close(b.release)
				if err := <-blocked; err != nil {
					t.Errorf("the request whose %s blocked: %v, want served", name, err)
				}
			})
		})
	}
}

type retryFunc func(attempt int, err error) (bool, time.Duration)

func (f retryFunc) ShouldRetry(attempt int, err error) (bool, time.Duration) { return f(attempt, err) }

// C1: the wait a RetryPolicy asks for between two attempts does not hold the
// connection: another request is served while the first waits. Up to v1.28.0
// the turn was held for the whole wait.
func TestClientC1_RetryDelayDoesNotHoldTheConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const delay = 10 * time.Second
		d := &isoDialer{}
		var asked atomic.Int32
		c := isoClient(t, Config{Dialer: d.Dial, RetryPolicy: retryFunc(func(int, error) (bool, time.Duration) {
			asked.Add(1)
			return true, delay
		})})
		d.drop(0)
		synctest.Wait()
		retrying := isoGo(func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
			return err
		})
		synctest.Wait()
		if asked.Load() != 1 {
			t.Fatalf("RetryPolicy asked %d times, want 1", asked.Load())
		}
		if took, err := isoRead(c); err != nil || took != 0 {
			t.Errorf("a request while another waits to retry: %v after %v, want served at once", err, took)
		}
		wantNotDone(t, "the retrying request", retrying)
		time.Sleep(delay)
		if err := <-retrying; err != nil {
			t.Errorf("the retried request: %v", err)
		}
	})
}

// C1, C5: a re-dial whose Dialer does not return, and ignores its context.
// The request that needs it fails at Config.DialTimeout, as a request
// timeout; one that follows waits for that same dial within its own context
// and fails at its end; no second dial is started. Once the Dialer returns,
// its connection is used. Up to v1.28.0 the request waited for the Dialer
// without a bound, holding the connection's turn.
func TestClientC1_RedialThatDoesNotReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n == 1 {
				<-release // ignores its context
			}
			return nil, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		d.drop(0)
		synctest.Wait()
		if _, err := isoRead(c); err == nil {
			t.Fatal("the request on the dropped connection succeeded")
		}

		start := time.Now()
		first := isoGo(func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
			return err
		})
		time.Sleep(isoDialTimeout)
		synctest.Wait()
		select {
		case err := <-first:
			if !errors.Is(err, ErrRequestTimedOut) {
				t.Errorf("request during the re-dial: %v, want ErrRequestTimedOut", err)
			}
			if took := time.Since(start); took != isoDialTimeout {
				t.Errorf("request during the re-dial returned after %v, want %v", took, isoDialTimeout)
			}
		default:
			t.Errorf("the request still waits for the re-dial at the dial timeout (%v)", isoDialTimeout)
		}

		took, err := isoRead(c)
		if !errors.Is(err, context.DeadlineExceeded) || took != isoTimeout {
			t.Errorf("request while the re-dial still runs: %v after %v, want its context's end after %v", err, took, isoTimeout)
		}
		if n := d.dials(); n != 2 {
			t.Errorf("%d dials, want 2: the open and the one re-dial", n)
		}

		close(release)
		synctest.Wait()
		if took, err := isoRead(c); err != nil || took != 0 {
			t.Errorf("request once the re-dial returned: %v after %v, want served at once", err, took)
		}
		if n := d.dials(); n != 2 {
			t.Errorf("%d dials, want 2: the late connection is used", n)
		}
	})
}

// C6: requests that keep timing out on a re-dial that does not return start
// no further dial and leave no goroutine behind: each fails within its own
// bound. Up to v1.28.0 the first of them never returned.
func TestClientC6_RepeatedRedialTimeoutsStayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var inDialer atomic.Int32
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n == 1 {
				inDialer.Add(1)
				defer inDialer.Add(-1)
				<-release
			}
			return nil, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		d.drop(0)
		synctest.Wait()
		_, _ = isoRead(c)

		for i := range 10 {
			done := isoGo(func() error {
				_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
				return err
			})
			time.Sleep(isoDialTimeout)
			synctest.Wait()
			select {
			case err := <-done:
				if err == nil {
					t.Fatalf("request %d succeeded during the re-dial", i)
				}
			default:
				t.Fatalf("request %d still waits at the dial timeout", i)
			}
			if n, in := d.dials(), inDialer.Load(); n != 2 || in != 1 {
				t.Fatalf("after %d requests: %d dials, %d in the Dialer; want 2 and 1", i+1, n, in)
			}
		}
		close(release)
		synctest.Wait()
		if _, err := isoRead(c); err != nil {
			t.Errorf("request once the Dialer returned: %v", err)
		}
	})
}

// C11, C7: Close while a request waits for a re-dial whose Dialer does not
// return. The request and Close return at once; when the Dialer returns
// after Close, its connection is closed and reported closed, never used; a
// client opened again waits for that same dial rather than start a second
// one while it runs (its budget outlives Close and Open). Up to v1.28.0 the
// request returned only when the Dialer did, and the next Open dialled anew.
func TestClientC11_CloseDuringARedialThatDoesNotReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var late net.Conn
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n != 1 {
				return nil, nil
			}
			<-release
			c, peer := net.Pipe()
			late = peer
			return c, nil
		}
		var mu sync.Mutex
		var events []ClientConnectionEvent
		m := &isoMetrics{conn: func(ev ClientConnectionEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}}
		c := isoClient(t, Config{Dialer: d.Dial, Metrics: m})
		d.drop(0)
		synctest.Wait()
		_, _ = isoRead(c)

		waiting := isoGo(func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
			return err
		})
		synctest.Wait()
		start := time.Now()
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		synctest.Wait()
		select {
		case err := <-waiting:
			if !errors.Is(err, ErrClientNotOpen) {
				t.Errorf("request waiting for the re-dial: %v, want ErrClientNotOpen", err)
			}
		default:
			t.Error("the request waiting for the re-dial has not returned at Close")
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("Close took %v", took)
		}

		// Opened again while the old dial runs: no second dial.
		if err := c.Open(); err != nil {
			t.Fatalf("Open again: %v", err)
		}
		if n := d.dials(); n != 3 {
			t.Fatalf("%d dials after Open again, want 3", n)
		}
		d.drop(2)
		synctest.Wait()
		_, _ = isoRead(c) // drops the connection of the second Open
		took, err := isoRead(c)
		if err == nil || took != isoTimeout {
			t.Errorf("request while the old re-dial runs: %v after %v, want its context's end", err, took)
		}
		if n := d.dials(); n != 3 {
			t.Errorf("%d dials, want 3: no dial while the old one runs", n)
		}

		close(release)
		synctest.Wait()
		if _, err := late.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("the connection the late dial brought: read %v, want it closed (EOF)", err)
		}
		mu.Lock()
		var lateID ConnectionID
		closed := false
		for _, ev := range events {
			if ev.Kind == ClientConnectionDialed && ev.Origin == ConnectionOriginRedial && ev.Err == nil {
				lateID = ev.ConnectionID
			}
			if ev.Kind == ClientConnectionClosed && lateID != 0 && ev.ConnectionID == lateID {
				closed = true
			}
		}
		mu.Unlock()
		if !closed {
			t.Errorf("the late connection was not reported dialled, then closed: %+v", events)
		}
		if _, err := isoRead(c); err != nil {
			t.Errorf("request once the old dial ended: %v", err)
		}
	})
}

// C2: a request made from an observer on the same client is served; up to
// v1.28.0 it waited for the connection its caller held.
func TestClientC2_RequestFromAnObserver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		var nested atomic.Pointer[error]
		var took atomic.Int64
		m := &isoMetrics{attempt: func(int, error) {
			if nested.Load() != nil {
				return
			}
			var none error
			nested.Store(&none)
			d, err := isoRead(c)
			nested.Store(&err)
			took.Store(int64(d))
		}}
		d := &isoDialer{}
		c = isoClient(t, Config{Dialer: d.Dial, Metrics: m})
		if _, err := isoRead(c); err != nil {
			t.Fatalf("request: %v", err)
		}
		if err := *nested.Load(); err != nil || took.Load() != 0 {
			t.Errorf("request from OnAttempt: %v after %v, want served at once", err, time.Duration(took.Load()))
		}
	})
}

// C2: a request made from the client's own transport code while the client
// waits for it, on the same client, does not wait without a bound. From the
// Dialer of a re-dial with the context it received it fails at once with
// ErrReentrantRequest. With another context, on the Dialer's goroutine or in
// a method of the connection the Dialer returned, it is not recognised (since
// v1.32.0 the library does not identify goroutines): it waits for the turn
// within its own context, the request it runs in ends at its own bound and
// gives the turn up, the nested one then gets an answer (a connection of its
// own, or the error of the dial it runs in) within its context, and the
// client serves the next request. Up to v1.28.0 every one of them waited
// for the connection its caller was establishing or using until its context
// ended; from v1.29.0 to v1.31.0 the last two failed at once.
func TestClientC2_RequestFromTransportCode(t *testing.T) {
	type result struct {
		err  error
		took time.Duration
	}
	nestedRead := func(c *Client, ctx context.Context) result {
		start := time.Now()
		_, err := c.ReadHoldingRegisters(ctx, 1, 0, 2)
		return result{err, time.Since(start)}
	}
	// nestedTimeout is the context of a nested request made with a context of
	// its own: longer than the request it runs in, which therefore ends
	// first, at its own bound, and lets the nested one have the turn.
	const nestedTimeout = 3 * isoTimeout
	check := func(t *testing.T, what string, r *result, outer error, ownCtx bool) {
		t.Helper()
		if !ownCtx {
			if !errors.Is(r.err, ErrReentrantRequest) || r.took != 0 {
				t.Errorf("%s: %v after %v, want ErrReentrantRequest at once", what, r.err, r.took)
			}
			if outer != nil {
				t.Errorf("the request that re-dialled: %v", outer)
			}
			return
		}
		if !errors.Is(outer, ErrRequestTimedOut) {
			t.Errorf("the request it ran in: %v, want ErrRequestTimedOut", outer)
		}
		if r.took == 0 || r.took > nestedTimeout {
			t.Errorf("%s: %v after %v, want an answer after the request it ran in ended, within its own context (%v)", what, r.err, r.took, nestedTimeout)
		}
	}
	for _, tc := range []struct {
		name string
		// ownCtx: the nested request uses a context of its own, not the
		// Dialer's.
		ownCtx bool
	}{{"Dialer's context", false}, {"same goroutine", true}} {
		t.Run("Dialer/"+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c *Client
				got := make(chan result, 1)
				d := &isoDialer{}
				d.dial = func(ctx context.Context, n int) (net.Conn, error) {
					if n == 1 {
						if tc.ownCtx {
							var cancel context.CancelFunc
							ctx, cancel = context.WithTimeout(context.Background(), nestedTimeout)
							defer cancel()
						}
						got <- nestedRead(c, ctx)
					}
					return nil, nil
				}
				c = isoClient(t, Config{Dialer: d.Dial})
				d.drop(0)
				synctest.Wait()
				_, _ = isoRead(c)
				_, outer := isoRead(c)
				r := <-got
				synctest.Wait()
				check(t, "request from the Dialer", &r, outer, tc.ownCtx)
				if _, err := isoRead(c); err != nil {
					t.Errorf("the next request: %v", err)
				}
			})
		})
	}
	t.Run("connection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var c *Client
			got := make(chan result, 1)
			var armed atomic.Bool
			d := &isoDialer{}
			d.dial = func(_ context.Context, n int) (net.Conn, error) {
				conn, peer := net.Pipe()
				go isoDevice(peer, nil)
				return &writeHookConn{Conn: conn, onWrite: func() {
					if armed.CompareAndSwap(true, false) {
						ctx, cancel := context.WithTimeout(context.Background(), nestedTimeout)
						defer cancel()
						got <- nestedRead(c, ctx)
					}
				}}, nil
			}
			c = isoClient(t, Config{Dialer: d.Dial})
			armed.Store(true)
			_, outer := isoRead(c)
			r := <-got
			synctest.Wait()
			check(t, "request from net.Conn.Write", &r, outer, true)
			if _, err := isoRead(c); err != nil {
				t.Errorf("the next request: %v", err)
			}
		})
	})
}

// writeHookConn is a net.Conn whose Write calls onWrite first.
type writeHookConn struct {
	net.Conn
	onWrite func()
}

func (c *writeHookConn) Write(b []byte) (int, error) {
	c.onWrite()
	return c.Conn.Write(b)
}

// C3: an observer that calls another API of the client (a request of
// another function code, Info, LastObservedTransactionID) while the client
// would still hold the connection: no lock-order inversion, every call
// returns. Up to v1.28.0 the request waited for the connection its caller
// held.
func TestClientC3_ObserverCallsAnotherAPI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		var nestedErr error
		var nestedTook time.Duration
		var once atomic.Bool
		other := func() {
			if !once.CompareAndSwap(false, true) {
				return
			}
			_ = c.Info()
			_ = c.LastObservedTransactionID()
			ctx, cancel := context.WithTimeout(context.Background(), isoTimeout)
			defer cancel()
			start := time.Now()
			_, nestedErr = c.ReadInputRegisters(ctx, 1, 0, 1)
			nestedTook = time.Since(start)
		}
		d := &isoDialer{stale: func(dial, n int) bool { return n == 0 }}
		c = isoClient(t, Config{Dialer: d.Dial, Metrics: &isoMetrics{anomaly: func(ResponseAnomaly) { other() }}})
		if _, err := isoRead(c); err != nil {
			t.Fatalf("request: %v", err)
		}
		if nestedErr != nil || nestedTook != 0 {
			t.Errorf("ReadInputRegisters from OnResponseAnomaly: %v after %v, want served at once", nestedErr, nestedTook)
		}
	})
}

// C5: with every slot of a pool taken by a request whose observer makes a
// request on the same client, the nested requests get a slot: the observers
// run once their requests have released theirs. Up to v1.28.0 the observers
// held both slots and the nested requests waited for them until their
// contexts ended.
func TestClientC5_PoolFullOfRequestsWhoseObserversMakeRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slots = 2
		var c *Client
		var entered sync.WaitGroup
		entered.Add(slots)
		var mu sync.Mutex
		var nested []error
		var calls atomic.Int32
		m := &isoMetrics{anomaly: func(ResponseAnomaly) {
			if calls.Add(1) > slots {
				return
			}
			entered.Done()
			entered.Wait() // both observers are running
			_, err := isoRead(c)
			mu.Lock()
			nested = append(nested, err)
			mu.Unlock()
		}}
		// Both requests dial a connection of their own: neither dial returns
		// before the other has started, so the second request does not find
		// the first one's connection idle.
		var dialing sync.WaitGroup
		dialing.Add(slots)
		d := &isoDialer{
			stale: func(dial, n int) bool { return n == 0 },
			dial: func(_ context.Context, n int) (net.Conn, error) {
				if n < slots {
					dialing.Done()
					dialing.Wait()
				}
				return nil, nil
			},
		}
		c = isoClient(t, Config{Dialer: d.Dial, Metrics: m, MaxConns: slots})
		var outer []<-chan error
		for range slots {
			outer = append(outer, isoGo(func() error {
				_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
				return err
			}))
		}
		for i, done := range outer {
			if err := <-done; err != nil {
				t.Errorf("request %d: %v", i, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if len(nested) != slots {
			t.Fatalf("%d nested requests, want %d", len(nested), slots)
		}
		for i, err := range nested {
			if err != nil {
				t.Errorf("nested request %d: %v, want served", i, err)
			}
		}
	})
}

// C8: the observations of an attempt reach the application in the order the
// attempt made them, after the attempt: the re-dial, the skipped frame and
// its warning, then OnAttempt. The re-dial's ClientConnectionMetrics event is
// delivered by a goroutine of the client's (since v1.31.0), so it is not
// ordered with the request's own observations; it is delivered once.
func TestClientC8_ObservationsKeepTheirOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var seen []string
		dialed := 0
		add := func(s string) {
			mu.Lock()
			if s == "Dialed" {
				dialed++
			} else {
				seen = append(seen, s)
			}
			mu.Unlock()
		}
		m := &isoMetrics{
			attempt: func(int, error) { add("OnAttempt") },
			redial:  func(error) { add("OnRetryDial") },
			anomaly: func(ResponseAnomaly) { add("OnResponseAnomaly") },
			conn: func(ev ClientConnectionEvent) {
				if ev.Kind == ClientConnectionDialed && ev.Origin == ConnectionOriginRedial {
					add("Dialed")
				}
			},
		}
		d := &isoDialer{stale: func(dial, n int) bool { return dial == 1 && n == 0 }}
		log := &isoLogger{warn: func(msg string) {
			if strings.Contains(msg, "transaction id") {
				add("Warnf")
			}
		}}
		c := isoClient(t, Config{Dialer: d.Dial, Metrics: m, Logger: log})
		d.drop(0)
		synctest.Wait()
		_, _ = isoRead(c)
		synctest.Wait() // the connection events are delivered on a lane
		mu.Lock()
		seen, dialed = nil, 0
		mu.Unlock()
		if _, err := isoRead(c); err != nil {
			t.Fatalf("request: %v", err)
		}
		synctest.Wait()
		mu.Lock()
		defer mu.Unlock()
		want := []string{"OnRetryDial", "Warnf", "OnResponseAnomaly", "OnAttempt"}
		if strings.Join(seen, ",") != strings.Join(want, ",") {
			t.Errorf("observations %v, want %v", seen, want)
		}
		if dialed != 1 {
			t.Errorf("re-dial reported %d times to ClientConnectionMetrics, want 1", dialed)
		}
	})
}

// C10: an observer that ends its goroutine (runtime.Goexit) ends its own
// request only: the connection is released and the next request is served.
func TestClientC10_ObserverThatExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var exits atomic.Bool
		exits.Store(true)
		m := &isoMetrics{attempt: func(int, error) {
			if exits.CompareAndSwap(true, false) {
				runtime.Goexit()
			}
		}}
		d := &isoDialer{}
		c := isoClient(t, Config{Dialer: d.Dial, Metrics: m})
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = c.ReadHoldingRegisters(context.Background(), 1, 0, 2)
		}()
		<-done
		if took, err := isoRead(c); err != nil || took != 0 {
			t.Errorf("request after an observer exited: %v after %v", err, took)
		}
	})
}

// C12: what isolates the application's callbacks costs nothing when there
// are none. The budgets are the allocations of one request at v1.28.0 over
// loopback TCP, measured with go1.26.0 and go1.27.4 on darwin/arm64 (25 for
// the single connection, with or without a Dialer, 27 for a pool); v1.29.0
// measures the same.
func TestClientC12_NoCallbacksCostNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go isoDevice(c, nil)
		}
	}()
	netDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	for _, tc := range []struct {
		name   string
		conf   Config
		budget float64
	}{
		{"single connection", Config{}, 25},
		{"single connection, Dialer", Config{Dialer: netDial}, 25},
		{"pool", Config{MaxConns: 2}, 27},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := tc.conf
			conf.URL = "tcp://" + ln.Addr().String()
			c, err := New(conf)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Open(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			ctx := context.Background()
			n := testing.AllocsPerRun(200, func() {
				if _, err := c.ReadHoldingRegisters(ctx, 1, 0, 2); err != nil {
					t.Fatal(err)
				}
			})
			if n > tc.budget {
				t.Errorf("%v allocations per request with %s, budget %v", n, runtime.Version(), tc.budget)
			}
		})
	}
}
