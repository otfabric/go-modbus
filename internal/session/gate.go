// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"sync"
	"sync/atomic"
)

// Gate is what the engines of one client share, across Close and Open:
//
//   - the re-dial of the single connection, of which at most one runs at a
//     time. A re-dial runs the application's code (a Dialer, its connection,
//     TLS callbacks) on a goroutine of its own, and the request that needs it
//     waits for it only within its context and Config.DialBound (see
//     Engine.transport). One that does not return stays the client's one
//     re-dial until it does: the requests that follow wait for it within
//     their own bounds instead of starting another, also those of an engine
//     a later Open made.
//   - the count of the dials no caller waits for any more (Abandoned,
//     AbandonedTotal).
//   - the mark of the contexts it hands to the client's dials (mark), so
//     that a request made with one fails with ErrReentrantRequest instead of
//     waiting for the dial its caller is. A request made from the client's
//     transport code with another context is not recognised (since v1.32.0:
//     the library does not identify goroutines): it waits within its own
//     bounds, and the request it would wait for gives its connection, or its
//     dial, up within the library's (DialBound, the connection's deadline).
type Gate struct {
	mu sync.Mutex
	// cur is the re-dial that is running, nil if none.
	cur *redial
	// orphans counts the dials of boundedDial that no caller waits for any
	// more and that have not returned yet.
	orphans atomic.Int32
	// abandonedTotal counts the dials that a caller stopped waiting for
	// before they returned: those of boundedDial, and each re-dial once.
	abandonedTotal atomic.Uint64
}

func (g *Gate) orphanStarted() {
	if g != nil {
		g.orphans.Add(1)
		g.abandonedTotal.Add(1)
	}
}

func (g *Gate) orphanEnded() {
	if g != nil {
		g.orphans.Add(-1)
	}
}

// NewGate returns a Gate for the engines of one client.
func NewGate() *Gate { return &Gate{} }

// redial is one re-dial of the single connection. err and noConn are set
// before done is closed.
type redial struct {
	done chan struct{}
	// err is the error of the dial; noConn reports a dial that returned
	// neither a connection nor an error.
	err    error
	noConn bool
	// waiting counts the requests waiting for it.
	waiting atomic.Int32
	// abandoned is set the first time no request waits for it while it runs
	// (counted in Gate.abandonedTotal once).
	abandoned atomic.Bool
}

// stopWaiting is called by a request that stops waiting for d before it
// ended: when it was the last, d is abandoned, and counted the first time.
func (g *Gate) stopWaiting(d *redial) {
	if d.waiting.Add(-1) > 0 {
		return
	}
	select {
	case <-d.done:
		return
	default:
	}
	if d.abandoned.CompareAndSwap(false, true) {
		g.abandonedTotal.Add(1)
	}
}

// startRedial returns the re-dial that is running, or a new one, which the
// caller starts (own).
func (g *Gate) startRedial() (d *redial, own bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cur != nil {
		return g.cur, false
	}
	g.cur = &redial{done: make(chan struct{})}
	return g.cur, true
}

// endRedial records the outcome of d and ends it.
func (g *Gate) endRedial(d *redial, err error, noConn bool) {
	d.err, d.noConn = err, noConn
	g.mu.Lock()
	g.cur = nil
	g.mu.Unlock()
	close(d.done)
}

// Abandoned returns the number of dials running that nothing waits for: a
// re-dial of the single connection whose requests stopped waiting, and the
// dials of Open or of a pool connection (see boundedDial) that have not
// returned yet.
func (g *Gate) Abandoned() int {
	if g == nil {
		return 0
	}
	n := int(g.orphans.Load())
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cur != nil && g.cur.waiting.Load() == 0 {
		n++
	}
	return n
}

// AbandonedTotal returns how many dials a caller stopped waiting for before
// they returned, since NewGate: a re-dial counts once, however often its
// requests stop waiting for it.
func (g *Gate) AbandonedTotal() uint64 {
	if g == nil {
		return 0
	}
	return g.abandonedTotal.Load()
}

type markKey struct{}

// mark returns ctx marked as the context of a dial of g's client: a request
// made with it, or a context derived from it, is reentrant.
func (g *Gate) mark(ctx context.Context) context.Context {
	return context.WithValue(ctx, markKey{}, g)
}

// marked reports whether ctx is one mark returned for g.
func (g *Gate) marked(ctx context.Context) bool {
	v, _ := ctx.Value(markKey{}).(*Gate)
	return v != nil && v == g
}
