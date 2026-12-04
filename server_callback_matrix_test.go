// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Rows C1, C3, C5, C6 and C7 of the concurrency matrix of otfabric/engineering
// (TESTING.md) for the server's RequestHandler, which runs on the goroutine
// of its connection. The server runs on in-memory connections inside a
// testing/synctest bubble: time is the bubble's fake clock, and the bubble
// fails the test if a goroutine is left when it ends.

// blockFirst is a handler whose first n calls of HandleHoldingRegisters wait
// for release, ignoring their context; the others answer at once.
type blockFirst struct {
	fnHandler
	n       int32
	calls   atomic.Int32
	release chan struct{}
}

func newBlockFirst(n int32) *blockFirst {
	h := &blockFirst{n: n, release: make(chan struct{})}
	h.holding = func(*HoldingRegistersRequest) ([]uint16, error) {
		if h.calls.Add(1) <= h.n {
			<-h.release
		}
		return []uint16{0x0102}, nil
	}
	return h
}

// sendRead writes a read of one holding register on conn without waiting
// for the answer.
func sendRead(conn net.Conn, txn uint16) {
	go func() {
		_, _ = conn.Write(rawRequestFrame(txn, 1, byte(FCReadHoldingRegisters), u16(0, 1)))
	}()
}

// blocker makes the first call of the callback named target wait for
// release, ignoring its context; every other call returns at once.
type blocker struct {
	target  string
	hit     atomic.Bool
	release chan struct{}
}

func (b *blocker) at(name string) {
	if name == b.target && b.hit.CompareAndSwap(false, true) {
		<-b.release
	}
}

// blockerMetrics is a ServerMetrics with ConnectionLifecycleMetrics whose
// methods call b.at with their name.
type blockerMetrics struct{ b *blocker }

func (m blockerMetrics) OnRequest(uint8, FunctionCode)                     { m.b.at("OnRequest") }
func (m blockerMetrics) OnResponse(uint8, FunctionCode, time.Duration)     { m.b.at("OnResponse") }
func (m blockerMetrics) OnError(uint8, FunctionCode, time.Duration, error) { m.b.at("OnError") }
func (m blockerMetrics) OnConnectionOpened(string, string)                 { m.b.at("OnConnectionOpened") }
func (m blockerMetrics) OnConnectionClosed(string)                         { m.b.at("OnConnectionClosed") }

// C1: a callback that blocks on a connection's goroutine holds that
// connection only: another connection is served at once, for every callback
// the server calls there while serving a request (AllowClient,
// OnConnectionRejected and OnAcceptError: server_admission_test.go). The
// blocked request is answered once the callback returns; the client's own
// timeout is its budget.
func TestServerC1_BlockedCallbackLeavesOtherConnectionsServed(t *testing.T) {
	for _, target := range []string{"RequestHandler", "OnConnectionOpened", "OnRequest", "Authorizer", "OnResponse", "PDUTap"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &blocker{target: target, release: make(chan struct{})}
				h := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
					b.at("RequestHandler")
					return []uint16{0x0102}, nil
				}}
				ms, ln := startPipeServer(t, h, func(c *ServerConfig) {
					c.Metrics = blockerMetrics{b}
					c.Authorizer = RequestAuthorizerFunc(func(context.Context, *AuthorizationRequest) error {
						b.at("Authorizer")
						return nil
					})
					c.PDUTap = ServerPDUTapFunc(func(context.Context, ServerPDUExchange) { b.at("PDUTap") })
				})
				blocked := ln.offer(t)
				sendRead(blocked, 1)
				synctest.Wait()
				if !b.hit.Load() {
					t.Fatalf("%s was not called", target)
				}
				start := time.Now()
				if !served(ln.offer(t)) {
					t.Fatalf("another connection is not served while %s blocks", target)
				}
				if d := time.Since(start); d != 0 {
					t.Errorf("the other connection was served after %v, want at once", d)
				}
				close(b.release)
				if !served(blocked) {
					// served reads the answer to the request sent above first.
					t.Errorf("the blocked connection is not served once %s returned", target)
				}
				if err := ms.Stop(); err != nil {
					t.Fatalf("Stop: %v", err)
				}
			})
		})
	}
}

// apiCaller is a handler that calls the server's other methods.
type apiCaller struct {
	fnHandler
	ms     *Server
	other  ConnectionID
	closed atomic.Bool
}

