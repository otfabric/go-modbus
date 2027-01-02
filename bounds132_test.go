// SPDX-License-Identifier: MIT

package modbus

// The account and the bounds of v1.32.0 where the library waits for, or
// leaves running, the application's code. Each test fails at v1.31.0 unless
// its comment says it is a guard.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The library recognises the goroutines it runs on without goroutine
// identity: no package of the module parses a goroutine ID out of
// runtime.Stack, and only internal/appframe reads a stack, for the entry
// PCs of its frames (runtime.Callers). Up to v1.31.0 internal/goid parsed
// the goroutine ID, used by the server's Shutdown and the client's session
// engine, gate and pool.
func TestNoGoroutineIdentity(t *testing.T) {
	var sites []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != "." && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); strings.HasSuffix(p, "/internal/goid") {
				sites = append(sites, fset.Position(imp.Pos()).String()+": imports internal/goid")
			}
		}
		stackReader := filepath.ToSlash(filepath.Dir(path)) == "internal/appframe"
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok || x.Name != "runtime" {
				return true
			}
			switch sel.Sel.Name {
			case "Stack":
				sites = append(sites, fset.Position(sel.Pos()).String()+": runtime.Stack")
			case "Callers", "Caller", "CallersFrames", "FuncForPC":
				if !stackReader {
					sites = append(sites, fset.Position(sel.Pos()).String()+": runtime."+sel.Sel.Name+" outside internal/appframe")
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) > 0 {
		t.Errorf("library code reads goroutine identity or a stack outside internal/appframe (%d sites):\n  %s", len(sites), strings.Join(sites, "\n  "))
	}
}

// A Stop the library cannot tell runs for a callback of the server (a
// handler waits for a goroutine of its own that calls Stop) waits for the
// handler at most StopTimeout, abandons it and counts it, like any Stop that
// a handler ignores. Guard of the fallback of the frame-entry match (it
// passes at v1.31.0, whose goroutine identity did not recognise that
// goroutine either; it fails there only on the total, which v1.31.0 does not
// keep).
func TestServerC4_StopOnAGoroutineTheHandlerWaitsFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var ms *Server
		stopped := make(chan error, 1)
		h := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			done := isoGo(func() error { return ms.Stop() })
			stopped <- <-done
			return []uint16{1}, nil
		}}
		ms, ln := startPipeServer(t, h, func(*ServerConfig) {})
		sendRead(ln.offer(t), 1)
		start := time.Now()
		err, ok := waitOrHour(stopped)
		if !ok {
			t.Fatalf("Stop has not returned after %v", boundHour)
		}
		if d := time.Since(start); d != defaultStopTimeout || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop = %v after %v, want context.DeadlineExceeded at StopTimeout (%v)", err, d, defaultStopTimeout)
		}
		synctest.Wait()
		if n, total := ms.AbandonedCallbacks(), ms.AbandonedCallbacksTotal(); n != 0 || total != 1 {
			t.Errorf("AbandonedCallbacks %d, AbandonedCallbacksTotal %d once the handler returned, want 0, 1", n, total)
		}
	})
}

// A Stop of one server called from a callback of another does not wait for
// the one callback of the stopped server that is left running (it cannot
// tell whose callback it runs in): it abandons it at once and counts it in
// AbandonedCallbacks until it returns, and in AbandonedCallbacksTotal. Up to
// v1.31.0 it waited StopTimeout and did not keep a total.
func TestServerC4_StopOfAnotherServerFromACallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hb := newBlockFirst(1)
		b, lnB := startPipeServer(t, hb, func(*ServerConfig) {})
		sendRead(lnB.offer(t), 1)
		synctest.Wait()
		stopped := make(chan error, 1)
		ha := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			stopped <- b.Stop()
			return []uint16{1}, nil
		}}
		a, lnA := startPipeServer(t, ha, func(*ServerConfig) {})
		defer func() { _ = a.Stop() }()
		start := time.Now()
		sendRead(lnA.offer(t), 1)
		err, ok := waitOrHour(stopped)
		if !ok {
			close(hb.release)
			t.Fatalf("Stop has not returned after %v", boundHour)
		}
		if d := time.Since(start); d != 0 || err != nil {
			t.Errorf("Stop from another server's handler = %v after %v, want nil at once", err, d)
		}
		if n, total := b.AbandonedCallbacks(), b.AbandonedCallbacksTotal(); n != 1 || total != 1 {
			t.Errorf("AbandonedCallbacks %d, AbandonedCallbacksTotal %d, want 1, 1 (the handler left running)", n, total)
		}
		close(hb.release)
		synctest.Wait()
		if n, total := b.AbandonedCallbacks(), b.AbandonedCallbacksTotal(); n != 0 || total != 1 {
			t.Errorf("AbandonedCallbacks %d, AbandonedCallbacksTotal %d once the handler returned, want 0, 1", n, total)
		}
	})
}

