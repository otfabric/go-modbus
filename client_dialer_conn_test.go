// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The client owns the bound of a Config.Dialer connection's I/O (since
// v1.30.0): a Read or Write that outlives the deadline the request set, even
// on a connection that ignores SetDeadline and Close, abandons the connection
// and fails the request; the next request dials again. Up to v1.29.0 the
// request waited for the connection's method to return.

// deafConn is a connection that ignores its deadlines, and whose Close does
// nothing until release is closed: a Read the peer does not answer blocks
// until then.
type deafConn struct {
	net.Conn
	release chan struct{}
	once    sync.Once
}

func newDeafConn() (*deafConn, net.Conn) {
	c, peer := net.Pipe()
	return &deafConn{Conn: c, release: make(chan struct{})}, peer
}

func (*deafConn) SetDeadline(time.Time) error      { return nil }
func (*deafConn) SetReadDeadline(time.Time) error  { return nil }
func (*deafConn) SetWriteDeadline(time.Time) error { return nil }

func (c *deafConn) Close() error {
	<-c.release
	return c.Conn.Close()
}

// free lets the connection's Read and Close return.
func (c *deafConn) free() {
	c.once.Do(func() {
		close(c.release)
		_ = c.Conn.Close()
	})
}

// silentDevice reads requests from peer and answers none.
func silentDevice(peer net.Conn) {
	buf := make([]byte, 256)
	for {
		if _, err := peer.Read(buf); err != nil {
			return
		}
	}
}

// readWithin runs a request and returns its error and how long it took, or
// fails the test if it has not returned after wait.
func readWithin(t *testing.T, c *Client, wait time.Duration) (time.Duration, error) {
	t.Helper()
	type result struct {
		took time.Duration
		err  error
	}
	done := make(chan result, 1)
	go func() {
		took, err := isoRead(c)
		done <- result{took, err}
	}()
	select {
	case r := <-done:
		return r.took, r.err
	case <-time.After(wait):
		t.Fatalf("the request has not returned after %v", wait)
		return 0, nil
	}
}

// C1, C7, C11: the first connection's peer stops answering, and the
// connection ignores its deadlines and Close. The request fails with
// ErrRequestTimedOut within its bound plus the grace, the connection is
// abandoned and counted, the next request dials again and is served, and the
// count goes back to zero once the connection's Read returns.
func TestClientC1_DialerConnThatIgnoresDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deaf, peer := newDeafConn()
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n == 0 {
				go silentDevice(peer)
				return deaf, nil
			}
			return nil, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		took, err := readWithin(t, c, 10*time.Second)
		if !errors.Is(err, ErrRequestTimedOut) || took > isoTimeout+dialerConnGrace {
			t.Fatalf("request on the deaf connection: %v after %v, want ErrRequestTimedOut within %v",
				err, took, isoTimeout+dialerConnGrace)
		}
		synctest.Wait()
		if n := c.Info().AbandonedConns; n != 1 {
			t.Fatalf("AbandonedConns = %d, want 1", n)
		}
		if took, err := readWithin(t, c, 10*time.Second); err != nil || took != 0 {
			t.Fatalf("the next request: %v after %v, want it served on a new connection at once", err, took)
		}
		if n := d.dials(); n != 2 {
			t.Fatalf("%d dials, want 2", n)
		}
		deaf.free()
		synctest.Wait()
		if n := c.Info().AbandonedConns; n != 0 {
			t.Fatalf("AbandonedConns = %d once the connection returned, want 0", n)
		}
	})
}

// C5, C6: when every connection the client dials ignores its deadlines,
// requests keep failing within their bound; once MaxConns+1 connections are
// abandoned (2 for a single connection), a request fails at once without
// dialling; once they return, the client dials again.
func TestClientC6_DialerConnsThatIgnoreDeadlinesStayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := chaosGoroutines()
		var mu sync.Mutex
		var deafs []*deafConn
		var serve atomic.Bool
		d := &isoDialer{}
		d.dial = func(context.Context, int) (net.Conn, error) {
			if serve.Load() {
				return nil, nil
			}
			deaf, peer := newDeafConn()
			go silentDevice(peer)
			mu.Lock()
			deafs = append(deafs, deaf)
			mu.Unlock()
			return deaf, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		for i := range 6 {
			took, err := readWithin(t, c, 10*time.Second)
			if !errors.Is(err, ErrRequestTimedOut) || took > isoTimeout+dialerConnGrace {
				t.Fatalf("request %d: %v after %v, want ErrRequestTimedOut within %v", i, err, took, isoTimeout+dialerConnGrace)
			}
			if i >= 2 && took != 0 {
				t.Errorf("request %d took %v once the abandoned connections reached the bound, want at once", i, took)
			}
			synctest.Wait()
		}
		if n := d.dials(); n != 2 {
			t.Errorf("%d dials, want 2", n)
		}
		if n := c.Info().AbandonedConns; n != 2 {
			t.Errorf("AbandonedConns = %d, want 2", n)
		}
		// Each abandoned connection keeps its reader and its Close in the
		// application's code, and its peer's device: nothing else is left.
		if left := newGoroutines(before); len(left) > 2*3 {
			t.Errorf("%d goroutines, want at most 6:\n%s", len(left), leakReport(left))
		}
		mu.Lock()
		for _, deaf := range deafs {
			deaf.free()
		}
		mu.Unlock()
		synctest.Wait()
		if n := c.Info().AbandonedConns; n != 0 {
			t.Fatalf("AbandonedConns = %d once the connections returned, want 0", n)
		}
		serve.Store(true)
		if took, err := readWithin(t, c, 10*time.Second); err != nil || took != 0 {
			t.Fatalf("request once the connections returned: %v after %v, want it served at once", err, took)
		}
	})
}

