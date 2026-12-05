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

// Server.AbandonedCallbacks counts the callbacks a Shutdown stopped waiting
// for, one per connection or delivery of the accept loop's events, until
// they return: also once the server has been started again.
func TestServerAbandonedCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var calls atomic.Int32
		h := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			if calls.Add(1) <= 2 {
				<-release // ignores the stop
			}
			return []uint16{1}, nil
		}}
		ms, ln := startPipeServer(t, h, func(*ServerConfig) {})
		if n := ms.AbandonedCallbacks(); n != 0 {
			t.Fatalf("AbandonedCallbacks = %d before any Shutdown, want 0", n)
		}
		for i := range 2 {
			conn := ln.offer(t)
			go func() {
				_, _ = conn.Write(rawRequestFrame(uint16(i), 1, byte(FCReadHoldingRegisters), u16(0, 1)))
			}()
		}
		synctest.Wait()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		if n := ms.AbandonedCallbacks(); n != 2 {
			t.Fatalf("AbandonedCallbacks = %d after the Shutdown gave up on two handlers, want 2", n)
		}

		// Started again: they still count.
		ln2 := newPipeListener()
		ms.listen = func(string, string) (net.Listener, error) { return ln2, nil }
		if err := ms.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		if n := ms.AbandonedCallbacks(); n != 2 {
			t.Fatalf("AbandonedCallbacks = %d after Start, want 2", n)
		}
		close(release)
		synctest.Wait()
		if n := ms.AbandonedCallbacks(); n != 0 {
			t.Fatalf("AbandonedCallbacks = %d once the handlers returned, want 0", n)
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if n := ms.AbandonedCallbacks(); n != 0 {
			t.Fatalf("AbandonedCallbacks = %d after a Stop that waited, want 0", n)
		}
	})
}

func TestRunGroup(t *testing.T) {
	var g runGroup
	select {
	case <-g.Zero():
	default:
		t.Fatal("Zero of an empty group is not closed")
	}
	g.Add(2)
	z, z2 := g.Zero(), g.Zero()
	g.Done()
	select {
	case <-z:
		t.Fatal("Zero closed with one left")
	case <-z2:
		t.Fatal("Zero closed with one left")
	default:
	}
	g.Done()
	<-z
	<-z2
	g.Wait()

	var abandoned atomic.Int64
	var total atomic.Uint64
	s1, s2 := g.newShare(), g.newShare()
	s1.done() // ends before the abandon: not counted
	g.abandon(&abandoned, &total, false)
	g.abandon(&abandoned, &total, false) // once
	if n, tn := abandoned.Load(), total.Load(); n != 1 || tn != 1 {
		t.Fatalf("abandoned = %d, total %d, want 1, 1", n, tn)
	}
	// A share started after the abandon is not counted.
	s3 := g.newShare()
	s3.done()
	s2.done()
	if n, tn := abandoned.Load(), total.Load(); n != 0 || tn != 1 {
		t.Fatalf("abandoned = %d, total %d after the share ended, want 0, 1", n, tn)
	}
	g.Wait()

	defer func() {
		if recover() == nil {
			t.Error("a negative count did not panic")
		}
	}()
	g.Done()
}
