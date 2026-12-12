// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Admission without application code on the accept loop: rows C1 (a callback
// that blocks), C5 (every slot taken) and C11 (Shutdown while a callback is
// abandoned) of the concurrency matrix of otfabric/engineering, for
// ServerConfig.AllowClient, ConnectionMetrics.OnConnectionRejected,
// ServerConnectionMetrics and AcceptErrorMetrics.OnAcceptError. The server
// runs on in-memory connections inside a testing/synctest bubble, which fails
// the test if a goroutine is left when it ends; time is the bubble's fake
// clock.

// admissionMetrics records the admission callbacks; while gate is open (not
// closed), OnConnectionRejected and OnAcceptError wait until it closes.
type admissionMetrics struct {
	hookMetrics
	gate chan struct{}
	// onWait, if set, is called by a callback before it waits.
	onWait func()

	mu         sync.Mutex
	waiting    int
	rejected   []RejectReason
	connEvents []ServerConnectionEventKind
	acceptErrs int
	opened     int
	// late counts the callbacks that began after the mark.
	marked atomic.Bool
	late   atomic.Int32
}

func newAdmissionMetrics() *admissionMetrics {
	return &admissionMetrics{gate: make(chan struct{})}
}

func (m *admissionMetrics) enter() {
	if m.marked.Load() {
		m.late.Add(1)
	}
}

func (m *admissionMetrics) wait() {
	if m.onWait != nil {
		m.onWait()
	}
	m.mu.Lock()
	m.waiting++
	m.mu.Unlock()
	<-m.gate
	m.mu.Lock()
	m.waiting--
	m.mu.Unlock()
}

func (m *admissionMetrics) OnConnectionRejected(_ string, reason RejectReason) {
	m.enter()
	m.mu.Lock()
	m.rejected = append(m.rejected, reason)
	m.mu.Unlock()
	m.wait()
}

func (m *admissionMetrics) OnAcceptError(error, time.Duration) {
	m.enter()
	m.mu.Lock()
	m.acceptErrs++
	m.mu.Unlock()
	m.wait()
}

func (m *admissionMetrics) OnServerConnection(ev ServerConnectionEvent) {
	m.enter()
	m.mu.Lock()
	m.connEvents = append(m.connEvents, ev.Kind)
	m.mu.Unlock()
}

func (m *admissionMetrics) OnConnectionOpened(string, string) {
	m.enter()
	m.mu.Lock()
	m.opened++
	m.mu.Unlock()
}

func (m *admissionMetrics) OnConnectionClosed(string) { m.enter() }

func (m *admissionMetrics) snapshot() (rejected []RejectReason, connEvents []ServerConnectionEventKind, acceptErrs, opened, waiting int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]RejectReason(nil), m.rejected...), append([]ServerConnectionEventKind(nil), m.connEvents...),
		m.acceptErrs, m.opened, m.waiting
}

// gatedFilter is a ServerConfig.AllowClient that allows every connection;
// the first block of its calls wait until gate closes.
type gatedFilter struct {
	gate    chan struct{}
	block   int32
	calls   atomic.Int32
	waiting atomic.Int32
}

func (f *gatedFilter) AllowClient(net.Addr) bool {
	if f.calls.Add(1) <= f.block {
		f.waiting.Add(1)
		<-f.gate
		f.waiting.Add(-1)
	}
	return true
}

// startAdmissionServer starts a tcp server on a pipeListener; mut adjusts its
// configuration. Every connection comes from one source, "pipe", so the
// source's share of connections in admission is unlimited unless mut sets it.
func startAdmissionServer(t *testing.T, mut func(*ServerConfig)) (*Server, *pipeListener) {
	t.Helper()
	conf := &ServerConfig{URL: "tcp://pipe", MaxPendingPerHost: UnlimitedPendingPerHost}
	mut(conf)
	ms, err := NewServer(conf, holdingOne())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln := newPipeListener()
	ms.listen = func(string, string) (net.Listener, error) { return ln, nil }
	if err := ms.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return ms, ln
}