// stuckRead returns a stuckReadConn: a connection whose Read ignores its
// deadlines until release.
func stuckRead(release chan struct{}) net.Conn { return &stuckReadConn{release: release} }

// Every gauge of abandoned work has a cumulative total beside it, raised
// where the gauge is and never lowered: ClientInfo.AbandonedConnsTotal,
// ClientInfo.AbandonedDialsTotal (with AbandonedDials, a count, beside the
// AbandonedDial bool) and Server.AbandonedCallbacksTotal. Up to v1.31.0 only
// the gauges existed: once the abandoned code returned nothing recorded it.
func TestAbandonedGaugesHaveTotals(t *testing.T) {
	t.Run("ClientInfo.AbandonedConns", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
				if n == 0 {
					return stuckRead(release), nil
				}
				return nil, nil
			}}
			c := isoClient(t, Config{Dialer: d.Dial})
			if _, err := isoRead(c); err == nil {
				t.Fatal("the read on a connection that ignores its deadline succeeded")
			}
			if i := c.Info(); i.AbandonedConns != 1 || i.AbandonedConnsTotal != 1 {
				t.Fatalf("AbandonedConns %d, AbandonedConnsTotal %d while the Read runs, want 1, 1", i.AbandonedConns, i.AbandonedConnsTotal)
			}
			close(release)
			synctest.Wait()
			if i := c.Info(); i.AbandonedConns != 0 || i.AbandonedConnsTotal != 1 {
				t.Errorf("AbandonedConns %d, AbandonedConnsTotal %d once it returned, want 0, 1", i.AbandonedConns, i.AbandonedConnsTotal)
			}
		})
	})
	t.Run("ClientInfo.AbandonedDials", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			dialer := func(context.Context, string, string) (net.Conn, error) {
				<-release
				return nil, io.ErrUnexpectedEOF
			}
			c := isoClient(t, Config{Dialer: dialer, MaxConns: 2})
			for range 2 {
				if _, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 1); err == nil {
					t.Fatal("the read whose dial ignores its context succeeded")
				}
			}
			if i := c.Info(); !i.AbandonedDial || i.AbandonedDials != 2 || i.AbandonedDialsTotal != 2 {
				t.Fatalf("AbandonedDial %v, AbandonedDials %d, AbandonedDialsTotal %d while the dials run, want true, 2, 2", i.AbandonedDial, i.AbandonedDials, i.AbandonedDialsTotal)
			}
			close(release)
			synctest.Wait()
			if i := c.Info(); i.AbandonedDial || i.AbandonedDials != 0 || i.AbandonedDialsTotal != 2 {
				t.Errorf("AbandonedDial %v, AbandonedDials %d, AbandonedDialsTotal %d once they returned, want false, 0, 2", i.AbandonedDial, i.AbandonedDials, i.AbandonedDialsTotal)
			}
		})
	})
	t.Run("Server.AbandonedCallbacks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newBlockFirst(1)
			ms, ln := startPipeServer(t, h, func(*ServerConfig) {})
			sendRead(ln.offer(t), 1)
			synctest.Wait()
			if _, ok := waitOrHour(isoGo(ms.Stop)); !ok {
				close(h.release)
				t.Fatalf("Stop has not returned")
			}
			if n, total := ms.AbandonedCallbacks(), ms.AbandonedCallbacksTotal(); n != 1 || total != 1 {
				t.Errorf("AbandonedCallbacks %d, AbandonedCallbacksTotal %d after Stop abandoned the handler, want 1, 1", n, total)
			}
			close(h.release)
			synctest.Wait()
			if n, total := ms.AbandonedCallbacks(), ms.AbandonedCallbacksTotal(); n != 0 || total != 1 {
				t.Errorf("AbandonedCallbacks %d, AbandonedCallbacksTotal %d once it returned, want 0, 1", n, total)
			}
		})
	})
}

// bubbleGoroutines counts the goroutines of testing/synctest bubbles that have
// not ended. runtime.NumGoroutine counts those of the whole process, and for a
// moment one that has ended already, also after synctest.Wait.
func bubbleGoroutines() int {
	buf := make([]byte, 1<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), ", synctest bubble ")
}

