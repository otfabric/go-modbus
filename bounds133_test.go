// SPDX-License-Identifier: MIT

// Regression tests of v1.33.0. Each fails at v1.32.0 by its logic unless it
// says it is a guard.

package modbus

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Requests that fail at the same time each ask the application's
// ShouldRetry: at most MaxConns+1 calls of it run at once (2 for a single
// connection), abandoned or not; the requests beyond fail closed without
// calling it. Up to v1.32.0 the limit counted only the calls already
// abandoned, so every one of them started a call.
func TestClientC1_RetryDecisionLimitUnderConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
			return &failingReadConn{err: io.EOF}, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial, RetryPolicy: retryFunc(func(int, error) (bool, time.Duration) {
			calls.Add(1)
			<-release
			return false, 0
		})})
		const n = 8
		errs := make(chan error, n)
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 1)
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		// A request may also fail its dial: the connections of the requests
		// before it count against MaxConns+1 until those requests have closed
		// them, after releasing the turn. Every other one asked for a
		// decision, and its decision failed closed.
		decided := 0
		for err := range errs {
			switch {
			case errors.Is(err, ErrDecisionTimedOut):
				decided++
			case err == nil:
				t.Errorf("a request succeeded on a connection that fails every read")
			}
		}
		st := c.Info().RetryDecisions
		if calls.Load() > 2 || st.Running > 2 || st.Abandoned > 2 {
			t.Errorf("%d ShouldRetry calls, RetryDecisions %+v: want at most MaxConns+1 = 2 running", calls.Load(), st)
		}
		if got := int(calls.Load()) + int(st.NotCalled); got != decided {
			t.Errorf("%d calls + %d not called = %d, want the %d requests that failed with ErrDecisionTimedOut", calls.Load(), st.NotCalled, got, decided)
		}
		close(release)
		synctest.Wait()
		st = c.Info().RetryDecisions
		want := DecisionStats{AbandonedTotal: uint64(calls.Load()), Late: uint64(calls.Load()), NotCalled: st.NotCalled}
		if st != want {
			t.Errorf("RetryDecisions = %+v once the calls returned, want %+v", st, want)
		}
	})
}

// A call refused at the limit says so.
func TestDecisionError_AtTheLimit(t *testing.T) {
	err := &decisionError{hook: "Hook", bound: time.Second, notCalled: true, limit: 2}
	if want := "modbus: Hook was not called: the most calls of it that run at once (2) still run"; err.Error() != want {
		t.Errorf("%q, want %q", err.Error(), want)
	}
}

// Config.DialTimeout and ServerConfig.TLSHandshakeTimeout are at most
// MaxTimeout (since v1.33.0); up to v1.32.0 any value was taken, and a
// Dialer that ignored its context held Open for as long as DialTimeout said.
func TestBudgets_DialAndHandshakeCapped(t *testing.T) {
	var ce *ConfigurationError
	if _, err := New(Config{URL: "tcp://device:502", DialTimeout: MaxTimeout + time.Nanosecond}); !errors.As(err, &ce) || ce.Field != "DialTimeout" {
		t.Errorf("New with DialTimeout above MaxTimeout: %v, want a ConfigurationError for DialTimeout", err)
	}
	if _, err := New(Config{URL: "tcp://device:502", DialTimeout: MaxTimeout}); err != nil {
		t.Errorf("New with DialTimeout MaxTimeout: %v", err)
	}
	err := ValidateServerConfig(&ServerConfig{URL: "tcp://localhost:5502", TLSHandshakeTimeout: MaxTimeout + time.Nanosecond}, &fnHandler{})
	if !errors.As(err, &ce) || ce.Field != "TLSHandshakeTimeout" {
		t.Errorf("TLSHandshakeTimeout above MaxTimeout: %v, want a ConfigurationError for TLSHandshakeTimeout", err)
	}
	if err := ValidateServerConfig(&ServerConfig{URL: "tcp://localhost:5502", TLSHandshakeTimeout: MaxTimeout}, &fnHandler{}); err != nil {
		t.Errorf("TLSHandshakeTimeout MaxTimeout: %v", err)
	}
}

// lockingCloseConn is a Dialer connection whose Close locks the mutex of its
// appConn and leaves it locked until release is closed: the connection's
// goroutines cannot end (they take that mutex) while it is held.
type lockingCloseConn struct {
	failingReadConn
	ac      *appConn
	release chan struct{}
}

func (c *lockingCloseConn) Close() error {
	c.ac.mu.Lock()
	go func() {
		<-c.release
		c.ac.mu.Unlock()
	}()
	return nil
}