// offer returns the client end of a new connection without waiting for the
// server to accept it.
func (l *pipeListener) offer(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	go func() {
		select {
		case l.conns <- server:
		case <-l.done:
			_ = server.Close()
		}
	}()
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// served reports whether a read of one holding register on conn is answered
// within a second.
func served(conn net.Conn) bool {
	deadline := time.Now().Add(time.Second)
	_ = conn.SetDeadline(deadline)
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	go func() { _, _ = conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))) }()
	resp := make([]byte, 11)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return false
	}
	return resp[7] == byte(FCReadHoldingRegisters) && resp[9] == 0x01 && resp[10] == 0x02
}

// failingListener fails its first Accept, then accepts as its pipeListener.
type failingListener struct {
	*pipeListener
	failed atomic.Bool
}

func (l *failingListener) Accept() (net.Conn, error) {
	if !l.failed.Swap(true) {
		return nil, errors.New("accept: no resources")
	}
	return l.pipeListener.Accept()
}

// C1: while AllowClient waits on one connection, the server admits and
// serves the next; the one it waits on is served once it answers.
func TestServerAdmission_AllowClientThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		filter := &gatedFilter{gate: make(chan struct{}), block: 1}
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) { c.AllowClient = filter })
		first := ln.offer(t)
		synctest.Wait()
		if got := filter.waiting.Load(); got != 1 {
			t.Errorf("%d AllowClient calls waiting, want 1", got)
		}

		second := ln.offer(t)
		if !served(second) {
			t.Error("a connection is not served while AllowClient waits on another one")
		}

		close(filter.gate)
		if !served(first) {
			t.Error("the connection AllowClient waited on is not served once it answered")
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C1: while OnConnectionRejected waits on a refused connection, the server
// goes on admitting: a connection that finds the slot free is served.
func TestServerAdmission_RejectionObserverThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
		})
		first := ln.offer(t)
		synctest.Wait()
		ln.offer(t) // refused: the slot is taken
		synctest.Wait()
		if _, _, _, _, waiting := m.snapshot(); waiting != 1 {
			t.Errorf("%d OnConnectionRejected calls waiting, want 1", waiting)
		}

		// The slot comes free.
		_ = first.Close()
		synctest.Wait()
		third := ln.offer(t)
		if !served(third) {
			t.Error("a connection is not served while OnConnectionRejected waits")
		}

		close(m.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		rejected, connEvents, _, _, _ := m.snapshot()
		if len(rejected) != 1 || rejected[0] != RejectMaxClients {
			t.Errorf("rejections %v, want [%v]", rejected, RejectMaxClients)
		}
		if n := countKind(connEvents, ServerConnectionRejected); n != 1 {
			t.Errorf("%d ServerConnectionRejected events, want 1", n)
		}
	})
}

// C1: while OnAcceptError waits on a failed Accept, the server accepts and
// serves the next connection.
func TestServerAdmission_AcceptErrorObserverThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newAdmissionMetrics()
		conf := &ServerConfig{URL: "tcp://pipe", Metrics: m}
		ms, err := NewServer(conf, holdingOne())
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ln := &failingListener{pipeListener: newPipeListener()}
		ms.listen = func(string, string) (net.Listener, error) { return ln, nil }
		if err := ms.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		synctest.Wait()
		if _, _, acceptErrs, _, waiting := m.snapshot(); acceptErrs != 1 || waiting != 1 {
			t.Errorf("%d accept errors reported, %d waiting; want 1 and 1", acceptErrs, waiting)
		}

		conn := ln.offer(t)
		if !served(conn) {
			t.Error("a connection is not served while OnAcceptError waits")
		}

		close(m.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C5: while AllowClient waits on every connection that holds a slot, a new
// connection is refused at once, reported as RejectMaxClients, and the
// server holds no more than MaxClients connections.
func TestServerAdmission_SlotsTakenWhileAllowClientWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients = 2
		filter := &gatedFilter{gate: make(chan struct{}), block: maxClients}
		m := newAdmissionMetrics()
		close(m.gate) // the observers do not wait
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = maxClients
			c.Metrics = m
			c.AllowClient = filter
		})
		for range maxClients {
			ln.offer(t)
		}
		synctest.Wait()
		if got := filter.waiting.Load(); got != maxClients {
			t.Errorf("%d AllowClient calls waiting, want %d", got, maxClients)
		}

		start := time.Now()
		refused := ln.offer(t)
		wantClosedUnanswered(t, refused)
		synctest.Wait()
		if d := time.Since(start); d != 0 {
			t.Errorf("refused after %v, want at once", d)
		}
		rejected, connEvents, _, _, _ := m.snapshot()
		if len(rejected) != 1 || rejected[0] != RejectMaxClients {
			t.Errorf("rejections %v, want [%v]", rejected, RejectMaxClients)
		}
		if n := countKind(connEvents, ServerConnectionRejected); n != 1 {
			t.Errorf("%d ServerConnectionRejected events, want 1", n)
		}
		if got := e2eServerConns(ms); got != maxClients {
			t.Errorf("the server holds %d connections, want %d", got, maxClients)
		}
		if got := filter.calls.Load(); got != maxClients {
			t.Errorf("AllowClient asked %d times, want %d: a refused connection is not asked", got, maxClients)
		}

		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C5: while OnConnectionRejected waits, the server refuses 200 connections;