// ClientConnectionMetrics is called on one lane of the client's, across Open
// and Close: an observer that blocks is called once at a time, however many
// times the client is opened and closed, and leaves one goroutine, not one
// per cycle. Close waits for the lane until its bound, then counts the call
// it leaves running in ClientInfo.AbandonedDeliveries until it returns, and
// in AbandonedDeliveriesTotal. Up to v1.31.0 each Open started a lane of its
// own and Close counted nothing.
func TestClientC6_ConnObserverLaneAcrossOpenAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var inside, most atomic.Int32
		d := &isoDialer{}
		c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout, DialTimeout: isoDialTimeout, Dialer: d.Dial,
			Metrics: &isoMetrics{conn: func(ClientConnectionEvent) {
				n := inside.Add(1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				<-release
				inside.Add(-1)
			}}})
		if err != nil {
			t.Fatal(err)
		}
		const cycles = 3
		var goroutines []int
		for i := range cycles {
			if err := c.Open(); err != nil {
				t.Fatalf("Open %d: %v", i, err)
			}
			synctest.Wait()
			start := time.Now()
			if _, ok := waitOrHour(isoGo(c.Close)); !ok {
				t.Fatalf("Close %d has not returned", i)
			}
			if d := time.Since(start); d > 2*isoTimeout {
				t.Errorf("Close %d took %v, want at most 2 × Timeout", i, d)
			}
			synctest.Wait()
			if info := c.Info(); info.AbandonedDeliveries != 1 || info.AbandonedDeliveriesTotal != 1 {
				t.Errorf("after Close %d: AbandonedDeliveries %d, AbandonedDeliveriesTotal %d, want 1, 1 (the observer's one call)", i, info.AbandonedDeliveries, info.AbandonedDeliveriesTotal)
			}
			goroutines = append(goroutines, bubbleGoroutines())
		}
		if n := most.Load(); n != 1 {
			t.Errorf("ClientConnectionMetrics ran %d calls at once over %d Open/Close cycles, want one at a time", n, cycles)
		}
		if goroutines[0] != goroutines[cycles-1] {
			t.Errorf("goroutines after each cycle: %v, want as many after the last as after the first", goroutines)
		}
		close(release)
		synctest.Wait()
		if info := c.Info(); info.AbandonedDeliveries != 0 || info.AbandonedDeliveriesTotal != 1 {
			t.Errorf("once the observer returned: AbandonedDeliveries %d, AbandonedDeliveriesTotal %d, want 0, 1", info.AbandonedDeliveries, info.AbandonedDeliveriesTotal)
		}
	})
}

// failingCloseConn is a connection whose Read fails with io.EOF and whose
// Close panics: each request on it fails, and the client logs the failure
// of the Close on its failure lane.
type failingCloseConn struct{ failingReadConn }

func (c *failingCloseConn) Close() error { panic("Close panics") }

// closeFailureLogger is a Logger whose first entry for a Close that did not
// return normally (the failure log of a Dialer connection) waits for
// release; every other entry returns at once.
type closeFailureLogger struct {
	entered atomic.Bool
	release chan struct{}
}

func (*closeFailureLogger) Debugf(string, ...any) {}
func (*closeFailureLogger) Infof(string, ...any)  {}
func (*closeFailureLogger) Warnf(string, ...any)  {}
func (l *closeFailureLogger) Errorf(format string, args ...any) {
	if !strings.Contains(fmt.Sprintf(format, args...), "net.Conn.Close (Config.Dialer) did not return normally") {
		return
	}
	if l.entered.CompareAndSwap(false, true) {
		<-l.release
	}
}

// Close counts a failure log entry it leaves a Logger that blocks writing,
// as it counts the other lanes' calls. Up to v1.31.0 it did not.
func TestClientC11_CloseCountsTheFailureLog(t *testing.T) {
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
		if _, ok := waitOrHour(isoGo(c.Close)); !ok {
			t.Fatalf("Close has not returned")
		}
		if info := c.Info(); info.AbandonedDeliveries != 1 || info.AbandonedDeliveriesTotal != 1 {
			t.Errorf("AbandonedDeliveries %d, AbandonedDeliveriesTotal %d while the Logger blocks, want 1, 1", info.AbandonedDeliveries, info.AbandonedDeliveriesTotal)
		}
		close(release)
		synctest.Wait()
		if info := c.Info(); info.AbandonedDeliveries != 0 || info.AbandonedDeliveriesTotal != 1 {
			t.Errorf("AbandonedDeliveries %d, AbandonedDeliveriesTotal %d once it returned, want 0, 1", info.AbandonedDeliveries, info.AbandonedDeliveriesTotal)
		}
	})
}