// Once the Close of a Config.Dialer connection has returned, the connection
// no longer counts in liveConns, whether or not its goroutines have ended:
// a dial made right then is not refused for it. Up to v1.32.0 it counted
// until the last of its goroutines had ended, after Close returned.
func TestDialerConn_CloseLeavesLiveConns(t *testing.T) {
	mc, err := New(Config{URL: "tcp://device:502", Timeout: 5 * time.Second,
		Dialer: func(context.Context, string, string) (net.Conn, error) { return nil, io.EOF }})
	if err != nil {
		t.Fatal(err)
	}
	conn := &lockingCloseConn{failingReadConn: failingReadConn{err: io.EOF}, release: make(chan struct{})}
	if _, ok := mc.reserveDialerConn(); !ok {
		t.Fatal("reserveDialerConn refused")
	}
	ac := newAppConn(conn, mc)
	conn.ac = ac
	// A Read starts the connection's read lane.
	if _, err := ac.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("Read: %v, want io.EOF", err)
	}
	live := make(chan int64, 1)
	go func() {
		_ = ac.Close()
		live <- mc.liveConns.Load()
	}()
	var got int64
	select {
	case got = <-live:
		// Close returned while the connection's goroutines could not end.
		close(conn.release)
	case <-time.After(100 * time.Millisecond):
		// Close waits for the mutex the connection's Close left locked.
		close(conn.release)
		got = <-live
	}
	if got != 0 {
		t.Errorf("liveConns = %d as Close returned, want 0", got)
	}
}

// A TLS handshake that a verification callback keeps running past
// TLSHandshakeTimeout is counted while it runs (TLSHandshakesPastDeadline,
// and its total), authorizes nothing, and keeps the connection's slot until
// it returns. Up to v1.32.0 nothing counted it.
func TestServerC1_TLSVerifyPastTheHandshakeDeadline(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var served atomic.Int32
		p := startPipeTLSServer(t, pki, now, func(c *ServerConfig) {
			c.TLSHandshakeTimeout = time.Second
			c.ConfigureTLS = TLSConfigurerFunc(func(tc *tls.Config) error {
				tc.Time = func() time.Time { return now }
				tc.SessionTicketsDisabled = true
				tc.VerifyConnection = func(tls.ConnectionState) error {
					<-release
					return nil
				}
				return nil
			})
		})
		p.server.handler = &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			served.Add(1)
			return []uint16{1}, nil
		}}
		c := tls.Client(p.ln.dial(t), &tls.Config{
			RootCAs:      p.pki.ca.pool,
			Certificates: []tls.Certificate{p.pki.clientCert},
			ServerName:   "localhost",
			Time:         func() time.Time { return p.now },
		})
		go func() { _ = c.HandshakeContext(context.Background()) }()
		time.Sleep(time.Second + tlsHandshakeGrace - time.Millisecond)
		synctest.Wait()
		if n, total := p.server.TLSHandshakesPastDeadline(), p.server.TLSHandshakesPastDeadlineTotal(); n != 0 || total != 0 {
			t.Errorf("before the grace passed: %d, %d, want 0, 0", n, total)
		}
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		if n, total := p.server.TLSHandshakesPastDeadline(), p.server.TLSHandshakesPastDeadlineTotal(); n != 1 || total != 1 {
			t.Errorf("past the deadline: TLSHandshakesPastDeadline %d, total %d, want 1, 1", n, total)
		}
		if n := e2eServerConns(p.server); n != 1 {
			t.Errorf("the server holds %d connections while the handshake runs, want 1 (its slot)", n)
		}
		close(release)
		synctest.Wait()
		if n, total := p.server.TLSHandshakesPastDeadline(), p.server.TLSHandshakesPastDeadlineTotal(); n != 0 || total != 1 {
			t.Errorf("once it returned: TLSHandshakesPastDeadline %d, total %d, want 0, 1", n, total)
		}
		if n := e2eServerConns(p.server); n != 0 {
			t.Errorf("the server holds %d connections once the handshake returned, want 0", n)
		}
		if n := served.Load(); n != 0 {
			t.Errorf("%d requests served after a late allow, want 0", n)
		}
		_ = c.Close()
		if err := p.server.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
}

// A handshake that returns in time is not counted. A guard.
func TestServerTLSHandshakeInTimeNotCounted(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		p := startPipeTLSServer(t, pki, now, nil)
		conn := p.connect(t)
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		if n, total := p.server.TLSHandshakesPastDeadline(), p.server.TLSHandshakesPastDeadlineTotal(); n != 0 || total != 0 {
			t.Errorf("TLSHandshakesPastDeadline %d, total %d, want 0, 0", n, total)
		}
		_ = conn.Close()
		if err := p.server.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
}
