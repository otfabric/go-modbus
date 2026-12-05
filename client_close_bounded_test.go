// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Client.Close and the Close of a Config.Dialer connection, which is the
// application's code: rows C1 (a close that blocks), C4 and L10 (a close that
// calls Client.Close) and C11 (Close with a close that does not end) of the
// concurrency matrix of otfabric/engineering. Close waits for the
// connections at most Config.Timeout. The client runs on in-memory
// connections inside a testing/synctest bubble: time is the bubble's fake
// clock, and the bubble fails the test if a goroutine is left when it ends.

const closeBoundTimeout = 2 * time.Second

// pipeDialer returns a Dialer of in-memory connections whose Close runs
// onClose first, and the number of connections it dialled.
func pipeDialer(t *testing.T, onClose func()) (Dialer, *atomic.Int32) {
	t.Helper()
	var dialled atomic.Int32
	return func(context.Context, string, string) (net.Conn, error) {
		dialled.Add(1)
		c, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		return &closeHookConn{Conn: c, onClose: onClose}, nil
	}, &dialled
}

func openPipeClient(t *testing.T, dial Dialer, metrics ClientMetrics) *Client {
	t.Helper()
	c, err := New(Config{URL: "tcp://device:502", Timeout: closeBoundTimeout, Dialer: dial, Metrics: metrics})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	return c
}

func clientClosesReported(r *connRecorder) int {
	_, client, _ := r.snapshot()
	n := 0
	for _, ev := range client {
		if ev.Kind == ClientConnectionClosed {
			n++
		}
	}
	return n
}

// C4, L10: the Close of a Dialer connection calls Client.Close. Up to v1.25.0
// neither Close returned. Both now return at the bound, the client is closed,
// and it opens again.
func TestClientL10_DialerConnCloseCallsClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		var nested error
		var once atomic.Bool
		dial, _ := pipeDialer(t, func() {
			if once.CompareAndSwap(false, true) {
				nested = c.Close()
			}
		})
		c = openPipeClient(t, dial, nil)

		start := time.Now()
		err := c.Close()
		if d := time.Since(start); d != closeBoundTimeout {
			t.Errorf("Close returned after %v, want %v", d, closeBoundTimeout)
		}
		// The nested Close and the outer one share the bound: which of them
		// ends first at that instant decides whether the outer one saw the
		// close end. Either way the account agrees with the error.
		synctest.Wait()
		if nested != nil {
			t.Errorf("nested Close = %v, want nil", nested)
		}
		if abandoned := c.Info().AbandonedCloses; (err != nil) != (abandoned == 1) || abandoned > 1 {
			t.Errorf("Close = %v with %d abandoned closes", err, abandoned)
		}
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Close = %v, want nil or os.ErrDeadlineExceeded", err)
		}
		if c.Info().IsOpen {
			t.Error("the client is open after Close")
		}
		if err := c.Open(); err != nil {
			t.Fatalf("Open after Close: %v", err)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})
}

// C1, C11: the Close of a Dialer connection blocks. Close returns at the bound
// with an error matching os.ErrDeadlineExceeded and counts the close it
// abandoned; a Close made meanwhile returns nil at the same deadline; the
// client opens again while the old close still runs. The close is reported
// to ClientConnectionMetrics once it has ended, and its goroutine ends then.
func TestClientClose_DialerConnCloseThatBlocks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var blocked atomic.Bool
		dial, dialled := pipeDialer(t, func() {
			if blocked.CompareAndSwap(false, true) {
				<-release
			}
		})
		rec := &connRecorder{}
		c := openPipeClient(t, dial, rec)

		start := time.Now()
		first := make(chan error, 1)
		go func() { first <- c.Close() }()
		synctest.Wait()
		second := make(chan error, 1)
		go func() { second <- c.Close() }()

		if err := <-first; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("Close = %v, want os.ErrDeadlineExceeded", err)
		}
		if err := <-second; err != nil {
			t.Errorf("concurrent Close = %v, want nil", err)
		}
		if d := time.Since(start); d != closeBoundTimeout {
			t.Errorf("Close returned after %v, want %v", d, closeBoundTimeout)
		}
		if n := c.Info().AbandonedCloses; n != 1 {
			t.Errorf("abandoned closes = %d, want 1", n)
		}
		if n := clientClosesReported(rec); n != 0 {
			t.Errorf("%d closes reported while the close still runs, want 0", n)
		}

		// The client is closed: it opens again, on a new connection.
		if err := c.Open(); err != nil {
			t.Fatalf("Open while the old close runs: %v", err)
		}
		if n := dialled.Load(); n != 2 {
			t.Errorf("%d connections dialled, want 2", n)
		}

		close(release)
		synctest.Wait()
		if n := clientClosesReported(rec); n != 1 {
			t.Errorf("%d closes reported once the close ended, want 1", n)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("Close of the new connection: %v", err)
		}
		if n := c.Info().AbandonedCloses; n != 1 {
			t.Errorf("abandoned closes = %d, want 1", n)
		}
	})
}

// clientClosing.wait, which a Close uses for its own close and a second Close
// for the first one's: it reports an ended close as ended whenever it is
// called, waits for one that ends before the deadline, and stops waiting at
// the deadline for one that does not.
func TestClientClosing_Wait(t *testing.T) {
	newClosing := func() *clientClosing {
		c := &clientClosing{done: make(chan struct{}), drained: make(chan struct{})}
		c.deadline = time.Now().Add(closeBoundTimeout)
		close(c.drained)
		return c
	}
	t.Run("ended", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newClosing()
			close(c.done)
			time.Sleep(2 * closeBoundTimeout) // past the deadline
			if !c.wait() {
				t.Error("wait = false for a close that has ended")
			}
		})
	})
	t.Run("ends before the deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newClosing()
			start := time.Now()
			go func() {
				time.Sleep(closeBoundTimeout / 2)
				close(c.done)
			}()
			if !c.wait() {
				t.Error("wait = false for a close that ended before the deadline")
			}
			if d := time.Since(start); d != closeBoundTimeout/2 {
				t.Errorf("wait returned after %v, want %v", d, closeBoundTimeout/2)
			}
		})
	})
	t.Run("deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := newClosing()
			start := time.Now()
			if c.wait() {
				t.Error("wait = true for a close that has not ended")
			}
			if d := time.Since(start); d != closeBoundTimeout {
				t.Errorf("wait returned after %v, want %v", d, closeBoundTimeout)
			}
			close(c.done)
		})
	})
	t.Run("waits for the drain", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c := &clientClosing{done: make(chan struct{}), drained: make(chan struct{})}
			go func() {
				time.Sleep(closeBoundTimeout)
				c.deadline = time.Now().Add(closeBoundTimeout)
				close(c.drained)
				time.Sleep(closeBoundTimeout / 2)
				close(c.done)
			}()
			start := time.Now()
			if !c.wait() {
				t.Error("wait = false for a close that ended before the deadline")
			}
			if d, want := time.Since(start), closeBoundTimeout+closeBoundTimeout/2; d != want {
				t.Errorf("wait returned after %v, want %v", d, want)
			}
		})
	})
}
