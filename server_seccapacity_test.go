// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Security-event capacity of the accept loop's delivery (otfabric/engineering
// OBS-R03, since v1.34.0): the reports of refused connections and failed
// accepts, which are security-relevant facts, wait in a queue of their own,
// apart from the log entries of the same events. A Logger that blocks
// neither delays nor drops a report, and the losses of each are counted
// apart. Up to v1.33.x one goroutine delivered each warning before its
// report, so a Logger that blocked held every report behind it, and the
// reports beyond 64 were dropped in one count with the log entries: the
// first two tests fail there.

// A Logger that blocks while the accept loop refuses 200 connections holds
// none of their reports: each is delivered, and only log entries are
// dropped, counted as ordinary losses.
func TestServerOBSR03_BlockedLoggerDoesNotHoldReports(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const refused = 200
		log := newGatedLogger()
		m := newAdmissionMetrics()
		close(m.gate)
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		ln.offer(t)
		synctest.Wait()
		for range refused {
			ln.offer(t)
			synctest.Wait()
		}
		if _, waiting := log.snapshot(); waiting != 1 {
			t.Fatalf("%d Logger calls waiting, want 1", waiting)
		}
		rejected, connEvents, _, _, _ := m.snapshot()
		if len(rejected) != refused || countKind(connEvents, ServerConnectionRejected) != refused {
			t.Errorf("%d rejections, %d Rejected events reported while the Logger blocks, want %d each",
				len(rejected), countKind(connEvents, ServerConnectionRejected), refused)
		}
		logDropped := uint64(refused - 1 - acceptLogDepth)
		if got := ms.SecurityEventsDropped(); got != 0 {
			t.Errorf("SecurityEventsDropped = %d, want 0", got)
		}
		if got := ms.EventsDropped(); got != logDropped {
			t.Errorf("EventsDropped = %d, want the %d log entries", got, logDropped)
		}

		close(log.gate)
		synctest.Wait()
		lines, _ := log.snapshot()
		if len(lines) != 1+acceptLogDepth+1 {
			t.Fatalf("%d lines logged, want %d", len(lines), 1+acceptLogDepth+1)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// Metrics that block while the accept loop refuses 200 connections hold none
// of their log entries: each is written, and the reports beyond the 64 that
// wait are dropped and counted as security losses, then logged.
func TestServerOBSR03_BlockedReportsDoNotHoldLogger(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const refused = 200
		log := newGatedLogger()
		close(log.gate)
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		ln.offer(t)
		synctest.Wait()
		for range refused {
			ln.offer(t)
			synctest.Wait()
		}
		lines, _ := log.snapshot()
		if n := countContaining(lines, "max. number of concurrent connections reached"); n != refused {
			t.Errorf("%d refusals logged while the metrics block, want %d", n, refused)
		}
		secDropped := uint64(refused - 1 - acceptReportDepth)
		if got := ms.SecurityEventsDropped(); got != secDropped {
			t.Errorf("SecurityEventsDropped = %d, want %d", got, secDropped)
		}
		if got := ms.EventsDropped(); got != secDropped {
			t.Errorf("EventsDropped = %d, want the %d reports", got, secDropped)
		}

		close(m.gate)
		synctest.Wait()
		if rejected, _, _, _, _ := m.snapshot(); len(rejected) != 1+acceptReportDepth {
			t.Errorf("%d rejections reported, want %d", len(rejected), 1+acceptReportDepth)
		}
		lines, _ = log.snapshot()
		want := fmt.Sprintf("%d reports of the accept loop (refused connections, failed accepts) were not made: "+
			"the application's metrics had %d waiting", secDropped, acceptReportDepth)
		if countContaining(lines, want) != 1 {
			t.Errorf("no warning %q:\n%s", want, strings.Join(lines[len(lines)-3:], "\n"))
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// A flood of refusals while both the metrics and the Logger block: the
// accept loop never waits, each lane holds at most its bound, no goroutine
// is added per refusal, and every loss is counted in its own count.
func TestServerOBSR03_SecurityFloodBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const refused = 1000
		log := newGatedLogger()
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		ln.offer(t)
		synctest.Wait()
		ln.offer(t) // the first refusal: both lanes start, each in its callback
		synctest.Wait()
		before := runtime.NumGoroutine()
		start := time.Now()
		for range refused - 1 {
			ln.offer(t)
		}
		synctest.Wait()
		// Under synctest this catches a wait on a timer only; that the accept
		// loop waits for no consumer is shown by the queue lengths and the
		// goroutine count below, with both consumers blocked.
		if d := time.Since(start); d != 0 {
			t.Errorf("the refusals took %v, want no wait", d)
		}
		if after := runtime.NumGoroutine(); after > before {
			t.Errorf("%d goroutines after the flood, %d before", after, before)
		}
		ms.lock.Lock()
		run := ms.run
		ms.lock.Unlock()
		run.reports.mu.Lock()
		queuedReports := len(run.reports.events)
		run.reports.mu.Unlock()
		run.log.mu.Lock()
		queuedLog := len(run.log.events)
		run.log.mu.Unlock()
		if queuedReports != acceptReportDepth || queuedLog != acceptLogDepth {
			t.Errorf("%d reports, %d log entries wait; want %d and %d", queuedReports, queuedLog, acceptReportDepth, acceptLogDepth)
		}
		lost := uint64(refused - 1 - acceptReportDepth)
		if got := ms.SecurityEventsDropped(); got != lost {
			t.Errorf("SecurityEventsDropped = %d, want %d", got, lost)
		}
		if got := ms.acceptLogDropped.Load(); got != lost {
			t.Errorf("log entries dropped = %d, want %d", got, lost)
		}
		if got := ms.EventsDropped(); got != 2*lost {
			t.Errorf("EventsDropped = %d, want %d", got, 2*lost)
		}

		close(m.gate)
		close(log.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// rejectHookMetrics is a ConnectionMetrics whose first OnConnectionRejected
// panics and whose second ends its goroutine.
type rejectHookMetrics struct {
	hookMetrics
	calls atomic.Int32
}

func (m *rejectHookMetrics) OnConnectionRejected(string, RejectReason) {
	switch m.calls.Add(1) {
	case 1:
		panic("rejection hook failed")
	case 2:
		runtime.Goexit()
	}
}

// A report that does not return normally is logged on the log lane: while
// the Logger blocks, the reports after it are still delivered, and the
// failures are logged once the Logger takes entries again.
func TestServerOBSR03_ReportFailureLoggedOffTheReportLane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := newGatedLogger()
		m := &rejectHookMetrics{}
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		ln.offer(t)
		synctest.Wait()
		for range 4 {
			ln.offer(t)
			synctest.Wait()
		}
		if got := m.calls.Load(); got != 4 {
			t.Errorf("%d reports made while the Logger blocks, want 4", got)
		}
		close(log.gate)
		synctest.Wait()
		lines, _ := log.snapshot()
		if countContaining(lines, "did not return normally: rejection hook failed") != 1 ||
			countContaining(lines, "did not return normally: runtime.Goexit") != 1 {
			t.Errorf("the failures are not logged:\n%s", strings.Join(lines, "\n"))
		}
		if got := ms.EventsDropped(); got != 0 {
			t.Errorf("EventsDropped = %d, want 0", got)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// A Shutdown that returns at its context while a report and a log entry are
// in the application's code: what waits behind each is dropped once it
// returns, each counted in its own count, and nothing more is delivered. The
// ServerConnectionMetrics half of the refusal whose OnConnectionRejected was
// running is not made, and counted as a report dropped.
func TestServerOBSR03_ShutdownCountsLeftoversApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := newGatedLogger()
		m := newAdmissionMetrics()
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
		})
		ln.offer(t)
		synctest.Wait()
		for range 3 {
			ln.offer(t)
			synctest.Wait()
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		m.marked.Store(true)
		close(m.gate)
		close(log.gate)
		synctest.Wait()
		if n := m.late.Load(); n != 0 {
			t.Errorf("%d reports after the Shutdown returned, want none", n)
		}
		if lines, _ := log.snapshot(); len(lines) != 1 {
			t.Errorf("%d lines logged, want the one in the Logger:\n%s", len(lines), strings.Join(lines, "\n"))
		}
		if _, connEvents, _, _, _ := m.snapshot(); countKind(connEvents, ServerConnectionRejected) != 0 {
			t.Errorf("events %v: a Rejected reported after the Shutdown returned", connEvents)
		}
		if got := ms.SecurityEventsDropped(); got != 3 {
			t.Errorf("SecurityEventsDropped = %d, want the 2 reports queued and the Rejected not made", got)
		}
		if got := ms.EventsDropped(); got != 5 {
			t.Errorf("EventsDropped = %d, want the 3 reports and the 2 log entries queued", got)
		}
		if got := ms.AbandonedCallbacks(); got != 0 {
			t.Errorf("AbandonedCallbacks = %d once both returned, want 0", got)
		}
	})
}

// stoppingRejectMetrics calls Stop on its server from its first
// OnConnectionRejected.
type stoppingRejectMetrics struct {
	hookMetrics
	srv     atomic.Pointer[Server]
	stopped chan error
	calls   atomic.Int32
}

func (m *stoppingRejectMetrics) OnConnectionRejected(string, RejectReason) {
	if m.calls.Add(1) == 1 {
		m.stopped <- m.srv.Load().Stop()
	}
}

// A Stop called from a report waits for the log lane as for any other
// goroutine of the server: while the Logger blocks, it returns at
// StopTimeout, and both lanes are counted in AbandonedCallbacks until they
// return.
func TestServerOBSR03_StopFromReportWhileLoggerBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := newGatedLogger()
		m := &stoppingRejectMetrics{stopped: make(chan error, 1)}
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
			c.Logger = log
			c.StopTimeout = time.Second
		})
		m.srv.Store(ms)
		ln.offer(t)
		synctest.Wait()
		start := time.Now()
		ln.offer(t)
		var err error
		select {
		case err = <-m.stopped:
		case <-time.After(time.Minute):
			t.Fatal("Stop from the report did not return")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Stop = %v, want %v", err, context.DeadlineExceeded)
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("Stop returned after %v, want StopTimeout", d)
		}
		synctest.Wait()
		if got := ms.AbandonedCallbacks(); got != 1 {
			t.Errorf("AbandonedCallbacks = %d with the Logger blocked, want 1", got)
		}
		close(log.gate)
		synctest.Wait()
		if got := ms.AbandonedCallbacks(); got != 0 {
			t.Errorf("AbandonedCallbacks = %d once the Logger returned, want 0", got)
		}
	})
}

func countContaining(lines []string, sub string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}