// one report is in the observer, acceptReportDepth wait, the rest are dropped
// and counted as security events (since v1.34.0; up to v1.33.x in one count
// with the log entries). Once the observer returns, the kept reports are
// delivered, each to both observers, and the goroutine that delivered them
// ends.
func TestServerAdmission_RejectionReportsBoundedAndCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const refused = 200
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
		})
		ln.offer(t)
		synctest.Wait()
		for range refused {
			ln.offer(t)
			synctest.Wait()
		}
		if got := e2eServerConns(ms); got != 1 {
			t.Fatalf("the server holds %d connections, want 1", got)
		}
		dropped := uint64(refused - 1 - acceptReportDepth)
		if got := ms.SecurityEventsDropped(); got != dropped {
			t.Errorf("dropped reports = %d, want %d", got, dropped)
		}
		if got := ms.EventsDropped(); got != dropped {
			t.Errorf("EventsDropped = %d, want the %d reports (no Logger)", got, dropped)
		}

		close(m.gate)
		synctest.Wait()
		rejected, connEvents, _, _, _ := m.snapshot()
		if len(rejected) != 1+acceptReportDepth {
			t.Errorf("%d rejections reported, want %d", len(rejected), 1+acceptReportDepth)
		}
		if n := countKind(connEvents, ServerConnectionRejected); n != 1+acceptReportDepth {
			t.Errorf("%d ServerConnectionRejected events, want %d", n, 1+acceptReportDepth)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C11: a Shutdown while AllowClient waits returns when its context ends. The
// connection keeps its slot, also in the next Start of the server, until
// AllowClient returns; then it is closed unanswered, never reported opened,
// and its slot is given back.
func TestServerAdmission_ShutdownWhileAllowClientWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		filter := &gatedFilter{gate: make(chan struct{}), block: 1}
		m := newAdmissionMetrics()
		close(m.gate)
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.AllowClient = filter
		})
		abandoned := ln.offer(t)
		synctest.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("Shutdown returned after %v, want its context's 1s", d)
		}

		// Started again: the abandoned AllowClient still holds the slot.
		ln2 := newPipeListener()
		ms.listen = func(string, string) (net.Listener, error) { return ln2, nil }
		if err := ms.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		wantClosedUnanswered(t, ln2.offer(t))
		synctest.Wait()
		if rejected, _, _, _, _ := m.snapshot(); len(rejected) != 1 || rejected[0] != RejectMaxClients {
			t.Errorf("rejections %v while the abandoned AllowClient holds the slot, want [%v]", rejected, RejectMaxClients)
		}

		close(filter.gate)
		synctest.Wait()
		wantClosedUnanswered(t, abandoned)
		if _, _, _, opened, _ := m.snapshot(); opened != 0 {
			t.Errorf("%d connections reported opened, want none", opened)
		}
		if got := e2eServerConns(ms); got != 0 {
			t.Errorf("the server holds %d connections once AllowClient returned, want 0", got)
		}
		if !served(ln2.offer(t)) {
			t.Error("the slot given back is not taken by a new connection")
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C11: a Shutdown while OnConnectionRejected waits returns when its context
// ends. When the observer returns, no callback follows: neither the
// ServerConnectionMetrics report of that connection nor the report of the
// refusal queued behind it, which is dropped and counted.
func TestServerAdmission_ShutdownWhileRejectionObserverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
		})
		ln.offer(t)
		synctest.Wait()
		ln.offer(t) // refused: its report waits in the observer
		synctest.Wait()
		ln.offer(t) // refused: its report is queued
		synctest.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("Shutdown returned after %v, want its context's 1s", d)
		}

		m.marked.Store(true)
		close(m.gate)
		synctest.Wait()
		if n := m.late.Load(); n != 0 {
			t.Errorf("%d callbacks after the Shutdown returned, want none", n)
		}
		// The report queued, and the ServerConnectionMetrics half of the
		// refusal in the observer (counted since v1.34.0).
		if got := ms.SecurityEventsDropped(); got != 2 {
			t.Errorf("dropped reports = %d, want the 1 queued and the Rejected not made", got)
		}
	})
}

