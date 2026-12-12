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
)

// The goroutine that reads a connection's requests runs none of the
// application's code (CONC-R02, since v1.30.0): its Logger entries are
// recorded for the connection's goroutine, which writes them before it
// dispatches the next request and when the connection ends. Up to v1.29.0
// the reader called the Logger itself.

// rxLogger calls at on its n-th entry that contains "RX:", the entries the
// reader makes for the requests it reads.
type rxLogger struct {
	n     int32
	seen  atomic.Int32
	at    func()
	lines atomic.Int32
}

func (l *rxLogger) Debugf(f string, a ...any) {
	l.lines.Add(1)
	if strings.Contains(fmt.Sprintf(f, a...), "RX:") && l.seen.Add(1) == l.n {
		l.at()
	}
}
func (l *rxLogger) Infof(string, ...any)  {}
func (l *rxLogger) Warnf(string, ...any)  {}
func (l *rxLogger) Errorf(string, ...any) {}

// C1: a Logger that blocks on the entry of a request the client pipelined
// does not stop the reader: when the client leaves, the handler of the
// request in progress has its context cancelled at once. Up to v1.29.0 the
// reader was blocked in the Logger and never saw the client leave.
func TestServerC1_LoggerThatBlocksDoesNotHoldTheReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		l := &rxLogger{n: 2, at: func() { <-release }}
		var ended atomic.Bool
		h := &ctxHandler{fn: func(ctx context.Context) error {
			<-ctx.Done()
			ended.Store(true)
			return ctx.Err()
		}}
		ms, ln := startPipeServer(t, h, func(c *ServerConfig) { c.Logger = l })
		conn := ln.offer(t)
		sendRead(conn, 1)
		synctest.Wait()
		sendRead(conn, 2) // its entry is the one the Logger blocks on
		synctest.Wait()
		_ = conn.Close()
		synctest.Wait()
		if !ended.Load() {
			t.Fatal("the handler's context did not end when the client left: the reader is held by the Logger")
		}
		close(release)
		synctest.Wait()
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// C10: a Logger that calls runtime.Goexit on the entry of a request ends the
// connection's goroutine, and the connection is closed and reported with
// CloseCallbackExited and ErrCallbackExited, as for any callback of the
// connection. Up to v1.29.0 it ended the reader instead, and the connection
// was reported closed with CloseReason(0) and no error.
func TestServerC10_LoggerThatExitsOnARequestEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &rxLogger{n: 2, at: runtime.Goexit}
		m := &surfaceMetrics{}
		ms, ln := startPipeServer(t, holdingOne(), func(c *ServerConfig) {
			c.Logger = l
			c.Metrics = m
		})
		conn := ln.offer(t)
		if !served(conn) {
			t.Fatal("the first request was not served")
		}
		sendRead(conn, 2)
		synctest.Wait()
		wantClosedUnanswered(t, conn)
		closes := m.closesSnap()
		if len(closes) != 1 || closes[0].reason != CloseCallbackExited || !errors.Is(closes[0].err, ErrCallbackExited) {
			t.Fatalf("closes %+v, want one with CloseCallbackExited and ErrCallbackExited", closes)
		}
		if !served(ln.offer(t)) {
			t.Error("another connection is not served")
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// The reader's entries are written on the connection's goroutine, each before
// the request it was made for is dispatched: the handler of a request sees
// its RX entry written.
func TestServerReaderLog_WrittenBeforeTheRequestIsDispatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &rxLogger{n: -1, at: func() {}}
		var seen []int32
		h := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			seen = append(seen, l.seen.Load())
			return []uint16{0x0102}, nil
		}}
		ms, ln := startPipeServer(t, h, func(c *ServerConfig) { c.Logger = l })
		conn := ln.offer(t)
		for range 3 {
			if !served(conn) {
				t.Fatal("not served")
			}
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if fmt.Sprint(seen) != "[1 2 3]" {
			t.Fatalf("RX entries written when each handler ran: %v, want [1 2 3]", seen)
		}
	})
}

// The entries the reader made after the last request, the warning for a
// header it could not frame, are written when the connection ends.
func TestServerReaderLog_WrittenWhenTheConnectionEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var warned atomic.Bool
		l := &isoLogger{warn: func(msg string) {
			if strings.Contains(msg, "unexpected protocol id") {
				warned.Store(true)
			}
		}}
		ms, ln := startPipeServer(t, holdingOne(), func(c *ServerConfig) { c.Logger = l })
		conn := ln.offer(t)
		frame := rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))
		frame[2] = 7 // protocol ID 0x0700
		go func() { _, _ = conn.Write(frame) }()
		wantClosedUnanswered(t, conn)
		synctest.Wait()
		if !warned.Load() {
			t.Fatal("the reader's warning was not written")
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// EventsDropped counts the accept loop's reports and log entries and the
// reader's entries the server dropped, SecurityEventsDropped only the
// reports; each loss of reader entries is logged.
func TestServerEventsDropped(t *testing.T) {
	log := &e2eLogger{}
	ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", Logger: log}, holdingOne())
	if err != nil {
		t.Fatal(err)
	}
	if n := ms.EventsDropped(); n != 0 {
		t.Fatalf("EventsDropped = %d before anything was dropped", n)
	}
	ms.acceptLogDropped.Add(2)
	ms.readLogDropped(3)
	if n := ms.SecurityEventsDropped(); n != 0 {
		t.Fatalf("SecurityEventsDropped = %d after ordinary losses only, want 0", n)
	}
	ms.acceptReportsDropped.Add(7)
	if n := ms.EventsDropped(); n != 12 {
		t.Fatalf("EventsDropped = %d, want 12", n)
	}
	if n := ms.SecurityEventsDropped(); n != 7 {
		t.Fatalf("SecurityEventsDropped = %d, want 7", n)
	}
	if !log.has("W ", "3 log entries of the connection's reader were dropped") {
		t.Fatalf("no warning for the drop:\n%s", log.dump())
	}
}