// A Close called from a callback does not wait for the client's lanes (the
// callback may run on one): it counts the ones that have not delivered what
// was queued, here the connection events of another client whose observer
// blocks. Up to v1.31.0 nothing was counted.
func TestClientC4_CloseOfAnotherClientFromACallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var entered atomic.Bool
		b := isoClient(t, Config{Dialer: (&isoDialer{}).Dial, Metrics: &isoMetrics{conn: func(ClientConnectionEvent) {
			if entered.CompareAndSwap(false, true) {
				<-release
			}
		}}})
		synctest.Wait()
		closed := make(chan error, 1)
		var once atomic.Bool
		a := isoClient(t, Config{Dialer: (&isoDialer{}).Dial, Metrics: &isoMetrics{attempt: func(int, error) {
			if once.CompareAndSwap(false, true) {
				closed <- b.Close()
			}
		}}})
		start := time.Now()
		if _, err := isoRead(a); err != nil {
			t.Fatalf("read: %v", err)
		}
		err, ok := waitOrHour(closed)
		if !ok {
			close(release)
			t.Fatalf("Close has not returned")
		}
		if d := time.Since(start); d != 0 || err != nil {
			t.Errorf("Close from another client's callback = %v after %v, want nil at once", err, d)
		}
		if info := b.Info(); info.AbandonedDeliveries != 1 || info.AbandonedDeliveriesTotal != 1 {
			t.Errorf("AbandonedDeliveries %d, AbandonedDeliveriesTotal %d, want 1, 1", info.AbandonedDeliveries, info.AbandonedDeliveriesTotal)
		}
		close(release)
		synctest.Wait()
		if info := b.Info(); info.AbandonedDeliveries != 0 {
			t.Errorf("AbandonedDeliveries %d once the observer returned, want 0", info.AbandonedDeliveries)
		}
	})
}

// Events a lane drops are counted in ClientInfo.EventsDropped when they are
// dropped, not once the callback that blocks the lane returns: the
// connection events of a ClientConnectionMetrics that blocks, and the
// entries of the failure log of a Logger that blocks (which up to v1.31.0
// were counted only in a log line). Up to v1.31.0 EventsDropped stayed 0
// while the callback blocked.
func TestClientC8_DropsCountedWhileTheCallbackBlocks(t *testing.T) {
	t.Run("ClientConnectionMetrics", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int32
			d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
				return &failingReadConn{err: io.EOF}, nil
			}}
			c := isoClient(t, Config{Dialer: d.Dial, Metrics: &isoMetrics{conn: func(ClientConnectionEvent) {
				if calls.Add(1) == 1 {
					<-release
				}
			}}})
			// Each request fails on its connection (a discard event) and
			// the next dials a new one (a dial event).
			for range 200 {
				_, _ = isoRead(c)
				// The connection's goroutines end before the next dial.
				synctest.Wait()
			}
			synctest.Wait()
			during := c.Info().EventsDropped
			close(release)
			synctest.Wait()
			if after := c.Info().EventsDropped; during == 0 || during != after {
				t.Errorf("EventsDropped = %d while ClientConnectionMetrics blocks, %d once it returned: want the same count, above 0", during, after)
			}
		})
	})
	t.Run("Logger", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
				return &failingCloseConn{failingReadConn{err: io.EOF}}, nil
			}}
			c := isoClient(t, Config{Dialer: d.Dial, Logger: &closeFailureLogger{release: release}})
			for range 100 {
				_, _ = isoRead(c)
				synctest.Wait()
			}
			synctest.Wait()
			during := c.Info().EventsDropped
			close(release)
			synctest.Wait()
			if after := c.Info().EventsDropped; during == 0 || during != after {
				t.Errorf("EventsDropped = %d while the Logger blocks on the failure log, %d once it returned: want the same count, above 0", during, after)
			}
		})
	})
}

// The server's ConfigureTLS may not set Rand: crypto/tls reads it on the
// connection's reader, for an alert it sends from Read, where the
// application's code must not run. Up to v1.31.0 the server took it (the
// client has refused it since v1.31.0).
func TestServerConfigureTLS_RandRefused(t *testing.T) {
	pki := e2ePKI(t)
	_, err := NewServer(&ServerConfig{
		URL:           "tcp+tls://127.0.0.1:0",
		TLSServerCert: &pki.serverCert,
		TLSClientCAs:  pki.ca.pool,
		ConfigureTLS: TLSConfigurerFunc(func(c *tls.Config) error {
			c.Rand = strings.NewReader(strings.Repeat("x", 1<<16))
			return nil
		}),
	}, &fnHandler{})
	if !errors.Is(err, ErrConfigurationError) || !strings.Contains(err.Error(), "Rand") {
		t.Fatalf("NewServer with ConfigureTLS setting Rand: %v, want a configuration error naming Rand", err)
	}
}

