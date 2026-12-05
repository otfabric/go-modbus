// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/otfabric/go-modbus/internal/apperr"
)

// dialerConnGrace is how long after its bound a method of a Config.Dialer
// connection may still return before the client abandons the connection: a
// connection that honours its deadlines returns its own timeout first.
const dialerConnGrace = 100 * time.Millisecond

// errDialerConnClosed is the error of a method of a Config.Dialer connection
// the client has closed or abandoned.
var errDialerConnClosed = fmt.Errorf("modbus: the Config.Dialer connection is closed: %w", net.ErrClosed)

// abandonedIOError is the error of a method of a Config.Dialer connection that
// did not return within its bound. It is a timeout (os.IsTimeout, errors.Is
// os.ErrDeadlineExceeded): the request fails with ErrRequestTimedOut. For a
// Write (write) it also matches ErrOutcomeUnknown: the write may still be
// delivered.
type abandonedIOError struct {
	name  string
	write bool
}

func (e *abandonedIOError) Error() string {
	if e.write {
		return fmt.Sprintf("modbus: %s did not return within %v of its bound: the connection is abandoned, and the write may still be delivered", e.name, dialerConnGrace)
	}
	return fmt.Sprintf("modbus: %s did not return within %v of its bound: the connection is abandoned", e.name, dialerConnGrace)
}

func (e *abandonedIOError) Timeout() bool { return true }
func (e *abandonedIOError) Unwrap() []error {
	if e.write {
		return []error{os.ErrDeadlineExceeded, ErrOutcomeUnknown}
	}
	return []error{os.ErrDeadlineExceeded}
}

// errWriteClosed is the error of a Write of a Config.Dialer connection that
// the client closed while the Write ran: it may still be delivered.
var errWriteClosed = fmt.Errorf("modbus: the Config.Dialer connection was closed while its Write ran: %w: %w", net.ErrClosed, ErrOutcomeUnknown)

// appOpKind is a method of a Config.Dialer connection.
type appOpKind uint8

const (
	opRead appOpKind = iota
	opWrite
	opSetDeadline
	opSetReadDeadline
	opSetWriteDeadline
	opLocalAddr
	opRemoteAddr
	opClose
)

var appOpNames = [...]string{
	opRead:             "net.Conn.Read (Config.Dialer)",
	opWrite:            "net.Conn.Write (Config.Dialer)",
	opSetDeadline:      "net.Conn.SetDeadline (Config.Dialer)",
	opSetReadDeadline:  "net.Conn.SetReadDeadline (Config.Dialer)",
	opSetWriteDeadline: "net.Conn.SetWriteDeadline (Config.Dialer)",
	opLocalAddr:        "net.Conn.LocalAddr (Config.Dialer)",
	opRemoteAddr:       "net.Conn.RemoteAddr (Config.Dialer)",
	opClose:            "net.Conn.Close (Config.Dialer)",
}

// appOp is a call of a method; appResult what it returned.
type appOp struct {
	kind appOpKind
	b    []byte
	t    time.Time
}

type appResult struct {
	n    int
	err  error
	addr net.Addr
}

// appConn is a connection returned by Config.Dialer, with every method called
// through callTransport: a method that does not return normally fails with an
// error that says so, as a failed read or write does, and the connection is
// not used again. LocalAddr and RemoteAddr return nil then.
//
// The client owns the bound of every method (CONC-R01, since v1.30.0). They
// run on goroutines of the connection's own: one for Read, one for Write, one
// for the others, and Close on a goroutine of its own. The caller waits for
// Read and Write until the deadline the request set (Config.Timeout, or its
// context's; it is also passed on to the connection), for the others until
// Config.Timeout from the call, plus dialerConnGrace. A method that has not
// returned by then abandons the connection: the call fails with a timeout,
// the request drops the connection, the next one dials a new one, and the
// connection is closed on a goroutine of its own. The connection is counted
// in Client.abandonedConns until its goroutines have left the application's
// code.
type appConn struct {
	conn net.Conn
	mc   *Client

	mu sync.Mutex
	// r, w and ctl are the lanes of Read, Write and the other methods.
	r, w, ctl appLane
	// closed: Close was called, or the connection was abandoned; every
	// method fails at once.
	closed bool
	// abandoned: a method outlived its bound, or the connection was closed
	// while one ran; running counts the goroutines of the connection in the
	// application's code.
	abandoned bool
	running   int
	// live: the connection is counted in Client.liveConns, from its dial
	// until it is abandoned, or closed: once its Close has returned, or once
	// none of its goroutines is left.
	live bool
}