// stoppingLogger calls Stop on its server from its first warning.
type stoppingLogger struct {
	gatedLogger
	srv     atomic.Pointer[Server]
	stopped chan error
	once    sync.Once
}

func (l *stoppingLogger) Warnf(format string, args ...any) {
	l.add("W", format, args...)
	l.once.Do(func() { l.stopped <- l.srv.Load().Stop() })
}

// A Stop called from the Logger for the warning of a refusal returns. Since
// v1.34.0 the report of that refusal does not follow the warning: it is
// delivered apart from it, and the Stop waits for its delivery (up to
// v1.33.x the report followed the warning, and was not made after the Stop).
func TestServerAdmission_StopFromRefusalWarning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newAdmissionMetrics()
		close(m.gate)
		log := &stoppingLogger{stopped: make(chan error, 1)}
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		log.srv.Store(ms)
		ln.offer(t)
		synctest.Wait()
		ln.offer(t) // refused: its warning stops the server
		synctest.Wait()
		select {
		case err := <-log.stopped:
			if err != nil {
				t.Fatalf("Stop from the Logger: %v", err)
			}
		default:
			t.Fatal("Stop from the Logger did not return")
		}
		if rejected, connEvents, _, _, _ := m.snapshot(); len(rejected) != 1 || countKind(connEvents, ServerConnectionRejected) != 1 {
			t.Errorf("rejections %v, events %v once the Stop from the Logger returned, want the refusal's report", rejected, connEvents)
		}
	})
}

// Once nothing more is delivered for a run, a report and a log entry of its
// accept loop are dropped and counted, each in its own count, and no
// goroutine is started for them.
func TestServerAdmission_EventAfterDeliveryEnded(t *testing.T) {
	m := newAdmissionMetrics()
	ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", Metrics: m, Logger: NopLogger()}, holdingOne())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	run := &serverRun{wg: &runGroup{}}
	run.log.closed = true
	run.reports.closed = true
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	ms.acceptRefused(run, server, 1, RejectMaxClients, "rejecting %v", "pipe")
	if got := ms.acceptReportsDropped.Load(); got != 1 {
		t.Errorf("dropped reports = %d, want 1", got)
	}
	if got := ms.acceptLogDropped.Load(); got != 1 {
		t.Errorf("dropped log entries = %d, want 1", got)
	}
	if got := ms.SecurityEventsDropped(); got != 1 {
		t.Errorf("SecurityEventsDropped = %d, want 1", got)
	}
	if got := ms.EventsDropped(); got != 2 {
		t.Errorf("EventsDropped = %d, want 2", got)
	}
	for _, l := range []*acceptLane{&run.log, &run.reports} {
		if l.writing || len(l.events) != 0 {
			t.Errorf("writing %v, %d events queued; want nothing", l.writing, len(l.events))
		}
	}
}

func countKind(kinds []ServerConnectionEventKind, kind ServerConnectionEventKind) int {
	n := 0
	for _, k := range kinds {
		if k == kind {
			n++
		}
	}
	return n
}