// The decision hooks of the server, AllowClient, the Authorizer and the
// ConnectionAuthorizer, run with a bound of the library's
// (DefaultDecisionTimeout unless configured): one that has not returned by
// then is abandoned and fails closed (the connection or the request is
// refused), and is counted in Server.DecisionStats until it returns, then as
// late. The connection keeps its slot until the call returns. Up to v1.31.0
// the server waited for them without a bound of its own.
func TestServerC1_DecisionHooksBoundedByTheLibrary(t *testing.T) {
	t.Run("AllowClient", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int32
			ms, ln := startPipeServer(t, newBlockFirst(0), func(c *ServerConfig) {
				c.MaxClients = 1
				c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
					if calls.Add(1) == 1 {
						<-release
					}
					return true
				})
			})
			conn := ln.offer(t)
			start := time.Now()
			err, ok := waitOrHour(isoGo(func() error {
				_, err := conn.Read(make([]byte, 1))
				return err
			}))
			if !ok {
				close(release)
				t.Fatalf("a connection whose AllowClient blocks is neither served nor refused after %v", boundHour)
			}
			if d := time.Since(start); d != DefaultDecisionTimeout || err == nil {
				t.Errorf("connection: %v after %v, want closed at DefaultDecisionTimeout (%v)", err, d, DefaultDecisionTimeout)
			}
			want := DecisionStats{Running: 1, Abandoned: 1, AbandonedTotal: 1}
			if got := ms.DecisionStats().AllowClient; got != want {
				t.Errorf("DecisionStats().AllowClient = %+v while the call runs, want %+v", got, want)
			}
			if n := e2eServerConns(ms); n != 1 {
				t.Errorf("the server holds %d connections while the abandoned call runs, want 1 (its slot)", n)
			}
			close(release)
			synctest.Wait()
			want = DecisionStats{AbandonedTotal: 1, Late: 1}
			if got := ms.DecisionStats().AllowClient; got != want {
				t.Errorf("DecisionStats().AllowClient = %+v once it returned, want %+v", got, want)
			}
			if n := e2eServerConns(ms); n != 0 {
				t.Errorf("the server holds %d connections once the call returned, want 0", n)
			}
			next := ln.offer(t)
			sendRead(next, 2)
			if _, err := readMBAPFrame(next); err != nil {
				t.Errorf("the next connection: %v, want served", err)
			}
			_ = ms.Stop()
		})
	})
	t.Run("Authorizer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int32
			ms, ln := startPipeServer(t, newBlockFirst(0), func(c *ServerConfig) {
				c.Authorizer = RequestAuthorizerFunc(func(context.Context, *AuthorizationRequest) error {
					if calls.Add(1) == 1 {
						<-release
					}
					return nil
				})
			})
			conn := ln.offer(t)
			start := time.Now()
			sendRead(conn, 1)
			res := make(chan error, 1)
			var frame []byte
			go func() {
				var err error
				frame, err = readMBAPFrame(conn)
				res <- err
			}()
			err, ok := waitOrHour(res)
			if !ok {
				close(release)
				t.Fatalf("a request whose Authorizer blocks is neither answered nor refused after %v", boundHour)
			}
			if d := time.Since(start); d != DefaultDecisionTimeout || err != nil || len(frame) < 9 || frame[7]&0x80 == 0 || frame[8] != byte(exServerDeviceFailure) {
				t.Errorf("answer % X (%v) after %v, want Server Device Failure at DefaultDecisionTimeout (%v)", frame, err, d, DefaultDecisionTimeout)
			}
			// A further request of the connection, while the call runs, is
			// refused without calling the Authorizer.
			sendRead(conn, 2)
			if frame, err := readMBAPFrame(conn); err != nil || len(frame) < 9 || frame[7]&0x80 == 0 {
				t.Errorf("second request: % X (%v), want an exception", frame, err)
			}
			want := DecisionStats{Running: 1, Abandoned: 1, AbandonedTotal: 1, NotCalled: 1}
			if got := ms.DecisionStats().Authorizer; got != want || calls.Load() != 1 {
				t.Errorf("DecisionStats().Authorizer = %+v after %d calls, want %+v after 1", got, calls.Load(), want)
			}
			close(release)
			synctest.Wait()
			want = DecisionStats{AbandonedTotal: 1, Late: 1, NotCalled: 1}
			if got := ms.DecisionStats().Authorizer; got != want {
				t.Errorf("DecisionStats().Authorizer = %+v once it returned, want %+v", got, want)
			}
			sendRead(conn, 3)
			if frame, err := readMBAPFrame(conn); err != nil || len(frame) < 8 || frame[7]&0x80 != 0 {
				t.Errorf("third request: % X (%v), want served", frame, err)
			}
			_ = ms.Stop()
		})
	})
	t.Run("ConnectionAuthorizer", func(t *testing.T) {
		pki := e2ePKI(t)
		now := time.Now()
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			var calls atomic.Int32
			p := startPipeTLSServer(t, pki, now, func(c *ServerConfig) {
				c.ConnectionAuthorizer = ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error {
					if calls.Add(1) == 1 {
						<-release
					}
					return nil
				})
			})
			conn := p.connect(t)
			start := time.Now()
			err, ok := waitOrHour(isoGo(func() error {
				_, err := conn.Read(make([]byte, 1))
				return err
			}))
			if !ok {
				close(release)
				t.Fatalf("a connection whose ConnectionAuthorizer blocks is neither served nor refused after %v", boundHour)
			}
			if d := time.Since(start); d != DefaultDecisionTimeout || err == nil {
				t.Errorf("connection: %v after %v, want closed at DefaultDecisionTimeout (%v)", err, d, DefaultDecisionTimeout)
			}
			want := DecisionStats{Running: 1, Abandoned: 1, AbandonedTotal: 1}
			if got := p.server.DecisionStats().ConnectionAuthorizer; got != want {
				t.Errorf("DecisionStats().ConnectionAuthorizer = %+v while the call runs, want %+v", got, want)
			}
			if n := e2eServerConns(p.server); n == 0 {
				t.Errorf("the server gave the connection's slot back while the abandoned call runs")
			}
			close(release)
			synctest.Wait()
			want = DecisionStats{AbandonedTotal: 1, Late: 1}
			if got := p.server.DecisionStats().ConnectionAuthorizer; got != want {
				t.Errorf("DecisionStats().ConnectionAuthorizer = %+v once it returned, want %+v", got, want)
			}
			if n := e2eServerConns(p.server); n != 0 {
				t.Errorf("the server holds %d connections once the call returned, want 0", n)
			}
			_ = p.server.Stop()
		})
	})
}