// appLane is a goroutine of an appConn and what its callers share.
type appLane struct {
	// serial makes the calls of the lane one after the other.
	serial sync.Mutex
	// op hands a call to the lane's goroutine, res its result back (one
	// place: the goroutine never waits for the caller).
	op  chan appOp
	res chan appResult
	// deadline is the last one set for the lane (Read and Write); wake tells
	// the caller waiting for a call that it changed, or that the connection
	// was closed.
	deadline time.Time
	wake     chan struct{}
	busy     bool
	timer    *time.Timer
}

// newAppConn wraps conn, which dialApp counted in liveConns (see
// reserveDialerConn).
func newAppConn(conn net.Conn, mc *Client) *appConn {
	return &appConn{conn: conn, mc: mc, live: true}
}

// leaveLocked takes the connection out of liveConns once it is closed with
// none of its goroutines left. c.mu is held.
func (c *appConn) leaveLocked() {
	if c.live && c.closed && c.running == 0 {
		c.live = false
		c.mc.liveConns.Add(-1)
	}
}

func (c *appConn) Read(b []byte) (int, error) {
	r := c.do(&c.r, appOp{kind: opRead, b: b})
	return r.n, r.err
}

func (c *appConn) Write(b []byte) (int, error) {
	r := c.do(&c.w, appOp{kind: opWrite, b: b})
	return r.n, r.err
}

func (c *appConn) LocalAddr() net.Addr {
	return c.do(&c.ctl, appOp{kind: opLocalAddr}).addr
}

func (c *appConn) RemoteAddr() net.Addr {
	return c.do(&c.ctl, appOp{kind: opRemoteAddr}).addr
}

// SetDeadline and the two others record t as the bound of the lanes they set
// and wake a call waiting in them before they call the connection's own
// method: the bound holds even if that method does not return.
func (c *appConn) SetDeadline(t time.Time) error {
	c.setDeadline(t, true, true)
	return c.do(&c.ctl, appOp{kind: opSetDeadline, t: t}).err
}

func (c *appConn) SetReadDeadline(t time.Time) error {
	c.setDeadline(t, true, false)
	return c.do(&c.ctl, appOp{kind: opSetReadDeadline, t: t}).err
}

func (c *appConn) SetWriteDeadline(t time.Time) error {
	c.setDeadline(t, false, true)
	return c.do(&c.ctl, appOp{kind: opSetWriteDeadline, t: t}).err
}

func (c *appConn) setDeadline(t time.Time, read, write bool) {
	c.mu.Lock()
	if read {
		c.r.deadline = t
		c.r.notify()
	}
	if write {
		c.w.deadline = t
		c.w.notify()
	}
	c.mu.Unlock()
}

// notify wakes the call waiting in l, if there is one. c.mu is held.
func (l *appLane) notify() {
	// Only notify sends on l.wake, with c.mu held: a send when it is empty
	// does not block, and one wake pending is enough.
	if l.busy && len(l.wake) == 0 {
		l.wake <- struct{}{}
	}
}