// exitConn is a connection whose Read calls runtime.Goexit once armed.
type exitConn struct {
	net.Conn
	armed atomic.Bool
}

func (c *exitConn) Read(b []byte) (int, error) {
	if c.armed.Load() {
		runtime.Goexit()
	}
	return c.Conn.Read(b)
}

// C10: a Read of a Dialer connection that calls runtime.Goexit fails the
// request with ErrCallbackExited, and the request's goroutine goes on; the
// next request dials again. Up to v1.29.0 it ended the request's goroutine.
func TestClientC10_DialerConnThatExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var first *exitConn
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n != 0 {
				return nil, nil
			}
			conn, peer := net.Pipe()
			go isoDevice(peer, nil)
			first = &exitConn{Conn: conn}
			return first, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		if _, err := isoRead(c); err != nil {
			t.Fatalf("first request: %v", err)
		}
		first.armed.Store(true)
		if _, err := readWithin(t, c, 10*time.Second); !errors.Is(err, ErrCallbackExited) {
			t.Fatalf("request whose Read exits: %v, want ErrCallbackExited", err)
		}
		if _, err := readWithin(t, c, 10*time.Second); err != nil {
			t.Fatalf("next request: %v", err)
		}
		if n := d.dials(); n != 2 {
			t.Fatalf("%d dials, want 2", n)
		}
	})
}

// A Close of a Dialer connection while its Read runs makes the Read's caller
// stop waiting at once, and counts the connection as abandoned until the
// Read returns; Read and Write after Close fail at once.
func TestAppConn_CloseWhileReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New(Config{URL: "tcp://device:502"})
		if err != nil {
			t.Fatal(err)
		}
		deaf, peer := newDeafConn()
		go silentDevice(peer)
		conn := newAppConn(deaf, c)
		done := make(chan error, 1)
		go func() {
			_, err := conn.Read(make([]byte, 8))
			done <- err
		}()
		synctest.Wait()
		closed := make(chan error, 1)
		go func() { closed <- conn.Close() }()
		synctest.Wait()
		if err := <-done; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Read during Close: %v, want net.ErrClosed", err)
		}
		if n := c.Info().AbandonedConns; n != 1 {
			t.Fatalf("AbandonedConns = %d while the Read runs, want 1", n)
		}
		if _, err := conn.Write([]byte{1}); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Write after Close: %v, want net.ErrClosed", err)
		}
		if err := conn.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		deaf.free()
		synctest.Wait()
		if err := <-closed; err != nil {
			t.Fatalf("Close: %v", err)
		}
		if n := c.Info().AbandonedConns; n != 0 {
			t.Fatalf("AbandonedConns = %d once the Read returned, want 0", n)
		}
	})
}

// A deadline set while a Read waits applies to it: a deadline in the past
// (the client's interrupt of a cancelled request) ends the wait at the grace.
func TestAppConn_DeadlineMovedWhileReading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New(Config{URL: "tcp://device:502"})
		if err != nil {
			t.Fatal(err)
		}
		deaf, peer := newDeafConn()
		go silentDevice(peer)
		conn := newAppConn(deaf, c)
		start := time.Now()
		done := make(chan error, 1)
		go func() {
			_, err := conn.Read(make([]byte, 8))
			done <- err
		}()
		synctest.Wait()
		if err := conn.SetReadDeadline(time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != dialerConnGrace {
			t.Fatalf("Read: %v after %v, want os.ErrDeadlineExceeded after %v", err, time.Since(start), dialerConnGrace)
		}
		deaf.free()
		synctest.Wait()
		if n := c.Info().AbandonedConns; n != 0 {
			t.Fatalf("AbandonedConns = %d once the Read returned, want 0", n)
		}
	})
}

// stuckConn is a connection whose SetDeadline, once armed, and Close do not
// return until release is closed.
type stuckConn struct {
	net.Conn
	armed   atomic.Bool
	release chan struct{}
}

func (c *stuckConn) SetDeadline(t time.Time) error {
	if c.armed.Load() {
		<-c.release
	}
	return c.Conn.SetDeadline(t)
}

func (c *stuckConn) Close() error {
	<-c.release
	return c.Conn.Close()
}

