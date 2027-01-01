// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Client.Close as an abort with a bounded graceful drain (row C4 of the
// concurrency matrix of otfabric/engineering): Modbus has no release
// service, so Close lets the requests in flight finish within Config.Timeout,
// then abandons the ones still running and counts them in
// ClientInfo.AbandonedRequests. A request that has not started yet fails at
// once with ErrClientNotOpen. The client runs on in-memory connections inside
// a testing/synctest bubble.

// A request in flight when Close begins finishes: Close waits for it, within
// its bound, and abandons nothing. A request waiting for the connection, or
// for a slot of the pool, has sent nothing and fails at once.
func TestClientC4_CloseLetsRequestsInFlightFinish(t *testing.T) {
	const answerAfter = 400 * time.Millisecond
	for _, maxConns := range []int{1, 2} {
		t.Run(map[int]string{1: "single", 2: "pool"}[maxConns], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered := make(chan struct{})
				var once sync.Once
				d := &isoDialer{stale: func(_, _ int) bool {
					once.Do(func() { close(entered) })
					time.Sleep(answerAfter)
					return false
				}}
				conf := Config{Dialer: d.Dial}
				if maxConns > 1 {
					conf.MaxConns, conf.MinConns = maxConns, maxConns
				}
				c := isoClient(t, conf)

				var inFlight []<-chan error
				for range maxConns {
					inFlight = append(inFlight, isoGo(func() error { _, err := isoRead(c); return err }))
				}
				<-entered
				synctest.Wait()
				waiting := isoGo(func() error { _, err := isoRead(c); return err })
				synctest.Wait()

				start := time.Now()
				closed := isoGo(c.Close)
				synctest.Wait()
				select {
				case err := <-waiting:
					if !errors.Is(err, ErrClientNotOpen) {
						t.Errorf("waiting request: %v, want ErrClientNotOpen", err)
					}
				default:
					t.Error("the waiting request still waits once Close has begun")
				}
				if err := <-closed; err != nil {
					t.Errorf("Close = %v", err)
				}
				if d := time.Since(start); d != answerAfter {
					t.Errorf("Close returned after %v, want %v (the answer of the requests in flight)", d, answerAfter)
				}
				for i, done := range inFlight {
					if err := <-done; err != nil {
						t.Errorf("request %d in flight: %v, want it to finish", i, err)
					}
				}
				if n := c.Info().AbandonedRequests; n != 0 {
					t.Errorf("AbandonedRequests = %d, want 0", n)
				}
			})
		})
	}
}

// A request that got its response before Close closed the client keeps it,
// also when Close ends before the request has returned: here the whole of
// Close runs between the two, on another goroutine while OnAttempt waits. (A
// Close that OnAttempt calls itself is TestClientL10_CallbackCallsClose.) Up to v1.35.1 such a request
// failed with ErrClientNotOpen, though its exchange was complete and it was
// not counted as abandoned.
func TestClientC4_CloseKeepsTheOutcomeOfAFinishedRequest(t *testing.T) {
	for _, maxConns := range []int{1, 2} {
		t.Run(map[int]string{1: "single", 2: "pool"}[maxConns], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c *Client
				attempts := 0
				m := &isoMetrics{attempt: func(_ int, err error) {
					attempts++
					if err != nil {
						t.Errorf("attempt: %v", err)
					}
					if err := <-isoGo(c.Close); err != nil {
						t.Errorf("Close: %v", err)
					}
				}}
				c = isoClient(t, Config{Dialer: (&isoDialer{}).Dial, MaxConns: maxConns, Metrics: m})
				if _, err := isoRead(c); err != nil {
					t.Errorf("finished request: %v, want its response", err)
				}
				if n := c.Info().AbandonedRequests; n != 0 || attempts != 1 {
					t.Errorf("AbandonedRequests = %d after %d attempts, want 0 after 1", n, attempts)
				}
				if _, err := isoRead(c); !errors.Is(err, ErrClientNotOpen) {
					t.Errorf("request after Close: %v, want ErrClientNotOpen", err)
				}
			})
		})
	}
}

// readHoldConn is a connection whose Read blocks until release is closed,
// whatever its deadline: the application's code that does not end.
type readHoldConn struct {
	net.Conn
	reading chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *readHoldConn) Read([]byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	<-c.release
	return 0, io.EOF
}

// A request still in flight when the drain ends, past Config.Timeout, is
// abandoned: Close closes its connection under it, returns, and counts it in
// ClientInfo.AbandonedRequests. The request fails with ErrClientNotOpen.
func TestClientC4_CloseAbandonsRequestsPastItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &readHoldConn{reading: make(chan struct{}), release: make(chan struct{})}
		d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
			if n > 0 {
				return nil, nil
			}
			cli, peer := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, peer) }()
			conn.Conn = cli
			return conn, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial})
		defer close(conn.release)

		req := isoGo(func() error { _, err := isoRead(c); return err })
		<-conn.reading
		start := time.Now()
		if err := c.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
		if d := time.Since(start); d != isoTimeout {
			t.Errorf("Close returned after %v, want %v (the drain's bound)", d, isoTimeout)
		}
		if n := c.Info().AbandonedRequests; n != 1 {
			t.Errorf("AbandonedRequests = %d, want 1", n)
		}
		if err := <-req; !errors.Is(err, ErrClientNotOpen) {
			t.Errorf("abandoned request: %v, want ErrClientNotOpen", err)
		}

		// The count is the client's: it stays when the client opens again,
		// and a Close with nothing in flight adds nothing.
		if err := c.Open(); err != nil {
			t.Fatalf("Open: %v", err)
		}
		if _, err := isoRead(c); err != nil {
			t.Errorf("request after Open: %v", err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("second Close = %v", err)
		}
		if n := c.Info().AbandonedRequests; n != 1 {
			t.Errorf("AbandonedRequests after a second Close = %d, want 1", n)
		}
	})
}
