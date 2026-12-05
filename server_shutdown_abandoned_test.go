// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/goid"
)

// Row C11 of the concurrency matrix of otfabric/engineering (TESTING.md),
// strict reading: after a Shutdown that returned because its context ended,
// only the goroutines of the application's callbacks that ignored the stop
// may remain; no goroutine of the library runs beside them. The tests compare
// the goroutines of the bubble before the server started with those left
// after the Shutdown (a stack diff), on in-memory connections inside a
// testing/synctest bubble, whose fake clock makes the Shutdown's context end
// at once.

// newGoroutines returns the stacks of the goroutines that are not in before,
// keyed by id, except those listed in allowed and the runtime's own.
func newGoroutines(before map[string]string, allowed ...uint64) map[string]string {
	out := make(map[string]string)
	skip := make(map[string]bool)
	for _, id := range allowed {
		skip[fmt.Sprint(id)] = true
	}
	for id, stack := range chaosGoroutines() {
		if _, ok := before[id]; !ok && !skip[id] && !runtimeGoroutine(stack) {
			out[id] = stack
		}
	}
	return out
}

// runtimeGoroutine reports whether stack is that of a goroutine the runtime
// started for itself, such as the one that runs cleanups (runtime.AddCleanup,
// which crypto/tls uses): the runtime starts it when the first cleanup is
// due, whatever the test does. Its entry function, the last frame, is in
// package runtime.
func runtimeGoroutine(stack string) bool {
	entry := ""
	for line := range strings.SplitSeq(stack, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' || strings.HasPrefix(line, "goroutine ") || strings.HasPrefix(line, "created by ") {
			continue
		}
		entry = line
	}
	return strings.HasPrefix(entry, "runtime.")
}

// startPipeServer is startAdmissionServer with the handler h.
func startPipeServer(t *testing.T, h RequestHandler, mut func(*ServerConfig)) (*Server, *pipeListener) {
	t.Helper()
	conf := &ServerConfig{URL: "tcp://pipe", MaxPendingPerHost: UnlimitedPendingPerHost}
	mut(conf)
	ms, err := NewServer(conf, h)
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

func leakReport(left map[string]string) string {
	var b strings.Builder
	for _, s := range left {
		b.WriteString(s)
		b.WriteString("\n\n")
	}
	return b.String()
}

// A handler that ignores the stop, on a connection whose client pipelined
// more requests than the connection queues: after the Shutdown, the
// handler's goroutine is the only one left. Up to v1.28.0 the goroutine
// Shutdown started to wait for the server's goroutines stayed, and the
// connection's reader stayed blocked handing over a request.
func TestServerC11_ShutdownLeavesOnlyTheAbandonedHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := chaosGoroutines()
		release := make(chan struct{})
		var handlerID atomic.Uint64
		h := &fnHandler{holding: func(*HoldingRegistersRequest) ([]uint16, error) {
			if handlerID.CompareAndSwap(0, goid.ID()) {
				<-release // ignores the stop
			}
			return []uint16{1}, nil
		}}
		ms, ln := startPipeServer(t, h, func(*ServerConfig) {})
		conn := ln.offer(t)
		// One request the handler blocks in, then more than the connection
		// queues: the reader is left holding one it cannot hand over.
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			for i := range serverPipelineDepth + 2 {
				if _, err := conn.Write(rawRequestFrame(uint16(i), 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
					return
				}
			}
		}()
		<-wrote
		synctest.Wait()
		if handlerID.Load() == 0 {
			t.Fatal("the handler was not called")
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		synctest.Wait()
		if left := newGoroutines(before, handlerID.Load()); len(left) != 0 {
			t.Errorf("%d goroutines besides the abandoned handler after Shutdown:\n%s", len(left), leakReport(left))
		}

		close(release)
		synctest.Wait()
		if left := newGoroutines(before); len(left) != 0 {
			t.Errorf("%d goroutines once the handler returned:\n%s", len(left), leakReport(left))
		}
	})
}

// The same for the goroutine that delivers the accept loop's events: an
// OnConnectionRejected that ignores the stop is all that is left.
func TestServerC11_ShutdownLeavesOnlyTheAbandonedObserver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := chaosGoroutines()
		var observerID atomic.Uint64
		m := newAdmissionMetrics()
		m.onWait = func() { observerID.CompareAndSwap(0, goid.ID()) }
		ms, ln := startPipeServer(t, holdingOne(), func(c *ServerConfig) {
			c.MaxClients = 1
			c.Metrics = m
		})
		first := ln.offer(t)
		synctest.Wait()
		wantClosedUnanswered(t, ln.offer(t)) // refused; its report waits
		synctest.Wait()
		if observerID.Load() == 0 {
			t.Fatal("OnConnectionRejected was not called")
		}
		_ = first.Close()

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := ms.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
		}
		synctest.Wait()
		if left := newGoroutines(before, observerID.Load()); len(left) != 0 {
			t.Errorf("%d goroutines besides the abandoned observer after Shutdown:\n%s", len(left), leakReport(left))
		}

		close(m.gate)
		synctest.Wait()
		if left := newGoroutines(before); len(left) != 0 {
			t.Errorf("%d goroutines once the observer returned:\n%s", len(left), leakReport(left))
		}
	})
}

// The goroutine the runtime starts to run cleanups is the runtime's; one of
// the library, or one the runtime started for it, is not.
func TestRuntimeGoroutine(t *testing.T) {
	for _, tc := range []struct {
		stack string
		want  bool
	}{
		{"goroutine 35 [runnable]:\n" +
			"sync/atomic.(*Pointer[...]).Load(0x1014c05c0?)\n\t/go/src/sync/atomic/type.go:58 +0x50\n" +
			"crypto/tls.(*weakCertCache).newCert.func1({0x0?, 0xc00008f000?})\n\t/go/src/crypto/tls/cache.go:33 +0x78\n" +
			"runtime.runCleanups()\n\t/go/src/runtime/mcleanup.go:745 +0x154", true},
		{"goroutine 7 [chan receive]:\n" +
			"github.com/otfabric/go-modbus.(*Server).serve(0xc000100000)\n\t/src/server.go:10 +0x10\n" +
			"created by github.com/otfabric/go-modbus.(*Server).Start in goroutine 1\n\t/src/server.go:5 +0x20", false},
		{"goroutine 9 [select]:\n" +
			"runtime.gopark(0x0?, 0x0?, 0x0?, 0x0?, 0x0?)\n\t/go/src/runtime/proc.go:1 +0x1\n" +
			"github.com/otfabric/go-modbus.(*Client).run(0xc000100000)\n\t/src/client.go:10 +0x10\n" +
			"created by runtime.goexit in goroutine 1\n\t/go/src/runtime/asm.s:1 +0x1", false},
	} {
		if got := runtimeGoroutine(tc.stack); got != tc.want {
			t.Errorf("runtimeGoroutine(%.40q) = %v, want %v", tc.stack, got, tc.want)
		}
	}
}