// The connection's other methods are bound too: a SetDeadline that does not
// return fails at Config.Timeout plus the grace and abandons the connection,
// and so does a Close, which returns a timeout; both are counted until they
// return.
func TestAppConn_OtherMethodsThatDoNotReturn(t *testing.T) {
	for _, method := range []string{"SetDeadline", "Close"} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout})
				if err != nil {
					t.Fatal(err)
				}
				pipe, peer := net.Pipe()
				defer func() { _ = peer.Close() }()
				stuck := &stuckConn{Conn: pipe, release: make(chan struct{})}
				conn := newAppConn(stuck, c)
				if conn.LocalAddr() == nil || conn.RemoteAddr() == nil {
					t.Fatal("LocalAddr or RemoteAddr is nil")
				}
				start := time.Now()
				if method == "SetDeadline" {
					stuck.armed.Store(true)
					err = conn.SetDeadline(time.Now().Add(time.Hour))
				} else {
					err = conn.Close()
				}
				if !os.IsTimeout(err) || time.Since(start) != isoTimeout+dialerConnGrace {
					t.Fatalf("%s: %v after %v, want a timeout after %v", method, err, time.Since(start), isoTimeout+dialerConnGrace)
				}
				if want := "did not return within 100ms of its bound"; !strings.Contains(err.Error(), want) {
					t.Errorf("%q, want it to contain %q", err, want)
				}
				if n := c.Info().AbandonedConns; n != 1 {
					t.Fatalf("AbandonedConns = %d, want 1", n)
				}
				if err := conn.Close(); err != nil {
					t.Fatalf("Close of the abandoned connection: %v", err)
				}
				close(stuck.release)
				synctest.Wait()
				if n := c.Info().AbandonedConns; n != 0 {
					t.Fatalf("AbandonedConns = %d once %s returned, want 0", n, method)
				}
			})
		})
	}
}

// exitMethodConn is a connection whose method named exit calls
// runtime.Goexit.
type exitMethodConn struct {
	net.Conn
	exit string
}

func (c *exitMethodConn) Write(b []byte) (int, error) {
	if c.exit == "Write" {
		runtime.Goexit()
	}
	return c.Conn.Write(b)
}

func (c *exitMethodConn) SetDeadline(t time.Time) error {
	if c.exit == "SetDeadline" {
		runtime.Goexit()
	}
	return c.Conn.SetDeadline(t)
}

func (c *exitMethodConn) Close() error {
	if c.exit == "Close" {
		runtime.Goexit()
	}
	return c.Conn.Close()
}

// A method of a Dialer connection that calls runtime.Goexit fails at once
// with ErrCallbackExited, Close included, and the connection is not counted
// as abandoned: none of its goroutines still runs.
func TestAppConn_MethodsThatExit(t *testing.T) {
	for _, method := range []string{"Write", "SetDeadline", "Close"} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout})
				if err != nil {
					t.Fatal(err)
				}
				pipe, peer := net.Pipe()
				defer func() { _ = peer.Close() }()
				conn := newAppConn(&exitMethodConn{Conn: pipe, exit: method}, c)
				start := time.Now()
				switch method {
				case "Write":
					_, err = conn.Write([]byte{1})
				case "SetDeadline":
					err = conn.SetDeadline(time.Now().Add(time.Hour))
				case "Close":
					err = conn.Close()
				}
				if !errors.Is(err, ErrCallbackExited) || time.Since(start) != 0 {
					t.Fatalf("%s: %v after %v, want ErrCallbackExited at once", method, err, time.Since(start))
				}
				if method != "Close" {
					if err := conn.Close(); err != nil {
						t.Fatalf("Close after %s exited: %v", method, err)
					}
				}
				synctest.Wait()
				if n := c.Info().AbandonedConns; n != 0 {
					t.Fatalf("AbandonedConns = %d, want 0", n)
				}
			})
		})
	}
}

// A SetDeadline called while another of the connection's other methods runs
// does not wait for it: it runs on a goroutine of its own, and is bound by
// Config.Timeout plus the grace as well, abandoning the connection.
func TestAppConn_ConcurrentSetDeadlineThatDoesNotReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout})
		if err != nil {
			t.Fatal(err)
		}
		pipe, peer := net.Pipe()
		defer func() { _ = peer.Close() }()
		stuck := &stuckConn{Conn: pipe, release: make(chan struct{})}
		stuck.armed.Store(true)
		conn := newAppConn(stuck, c)
		first := make(chan error, 1)
		go func() { first <- conn.SetDeadline(time.Now().Add(time.Hour)) }()
		synctest.Wait()
		start := time.Now()
		err = conn.SetDeadline(time.Now().Add(time.Hour))
		if !os.IsTimeout(err) || time.Since(start) != isoTimeout+dialerConnGrace {
			t.Fatalf("concurrent SetDeadline: %v after %v, want a timeout after %v", err, time.Since(start), isoTimeout+dialerConnGrace)
		}
		if err := <-first; !os.IsTimeout(err) {
			t.Fatalf("first SetDeadline: %v, want a timeout", err)
		}
		if n := c.Info().AbandonedConns; n != 1 {
			t.Fatalf("AbandonedConns = %d, want 1", n)
		}
		close(stuck.release)
		synctest.Wait()
		if n := c.Info().AbandonedConns; n != 0 {
			t.Fatalf("AbandonedConns = %d once the calls returned, want 0", n)
		}
	})
}
