// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

// The log entries of the accept loop reach the Logger from a goroutine of
// their own (with the metrics reports of the same events, which
// server_admission_test.go covers): rows C1 (a Logger that blocks) and C5 (more entries than the
// lane holds) of the concurrency matrix of otfabric/engineering. The server
// runs on in-memory connections inside a testing/synctest bubble (see
// server_shutdown_close_test.go), which fails the test if a goroutine is left
// when it ends.

// gatedLogger records its lines; while gated, Warnf waits until release.
type gatedLogger struct {
	mu      sync.Mutex
	lines   []string
	gate    chan struct{}
	waiting int
}

func newGatedLogger() *gatedLogger { return &gatedLogger{gate: make(chan struct{})} }

func (l *gatedLogger) add(level, format string, args ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, level+" "+fmt.Sprintf(format, args...))
	l.mu.Unlock()
}

func (l *gatedLogger) Debugf(format string, args ...any) { l.add("D", format, args...) }
func (l *gatedLogger) Infof(format string, args ...any)  { l.add("I", format, args...) }
func (l *gatedLogger) Errorf(format string, args ...any) { l.add("E", format, args...) }
func (l *gatedLogger) Warnf(format string, args ...any) {
	l.mu.Lock()
	l.waiting++
	l.mu.Unlock()
	<-l.gate
	l.mu.Lock()
	l.waiting--
	l.mu.Unlock()
	l.add("W", format, args...)
}

func (l *gatedLogger) snapshot() (lines []string, waiting int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...), l.waiting
}

// startPipeTCPServer starts a tcp server on a pipeListener.
func startPipeTCPServer(t *testing.T, maxClients uint, logger Logger) (*Server, *pipeListener) {
	t.Helper()
	ms, err := NewServer(&ServerConfig{URL: "tcp://pipe", MaxClients: maxClients, Logger: logger}, &fnHandler{})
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

// C1: while the Logger waits on the entry of a refused connection, the
// server goes on admitting: a connection that finds a free slot is served,
// and the refusals that follow are decided at once.
func TestServerAcceptLog_LoggerThatWaitsDoesNotHoldAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := newGatedLogger()
		ms, ln := startPipeTCPServer(t, 1, log)
		first := ln.dial(t)
		synctest.Wait()

		// Refused: every slot is taken. Its entry waits in the Logger.
		ln.dial(t)
		synctest.Wait()
		if _, waiting := log.snapshot(); waiting != 1 {
			t.Fatalf("%d Logger calls waiting, want 1", waiting)
		}

		// The slot comes free: the next connection is served.
		_ = first.Close()
		synctest.Wait()
		ln.dial(t)
		synctest.Wait()
		if got := e2eServerConns(ms); got != 1 {
			t.Errorf("the server serves %d connections while the Logger waits, want 1", got)
		}

		close(log.gate)
		synctest.Wait()
		lines, _ := log.snapshot()
		if len(lines) != 1 || !strings.Contains(lines[0], "max. number of concurrent connections reached") {
			t.Errorf("log = %q, want the one refusal", lines)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C5: while the Logger waits, the accept loop refuses 200 connections; one
// entry is in the Logger, acceptLogDepth wait, the rest are dropped and
// counted, as ordinary losses: no report is lost (there is no metric to
// report to). Once the Logger returns, the kept entries are written in
// order, then the count of the dropped ones, and the goroutine that wrote
// them ends.
func TestServerAcceptLog_EntriesBoundedAndCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const refused = 200
		log := newGatedLogger()
		ms, ln := startPipeTCPServer(t, 1, log)
		ln.dial(t)
		// The first refusal's entry reaches the Logger, which holds it,
		// before the others are refused: they find the writer busy.
		ln.dial(t)
		synctest.Wait()
		for range refused - 1 {
			ln.dial(t)
		}
		synctest.Wait()
		if got := e2eServerConns(ms); got != 1 {
			t.Fatalf("the server serves %d connections, want 1", got)
		}
		dropped := uint64(refused - 1 - acceptLogDepth)
		if got := ms.acceptLogDropped.Load(); got != dropped {
			t.Errorf("dropped entries = %d, want %d", got, dropped)
		}
		if got := ms.SecurityEventsDropped(); got != 0 {
			t.Errorf("SecurityEventsDropped = %d, want 0", got)
		}

		close(log.gate)
		synctest.Wait()
		lines, _ := log.snapshot()
		if len(lines) != 1+acceptLogDepth+1 {
			t.Fatalf("%d lines logged, want %d", len(lines), 1+acceptLogDepth+1)
		}
		for i, line := range lines[:1+acceptLogDepth] {
			if !strings.Contains(line, "max. number of concurrent connections reached") {
				t.Fatalf("line %d = %q, want a refusal", i, line)
			}
		}
		want := fmt.Sprintf("%d log entries of the accept loop (refused connections, failed accepts) were not written: the Logger had %d waiting", dropped, acceptLogDepth)
		if last := lines[len(lines)-1]; !strings.Contains(last, want) {
			t.Errorf("last line = %q, want %q", last, want)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// exitingLogger ends its goroutine (runtime.Goexit) in its first Warnf, once
// released, and records the warnings after it.
type exitingLogger struct {
	gatedLogger
	exited bool
}

func (l *exitingLogger) Warnf(format string, args ...any) {
	l.mu.Lock()
	first := !l.exited
	l.exited = true
	l.mu.Unlock()
	if first {
		<-l.gate
		runtime.Goexit()
	}
	l.add("W", format, args...)
}

// A Logger call that ends its goroutine loses its own entry only: a new
// goroutine writes the entries that wait.
func TestServerAcceptLog_LoggerThatEndsItsGoroutine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &exitingLogger{gatedLogger: *newGatedLogger()}
		ms, ln := startPipeTCPServer(t, 1, log)
		ln.dial(t)
		for range 3 {
			ln.dial(t)
		}
		synctest.Wait()

		close(log.gate)
		synctest.Wait()
		var refusals int
		lines, _ := log.snapshot()
		for _, line := range lines {
			if strings.HasPrefix(line, "W ") && strings.Contains(line, "max. number of concurrent connections reached") {
				refusals++
			}
		}
		if refusals != 2 {
			t.Errorf("%d refusals logged after the first entry's call ended its goroutine, want 2:\n%s", refusals, strings.Join(lines, "\n"))
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}