// The ShouldRetry of an application's RetryPolicy runs with a bound of the
// library's (Config.RetryDecisionTimeout, DefaultDecisionTimeout unless
// configured): one that has not returned by then is abandoned, the request
// is not retried and fails with the attempt's error and
// ErrDecisionTimedOut, and the call is counted in ClientInfo.RetryDecisions.
// Up to v1.31.0 the request waited for it without a bound.
func TestClientC1_RetryDecisionBoundedByTheLibrary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &isoDialer{}
		var calls atomic.Int32
		c := isoClient(t, Config{Dialer: d.Dial, RetryPolicy: retryFunc(func(int, error) (bool, time.Duration) {
			if calls.Add(1) == 1 {
				<-release
			}
			return false, 0
		})})
		d.drop(0)
		start := time.Now()
		err, ok := waitOrHour(isoGo(func() error {
			_, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 1)
			return err
		}))
		if !ok {
			close(release)
			t.Fatalf("a request whose ShouldRetry blocks has not returned after %v", boundHour)
		}
		if took := time.Since(start); took != DefaultDecisionTimeout || !errors.Is(err, ErrDecisionTimedOut) {
			t.Errorf("request: %v after %v, want ErrDecisionTimedOut at DefaultDecisionTimeout (%v)", err, took, DefaultDecisionTimeout)
		}
		want := DecisionStats{Running: 1, Abandoned: 1, AbandonedTotal: 1}
		if got := c.Info().RetryDecisions; got != want {
			t.Errorf("RetryDecisions = %+v while the call runs, want %+v", got, want)
		}
		close(release)
		synctest.Wait()
		want = DecisionStats{AbandonedTotal: 1, Late: 1}
		if got := c.Info().RetryDecisions; got != want {
			t.Errorf("RetryDecisions = %+v once it returned, want %+v", got, want)
		}
		if _, err := isoRead(c); err != nil {
			t.Errorf("the next request: %v", err)
		}
	})
}

// A decision hook's bound is finite: a negative value, or one above
// MaxDecisionTimeout, is a configuration error; zero is
// DefaultDecisionTimeout.
func TestDecisionTimeouts_Validated(t *testing.T) {
	for _, d := range []time.Duration{-1, MaxDecisionTimeout + 1} {
		for name, set := range map[string]func(*ServerConfig){
			"AllowClientTimeout":          func(c *ServerConfig) { c.AllowClientTimeout = d },
			"AuthorizerTimeout":           func(c *ServerConfig) { c.AuthorizerTimeout = d },
			"ConnectionAuthorizerTimeout": func(c *ServerConfig) { c.ConnectionAuthorizerTimeout = d },
		} {
			conf := &ServerConfig{URL: "tcp://127.0.0.1:0"}
			set(conf)
			if _, err := NewServer(conf, &fnHandler{}); !errors.Is(err, ErrConfigurationError) || !strings.Contains(err.Error(), name) {
				t.Errorf("NewServer with %s %v: %v, want a configuration error naming it", name, d, err)
			}
		}
		if _, err := New(Config{URL: "tcp://127.0.0.1:502", RetryDecisionTimeout: d}); !errors.Is(err, ErrConfigurationError) || !strings.Contains(err.Error(), "RetryDecisionTimeout") {
			t.Errorf("New with RetryDecisionTimeout %v: %v, want a configuration error naming it", d, err)
		}
	}
	ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", AuthorizerTimeout: MaxDecisionTimeout}, &fnHandler{})
	if err != nil {
		t.Fatalf("NewServer with AuthorizerTimeout MaxDecisionTimeout: %v", err)
	}
	if ms.authHook.bound != MaxDecisionTimeout || ms.allowHook.bound != DefaultDecisionTimeout {
		t.Errorf("bounds %v, %v, want MaxDecisionTimeout and DefaultDecisionTimeout", ms.authHook.bound, ms.allowHook.bound)
	}
}