// do hands op to the lane's goroutine and waits for its result within its
// bound: for Read and Write the lane's deadline, which SetDeadline may move
// meanwhile, for the others Config.Timeout from now; plus dialerConnGrace.
func (c *appConn) do(l *appLane, op appOp) appResult {
	ctl := l == &c.ctl
	if !ctl {
		l.serial.Lock()
		defer l.serial.Unlock()
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return appResult{err: errDialerConnClosed}
	}
	if ctl && l.busy {
		// The other methods may be called at the same time (the interrupt
		// of a request sets a deadline while the request sets its own): the
		// call runs on a goroutine of its own rather than wait for the lane.
		return c.oneShotLocked(op)
	}
	if l.op == nil {
		l.op, l.res = make(chan appOp), make(chan appResult, 1)
		l.wake = make(chan struct{}, 1)
		l.timer = time.NewTimer(time.Hour)
		l.timer.Stop()
		c.running++
		go c.work(l)
	}
	l.busy = true
	deadline := l.deadline
	if ctl {
		deadline = time.Now().Add(c.mc.conf.Timeout)
	}
	// The lane's goroutine waits for a call: the one before returned, or the
	// connection would be closed.
	l.op <- op
	c.mu.Unlock()

	for {
		var expired <-chan time.Time
		if !deadline.IsZero() {
			// A deadline already past (the interrupt of a cancelled
			// request) gives the connection the grace from now.
			l.timer.Reset(max(time.Until(deadline), 0) + dialerConnGrace)
			expired = l.timer.C
		}
		var err error
		select {
		case r := <-l.res:
			l.timer.Stop()
			c.mu.Lock()
			l.busy = false
			c.mu.Unlock()
			return r
		case <-l.wake:
			l.timer.Stop()
			c.mu.Lock()
			if !ctl {
				deadline = l.deadline
			}
			if c.closed {
				err = errDialerConnClosed
				if op.kind == opWrite {
					err = errWriteClosed
				}
			}
		case <-expired:
			c.mu.Lock()
			c.abandonLocked(true)
			err = &abandonedIOError{name: appOpNames[op.kind], write: op.kind == opWrite}
		}
		if err != nil {
			l.busy = false
			c.mu.Unlock()
			return appResult{err: err}
		}
		c.mu.Unlock()
	}
}

// oneShotLocked runs op on a goroutine of its own and waits for it within
// Config.Timeout plus dialerConnGrace, abandoning the connection when it has
// not returned by then. c.mu is held, and released.
func (c *appConn) oneShotLocked(op appOp) appResult {
	done := make(chan appResult, 1)
	c.running++
	c.mu.Unlock()
	go func() {
		defer c.ended()
		r := appResult{err: exitedError(op.kind)}
		defer func() { done <- r }()
		r = c.run(op)
	}()
	t := time.NewTimer(c.mc.conf.Timeout + dialerConnGrace)
	defer t.Stop()
	select {
	case r := <-done:
		return r
	case <-t.C:
		c.mu.Lock()
		c.abandonLocked(true)
		c.mu.Unlock()
		return appResult{err: &abandonedIOError{name: appOpNames[op.kind]}}
	}
}

// work is the goroutine of a lane: it runs the calls it is handed until the
// connection is closed. A call that ends the goroutine (runtime.Goexit) fails
// with an error that says so, and the next call of the lane starts a new
// goroutine.
func (c *appConn) work(l *appLane) {
	// A request made from the connection's code on this goroutine waits for
	// the request that waits for it, within its own bounds: that request
	// abandons the connection at its deadline plus dialerConnGrace.
	op := appOp{}
	returned := false
	defer func() {
		c.mu.Lock()
		if !returned && !c.abandoned {
			l.res <- appResult{err: exitedError(op.kind)}
			if l.op != nil {
				close(l.op)
				l.op = nil
			}
		}
		c.mu.Unlock()
		c.ended()
	}()
	for op = range l.op {
		r := c.run(op)
		c.mu.Lock()
		if !c.abandoned {
			l.res <- r
		}
		c.mu.Unlock()
	}
	returned = true
}

// run calls the connection's method op names, through callTransport.
func (c *appConn) run(op appOp) (r appResult) {
	r.err = c.mc.callTransport(appOpNames[op.kind], func() (err error) {
		switch op.kind {
		case opRead:
			r.n, err = c.conn.Read(op.b)
		case opWrite:
			r.n, err = c.conn.Write(op.b)
		case opSetDeadline:
			err = c.conn.SetDeadline(op.t)
		case opSetReadDeadline:
			err = c.conn.SetReadDeadline(op.t)
		case opSetWriteDeadline:
			err = c.conn.SetWriteDeadline(op.t)
		case opLocalAddr:
			r.addr = c.conn.LocalAddr()
		case opRemoteAddr:
			r.addr = c.conn.RemoteAddr()
		default:
			err = c.conn.Close()
		}
		// The methods of the error are the application's code too: they
		// run here, not under the request's turn or slot (see apperr).
		return apperr.Classify(err)
	})
	return r
}

// ended is called by each goroutine of the connection as it ends: once the
// last of an abandoned connection has, it is no longer counted.
func (c *appConn) ended() {
	c.mu.Lock()
	c.running--
	last := c.abandoned && c.running == 0
	c.leaveLocked()
	c.mu.Unlock()
	if last {
		c.mc.abandonedConns.Add(-1)
	}
}

