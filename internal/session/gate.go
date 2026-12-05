// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-modbus/internal/goid"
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
//   - the goroutines that run the client's transport code for a request (the
//     re-dial's, and the request's own while it holds the turn or a slot of a
//     client whose connections are the application's), so that a request
//     such code makes on the same client fails with ErrReentrantRequest
//     instead of waiting for the turn or slot its caller holds.
type Gate struct {
	mu sync.Mutex
	// cur is the re-dial that is running, nil if none.
	cur *redial
	// holders counts, by goroutine id, the registrations of hold.
	holders map[uint64]int
	// held is the number of registrations in holders, read without mu to
	// skip the goroutine id when there are none.
	held atomic.Int32
	// orphans counts the dials of boundedDial that no caller waits for any
	// more and that have not returned yet.
	orphans atomic.Int32
}

func (g *Gate) orphanStarted() {
	if g != nil {
		g.orphans.Add(1)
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
	// gid is the id of the goroutine that dials, set when it starts.
	gid atomic.Uint64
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

// Abandoned reports whether a dial is running that nothing waits for: a
// re-dial of the single connection whose request stopped waiting, or a dial
// of Open or of a pool connection (see boundedDial), that has not returned
// yet.
func (g *Gate) Abandoned() bool {
	if g == nil {
		return false
	}
	if g.orphans.Load() > 0 {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cur != nil && g.cur.waiting.Load() == 0
}

// hold registers the goroutine id as one that runs the client's transport
// code for a request; release undoes it.
func (g *Gate) hold(id uint64) {
	g.mu.Lock()
	if g.holders == nil {
		g.holders = make(map[uint64]int)
	}
	g.holders[id]++
	g.mu.Unlock()
	g.held.Add(1)
}

func (g *Gate) release(id uint64) {
	g.held.Add(-1)
	g.mu.Lock()
	if g.holders[id]--; g.holders[id] <= 0 {
		delete(g.holders, id)
	}
	g.mu.Unlock()
}

// HoldGoroutine registers the calling goroutine as one that runs only the
// client's transport code (the goroutines of a Config.Dialer connection), so
// that a request made on it fails with ErrReentrantRequest; the function it
// returns undoes it. A nil g registers nothing.
func (g *Gate) HoldGoroutine() (release func()) {
	if g == nil {
		return func() {}
	}
	id := goid.ID()
	g.hold(id)
	return func() { g.release(id) }
}

// reentrant reports whether the calling goroutine is one hold registered:
// a request it makes would wait for itself.
func (g *Gate) reentrant() bool {
	if g == nil || g.held.Load() == 0 {
		return false
	}
	id := goid.ID()
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holders[id] > 0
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
