// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// regDevice answers FC 6 (write single register) on conn by storing the
// value and echoing the request, until conn is closed.
type regDevice struct {
	mu  sync.Mutex
	val uint16
}

func (d *regDevice) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	hdr := make([]byte, 7)
	for {
		if _, err := io.ReadFull(conn, hdr); err != nil {
			return
		}
		body := make([]byte, int(binary.BigEndian.Uint16(hdr[4:6]))-1)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		if body[0] == 6 {
			d.mu.Lock()
			d.val = binary.BigEndian.Uint16(body[3:5])
			d.mu.Unlock()
		}
		if _, err := conn.Write(append(append([]byte(nil), hdr...), body...)); err != nil {
			return
		}
	}
}

func (d *regDevice) value() uint16 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.val
}

// laggingWriteConn's Write, once armed, waits for release ignoring its
// deadlines and Close, then writes what it was given (a tunnel that delivers
// late); its Close does not close the link.
type laggingWriteConn struct {
	net.Conn
	armed   atomic.Bool
	release chan struct{}
}

func (c *laggingWriteConn) Write(b []byte) (int, error) {
	if c.armed.CompareAndSwap(true, false) {
		<-c.release
	}
	return c.Conn.Write(b)
}
func (c *laggingWriteConn) Close() error { return nil }

func (c *laggingWriteConn) SetDeadline(time.Time) error      { return nil }
func (c *laggingWriteConn) SetWriteDeadline(time.Time) error { return nil }

// C7: a write the client abandoned (its Config.Dialer connection's Write had
// not returned within the request's deadline plus the grace) may still be
// delivered, after a later write on a new connection: the request that
// abandoned it says that its outcome is unknown (ErrOutcomeUnknown), and
// still matches ErrRequestTimedOut. The same for a Write that Close cut
// short. Up to v1.30.0 it failed with a plain ErrRequestTimedOut.
func TestClientC7_AbandonedWriteReportsUnknownOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := &regDevice{}
		var first *laggingWriteConn
		var peers []net.Conn
		d := &isoDialer{dial: func(_ context.Context, n int) (net.Conn, error) {
			c, peer := net.Pipe()
			peers = append(peers, peer)
			go dev.serve(peer)
			if n == 0 {
				first = &laggingWriteConn{Conn: c, release: make(chan struct{})}
				return first, nil
			}
			return c, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial})
		first.armed.Store(true)
		err := c.WriteRegister(context.Background(), 1, 0, 1)
		if !errors.Is(err, ErrRequestTimedOut) || !errors.Is(err, ErrOutcomeUnknown) {
			t.Fatalf("first write: %v, want ErrRequestTimedOut and ErrOutcomeUnknown", err)
		}
		if err := c.WriteRegister(context.Background(), 1, 0, 2); err != nil {
			t.Fatalf("second write: %v", err)
		}
		// The abandoned write is delivered now, after the second: the
		// device ends with 1, which is what ErrOutcomeUnknown warned of.
		close(first.release)
		synctest.Wait()
		if v := dev.value(); v != 1 {
			t.Errorf("device register = %d, want 1: the late write models a link that delivers it", v)
		}
		for _, p := range peers {
			_ = p.Close()
		}
		_ = first.Conn.Close()
	})
}

// A Write that Close cuts short reports the same uncertainty, and a request
// that was only reading does not.
func TestAppConn_CloseWhileWriting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout})
		if err != nil {
			t.Fatal(err)
		}
		pipe, peer := net.Pipe()
		lag := &laggingWriteConn{Conn: pipe, release: make(chan struct{})}
		lag.armed.Store(true)
		conn := newAppConn(lag, c)
		_ = conn.SetDeadline(time.Now().Add(time.Hour))
		done := make(chan error, 1)
		go func() {
			_, err := conn.Write([]byte{1})
			done <- err
		}()
		synctest.Wait()
		_ = conn.Close()
		if err := <-done; !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Write during Close: %v, want net.ErrClosed and ErrOutcomeUnknown", err)
		}
		close(lag.release)
		_ = peer.Close()
		synctest.Wait()
	})
}