// closeLocked marks the connection closed and ends its lanes' goroutines
// once their call returns; a call waiting stops waiting.
func (c *appConn) closeLocked() {
	c.closed = true
	for _, l := range []*appLane{&c.r, &c.w, &c.ctl} {
		if l.op != nil {
			close(l.op)
			l.op = nil
		}
		l.notify()
	}
	c.leaveLocked()
}

// abandonLocked abandons the connection: every method fails at once, the
// calls waiting stop waiting, and the connection is counted in
// Client.abandonedConns until its goroutines have left the application's
// code. With closeIt, and unless Close was called, the connection's Close
// runs on a goroutine of its own.
func (c *appConn) abandonLocked(closeIt bool) {
	first := !c.abandoned
	c.abandoned = true
	if closeIt && !c.closed {
		c.startClose()
	}
	// A connection none of whose goroutines still runs is not counted: no
	// ended call would take it back. Counted as abandoned before it leaves
	// liveConns, so that their sum never drops while a dial checks it.
	if first && c.running > 0 {
		c.mc.abandonedConns.Add(1)
		c.mc.abandonedConnsTotal.Add(1)
		if c.live {
			c.live = false
			c.mc.liveConns.Add(-1)
		}
	}
	c.closeLocked()
}

// startClose calls the connection's Close on a goroutine of its own; the
// channel it returns receives Close's error. c.mu is held.
func (c *appConn) startClose() <-chan error {
	done := make(chan error, 1)
	c.running++
	go func() {
		err := exitedError(opClose)
		defer func() { done <- err }()
		// Ended before done is signalled: the Close that waits for done
		// returns with this goroutine no longer counted.
		defer c.ended()
		err = c.run(appOp{kind: opClose}).err
	}()
	return done
}

// Close closes the connection, once, and waits for the connection's Close
// within Config.Timeout plus dialerConnGrace; a call still running is
// abandoned, and its caller stops waiting at once.
func (c *appConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	if c.r.busy || c.w.busy || c.ctl.busy {
		c.abandonLocked(false)
	}
	done := c.startClose()
	c.closeLocked()
	c.mu.Unlock()
	t := time.NewTimer(c.mc.conf.Timeout + dialerConnGrace)
	defer t.Stop()
	select {
	case err := <-done:
		// The connection's Close has returned and no method was running:
		// none of the application's code runs for it any more, whether or
		// not its idle lanes have ended yet. It leaves liveConns now, so that
		// a dial made as soon as Close returns is not refused for it.
		c.mu.Lock()
		if c.live {
			c.live = false
			c.mc.liveConns.Add(-1)
		}
		c.mu.Unlock()
		return err
	case <-t.C:
		c.mu.Lock()
		c.abandonLocked(false)
		c.mu.Unlock()
		return &abandonedIOError{name: appOpNames[opClose]}
	}
}

// exitedError is the error of a method of the connection that ended its
// goroutine with runtime.Goexit.
func exitedError(kind appOpKind) error {
	return fmt.Errorf("modbus: %s ended its goroutine: %w", appOpNames[kind], ErrCallbackExited)
}

// errAbandonedConns is the error of a dial the client does not make because
// too many of its Config.Dialer connections were abandoned with a method
// still running.
func (mc *Client) errAbandonedConns(n int64) error {
	return fmt.Errorf("modbus: %d Config.Dialer connections were abandoned with a method still running: no new connection is dialled until one returns: %w",
		n, ErrRequestTimedOut)
}

// reserveDialerConn counts a Config.Dialer connection about to be dialled in
// liveConns, unless the connections in use and the abandoned ones would then
// be more than abandonedConnLimit: abandoning a connection moves it from one
// count to the other, so the abandoned ones never exceed the limit. It
// returns the number of abandoned connections when it refuses.
func (mc *Client) reserveDialerConn() (abandoned int64, ok bool) {
	limit := mc.abandonedConnLimit()
	for {
		live, n := mc.liveConns.Load(), mc.abandonedConns.Load()
		if live+n+1 > limit {
			return n, false
		}
		if mc.liveConns.CompareAndSwap(live, live+1) {
			return 0, true
		}
	}
}

// abandonedConnLimit is how many Config.Dialer connections the client keeps,
// in use or abandoned: one more than it holds at once, so that the
// connection after an abandoned one is dialled.
func (mc *Client) abandonedConnLimit() int64 {
	return int64(max(1, mc.conf.MaxConns)) + 1
}