// An attempt whose outcome is unknown (ErrOutcomeUnknown: its write may
// still be delivered) is never retried, not even with RetryOnTimeout: the
// caller gets ErrOutcomeUnknown. Up to v1.31.0 the retry ran, the request
// returned nil, and the abandoned write could land after a later one.
func TestClientC7_UnknownOutcomeIsNotRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := &regDevice{}
		var first *laggingWriteConn
		var peers []net.Conn
		d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
			c, peer := net.Pipe()
			peers = append(peers, peer)
			go dev.serve(peer)
			if n == 0 {
				first = &laggingWriteConn{Conn: c, release: make(chan struct{})}
				return first, nil
			}
			return c, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial, RetryPolicy: NewExponentialBackoff(ExponentialBackoffConfig{MaxAttempts: 1, RetryOnTimeout: true})})
		first.armed.Store(true)
		errA := c.WriteRegister(context.Background(), 1, 0, 1)
		errB := c.WriteRegister(context.Background(), 1, 0, 2)
		close(first.release)
		synctest.Wait()
		if errA == nil && errB == nil {
			t.Errorf("WriteRegister(1) and WriteRegister(2) both returned nil, and the device ends with %d: the retry hid the unknown outcome of the first", dev.value())
		}
		if !errors.Is(errA, ErrOutcomeUnknown) {
			t.Errorf("WriteRegister(1): %v, want ErrOutcomeUnknown", errA)
		}
		if d.dials() != 2 {
			t.Errorf("%d dials, want 2 (no retry of the first write)", d.dials())
		}
		for _, p := range peers {
			_ = p.Close()
		}
		_ = first.Conn.Close()
		synctest.Wait()
	})
}

// IsRetryable reports false for an error matching ErrOutcomeUnknown, which
// also matches ErrRequestTimedOut, whatever the policy.
func TestIsRetryable_UnknownOutcome(t *testing.T) {
	err := errors.Join(ErrRequestTimedOut, ErrOutcomeUnknown)
	p := NewExponentialBackoff(ExponentialBackoffConfig{MaxAttempts: 5, RetryOnTimeout: true})
	if retry, _ := p.ShouldRetry(0, err); retry {
		t.Error("ExponentialBackoff with RetryOnTimeout retries an unknown outcome")
	}
	if retry, _ := p.ShouldRetry(0, ErrRequestTimedOut); !retry {
		t.Error("ExponentialBackoff with RetryOnTimeout does not retry a timeout (guard)")
	}
}

// An ExponentialBackoff whose MaxAttempts is zero retries DefaultMaxAttempts
// times, not without limit. Up to v1.31.0 it retried without limit.
func TestExponentialBackoff_ZeroMaxAttemptsIsFinite(t *testing.T) {
	for name, p := range map[string]RetryPolicy{
		"NewExponentialBackoff": NewExponentialBackoff(ExponentialBackoffConfig{}),
		"ExponentialBackoff":    ExponentialBackoff(time.Millisecond, time.Second, 0),
		"negative":              ExponentialBackoff(time.Millisecond, time.Second, -1),
	} {
		if retry, _ := p.ShouldRetry(DefaultMaxAttempts-1, io.EOF); !retry {
			t.Errorf("%s: retry %d not made, want it", name, DefaultMaxAttempts)
		}
		if retry, _ := p.ShouldRetry(DefaultMaxAttempts, io.EOF); retry {
			t.Errorf("%s: retry %d made, want at most DefaultMaxAttempts (%d)", name, DefaultMaxAttempts+1, DefaultMaxAttempts)
		}
	}
}