// C3: a handler that calls the server's other methods (Addr,
// MetricsExtensions, AbandonedCallbacks, CloseConnection of another
// connection) gets their results and answers: the server holds none of its
// locks while the handler runs.
func TestServerC3_HandlerCallsOtherMethods(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &apiCaller{}
		h.holding = func(*HoldingRegistersRequest) ([]uint16, error) {
			_ = h.ms.Addr()
			_ = h.ms.MetricsExtensions()
			_ = h.ms.AbandonedCallbacks()
			h.closed.Store(h.ms.CloseConnection(h.other))
			return []uint16{0x0102}, nil
		}
		m := &surfaceMetrics{}
		ms, ln := startPipeServer(t, h, func(c *ServerConfig) { c.Metrics = m })
		h.ms = ms
		other := ln.offer(t)
		synctest.Wait()
		evs := m.connSnap()
		if len(evs) != 1 || evs[0].Kind != ServerConnectionOpened {
			t.Fatalf("events %+v, want the other connection opened", evs)
		}
		h.other = evs[0].ConnectionID
		if !served(ln.offer(t)) {
			t.Fatal("the handler that calls the server's methods did not answer")
		}
		if !h.closed.Load() {
			t.Error("CloseConnection from the handler did not close the other connection")
		}
		wantClosedUnanswered(t, other)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C5: with every MaxClients slot held by a connection whose handler blocks,
// a new connection is refused at once (RejectMaxClients) and reported; the
// delivery of that report, a category of its own, is not held by the
// handlers.
func TestServerC5_SlotsHeldByBlockedHandlers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBlockFirst(2)
		m := newAdmissionMetrics()
		close(m.gate)
		ms, ln := startPipeServer(t, h, func(c *ServerConfig) {
			c.MaxClients = 2
			c.Metrics = m
		})
		var held []net.Conn
		for i := range 2 {
			conn := ln.offer(t)
			held = append(held, conn)
			sendRead(conn, uint16(i))
		}
		synctest.Wait()
		if h.calls.Load() != 2 {
			t.Fatalf("%d handlers blocked, want 2", h.calls.Load())
		}
		start := time.Now()
		wantClosedUnanswered(t, ln.offer(t))
		if d := time.Since(start); d != 0 {
			t.Errorf("the refusal took %v, want at once", d)
		}
		synctest.Wait()
		if rejected, _, _, _, _ := m.snapshot(); len(rejected) != 1 || rejected[0] != RejectMaxClients {
			t.Errorf("rejections %v, want [%v]", rejected, RejectMaxClients)
		}
		close(h.release)
		for _, conn := range held {
			_ = conn.Close()
		}
		synctest.Wait()
		if !served(ln.offer(t)) {
			t.Error("a slot given back is not taken by a new connection")
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C6, C11: Shutdowns that keep timing out on handlers that ignore the stop,
// with the server started again after each: the abandoned handlers keep their
// MaxClients slots across the restarts, so at most MaxClients of them run,
// the connections beyond are refused, AbandonedCallbacks counts them, and
// nothing else of the server is left; once they return, nothing is, and their
// slots serve new connections.
func TestServerC6_RepeatedShutdownTimeoutsStayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := chaosGoroutines()
		const maxClients = 2
		h := newBlockFirst(maxClients)
		m := newAdmissionMetrics()
		close(m.gate)
		ms, err := NewServer(&ServerConfig{URL: "tcp://pipe", MaxClients: maxClients,
			MaxPendingPerHost: UnlimitedPendingPerHost, Metrics: m}, h)
		if err != nil {
			t.Fatal(err)
		}
		for cycle := range 4 {
			ln := newPipeListener()
			ms.listen = func(string, string) (net.Listener, error) { return ln, nil }
			if err := ms.Start(); err != nil {
				t.Fatalf("cycle %d: Start: %v", cycle, err)
			}
			conn := ln.offer(t)
			sendRead(conn, uint16(cycle))
			synctest.Wait()
			if cycle >= maxClients {
				wantClosedUnanswered(t, conn)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			err := ms.Shutdown(ctx)
			cancel()
			want := min(cycle+1, maxClients)
			if cycle < maxClients && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("cycle %d: Shutdown = %v, want %v", cycle, err, context.DeadlineExceeded)
			}
			synctest.Wait()
			if n := ms.AbandonedCallbacks(); n != want {
				t.Errorf("cycle %d: AbandonedCallbacks = %d, want %d", cycle, n, want)
			}
			if n := h.calls.Load(); n != int32(want) {
				t.Errorf("cycle %d: %d handlers called, want %d", cycle, n, want)
			}
			if left := newGoroutines(before); len(left) != want {
				t.Errorf("cycle %d: %d goroutines left, want the %d abandoned handlers:\n%s", cycle, len(left), want, leakReport(left))
			}
		}
		close(h.release)
		synctest.Wait()
		if n := ms.AbandonedCallbacks(); n != 0 {
			t.Errorf("AbandonedCallbacks = %d once the handlers returned, want 0", n)
		}
		if left := newGoroutines(before); len(left) != 0 {
			t.Errorf("%d goroutines once the handlers returned:\n%s", len(left), leakReport(left))
		}
		// Their slots were given back: both are taken by new connections.
		ln := newPipeListener()
		ms.listen = func(string, string) (net.Listener, error) { return ln, nil }
		if err := ms.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		for i := range maxClients {
			if !served(ln.offer(t)) {
				t.Errorf("connection %d not served once the abandoned handlers returned", i)
			}
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// outcomeMetrics is surfaceMetrics that also counts OnResponse.
type outcomeMetrics struct {
	surfaceMetrics
	responses atomic.Int32
}

func (m *outcomeMetrics) OnResponse(uint8, FunctionCode, time.Duration) { m.responses.Add(1) }

// C7: the answer of a handler that returns after the Shutdown that gave up on
// it is discarded: nothing is written to its connection. The handler's own
// outcome is reported as it happened (ServerMetrics.OnResponse: the handler
// answered), and the connection's close reason, CloseServerStopped, says the
// answer was not delivered.
func TestServerC7_AnswerAfterShutdownIsDiscarded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBlockFirst(1)
		m := &outcomeMetrics{}
		ms, ln := startPipeServer(t, h, func(c *ServerConfig) { c.Metrics = m })
		conn := ln.offer(t)
		sendRead(conn, 1)
		synctest.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		if c := m.closesSnap(); len(c) != 0 {
			t.Fatalf("closes %+v reported while the handler runs", c)
		}
		close(h.release)
		synctest.Wait()
		wantClosedUnanswered(t, conn)
		if n := m.responses.Load(); n != 1 {
			t.Errorf("OnResponse called %d times, want the handler's outcome once", n)
		}
		if c := m.closesSnap(); len(c) != 1 || c[0].reason != CloseServerStopped {
			t.Errorf("closes %+v, want one with CloseServerStopped", c)
		}
	})
}