// Config.Timeout and ServerConfig.StopTimeout are finite budgets: a value
// above MaxTimeout or MaxStopTimeout is a configuration error. Up to v1.31.0
// any positive value was taken.
func TestBudgets_Capped(t *testing.T) {
	if _, err := New(Config{URL: "tcp://127.0.0.1:502", Timeout: MaxTimeout + 1}); !errors.Is(err, ErrConfigurationError) {
		t.Errorf("New with Timeout above MaxTimeout: %v, want a configuration error", err)
	}
	if _, err := New(Config{URL: "tcp://127.0.0.1:502", Timeout: MaxTimeout}); err != nil {
		t.Errorf("New with Timeout MaxTimeout: %v", err)
	}
	if _, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", StopTimeout: MaxStopTimeout + 1}, &fnHandler{}); !errors.Is(err, ErrConfigurationError) {
		t.Errorf("NewServer with StopTimeout above MaxStopTimeout: %v, want a configuration error", err)
	}
	if _, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", StopTimeout: MaxStopTimeout}, &fnHandler{}); err != nil {
		t.Errorf("NewServer with StopTimeout MaxStopTimeout: %v", err)
	}
}

// decide, at the hook's limit: a call that outlived its bound still runs, so
// the hook is not called, and the decision fails closed (NotCalled). Each
// error says which.
func TestDecisionHook_NotCalledAtTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &decisionHook{name: "Hook", bound: time.Second, limit: 1}
		release := make(chan struct{})
		_, err := h.decide(func() { <-release })
		if !errors.Is(err, ErrDecisionTimedOut) || err.Error() != "modbus: Hook did not return within 1s" {
			t.Fatalf("first call: %v, want it timed out", err)
		}
		called := false
		c, err := h.decide(func() { called = true })
		if c != nil || called || !errors.Is(err, ErrDecisionTimedOut) ||
			err.Error() != "modbus: Hook was not called: the most calls of it that run at once (1) still run" {
			t.Fatalf("at the limit: call %v, called %v, %v; want not called", c, called, err)
		}
		want := DecisionStats{Running: 1, Abandoned: 1, AbandonedTotal: 1, NotCalled: 1}
		if got := h.stats(); got != want {
			t.Errorf("stats %+v, want %+v", got, want)
		}
		close(release)
		synctest.Wait()
		want = DecisionStats{AbandonedTotal: 1, Late: 1, NotCalled: 1}
		if got := h.stats(); got != want {
			t.Errorf("stats %+v once it returned, want %+v", got, want)
		}
	})
}

// A call that returns as its bound passes, before it is abandoned, keeps
// its decision: nothing is abandoned or late.
func TestDecisionHook_ReturnsAsTheBoundPasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		h := &decisionHook{name: "Hook", bound: time.Second}
		h.afterBound = func() {
			close(release)
			synctest.Wait()
		}
		decided := false
		c, err := h.decide(func() {
			<-release
			decided = true
		})
		if err != nil || c.exited || !decided {
			t.Fatalf("decide: %v (exited %v, decided %v), want the decision", err, c.exited, decided)
		}
		if got := h.stats(); got != (DecisionStats{}) {
			t.Errorf("stats %+v, want none", got)
		}
	})
}

// pending reports only the abandoned calls of its hook that still run.
func TestConnDecisions_PendingPerHook(t *testing.T) {
	var a, b decisionHook
	d := &connDecisions{}
	running := &decisionCall{h: &a, done: make(chan struct{})}
	d.abandon(running)
	if d.pending(&b) {
		t.Error("pending(b) with a call of a running")
	}
	if !d.pending(&a) {
		t.Error("pending(a) = false with its call running")
	}
	close(running.done)
	if d.pending(&a) {
		t.Error("pending(a) once its call returned")
	}
}

// ShouldRetry of the library's own policy answers on the caller's
// goroutine.
func TestGuardedRetry_ShouldRetry(t *testing.T) {
	g := guardedRetry{p: NoRetry(), mc: &Client{}}
	if retry, delay := g.ShouldRetry(1, errors.New("x")); retry || delay != 0 {
		t.Fatalf("ShouldRetry = %v, %v; want false, 0", retry, delay)
	}
}

// A RetryPolicy that ends its goroutine fails closed: the request returns
// its attempt's error with ErrCallbackExited, and the client serves the
// next request.
func TestClientC1_RetryDecisionExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &isoDialer{}
		c := isoClient(t, Config{Dialer: d.Dial, RetryPolicy: retryFunc(func(int, error) (bool, time.Duration) {
			runtime.Goexit()
			return true, 0
		})})
		d.drop(0)
		_, err := isoRead(c)
		if !errors.Is(err, ErrCallbackExited) {
			t.Fatalf("request: %v, want ErrCallbackExited", err)
		}
		if got := c.Info().RetryDecisions; got != (DecisionStats{}) {
			t.Errorf("RetryDecisions = %+v, want none abandoned", got)
		}
		if _, err := isoRead(c); err != nil {
			t.Errorf("the next request: %v", err)
		}
	})
}

// A share ended twice is a bug of the library: doneShare panics rather
// than let the count go negative.
func TestRunGroup_NegativeCountPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("doneShare below zero did not panic")
		}
	}()
	(&runGroup{}).doneShare(&runShare{})
}
