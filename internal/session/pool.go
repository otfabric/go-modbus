// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/otfabric/go-modbus/internal/goid"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// Pool manages a bounded pool of transport connections. It is generic over
// request/response types so that higher layers can adapt it to their own
// transport interfaces.
//
// A caller takes one of maxConns slots before it gets a connection (an idle one,
// or a freshly dialled one when none is idle) and gives the slot back when the
// connection is released or discarded, or when the dial fails. A caller waiting
// for a slot is therefore woken by any of these, not only by a connection being
// returned in good health. Connections are dialled only by slot holders and only
// when none is idle, so there are never more than maxConns of them.
type Pool[Req any, Res any] struct {
	mu     sync.Mutex
	closed bool
	// done is closed by CloseAll to wake callers waiting for a slot.
	done chan struct{}
	// slots holds one token per caller that may still be given a connection.
	slots chan struct{}
	// idle holds the healthy connections not in use, oldest first.
	idle []idleConn[Req, Res]
	// inUse holds the connections handed out by acquire, so that CloseAll can
	// close them and interrupt the requests running on them.
	inUse    map[Transport[Req, Res]]*connUse
	maxConns int
	dial     func(ctx context.Context) (Transport[Req, Res], error)
	// observe is told what happens to the pool's connections.
	observe observer
	// gate is the client's (see Gate); nil for a pool of its own. track: a
	// request registers its goroutine with gate while it holds a slot (see
	// Config.AppTransport).
	gate  *Gate
	track bool
	// dialBound bounds how long a caller waits for a dial (see boundedDial),
	// besides its context; zero: no bound of its own.
	dialBound time.Duration
	// stop, when closed, fails the callers waiting for a slot: the engine's
	// Close drains (see Engine.Drain). Nil for a pool of its own.
	stop <-chan struct{}
}

// idleConn is an idle connection of the pool.
type idleConn[Req any, Res any] struct {
	t    Transport[Req, Res]
	meta connMeta
}

// connUse is a connection of the pool in use. shut is set by CloseAll, which
// reports the connection closed: its owner's release or discard reports
// nothing more.
type connUse struct {
	meta connMeta
	shut bool
}

// errPoolClosed is what the pool returns once CloseAll has run: the client that
// owned it is no longer open.
var errPoolClosed = protocol.ErrClientNotOpen

// NewPool creates a pool and pre-warms minConns connections, dialled with ctx.
// maxConns must be ≥ 1. minConns is clamped to [0, maxConns].
func NewPool[Req any, Res any](ctx context.Context, minConns, maxConns int, dial func(ctx context.Context) (Transport[Req, Res], error)) (*Pool[Req, Res], error) {
	return newPool(ctx, minConns, maxConns, dial, nil)
}

// newPool is NewPool that reports what happens to the pool's connections to
// observe: the dials (pre-warm ones with OriginOpen, those of acquire with
// OriginOnDemand), the discards and the closes.
func newPool[Req any, Res any](ctx context.Context, minConns, maxConns int, dial func(ctx context.Context) (Transport[Req, Res], error), observe observer) (*Pool[Req, Res], error) {
	return newBoundedPool(ctx, minConns, maxConns, dial, observe, nil, 0)
}

// newBoundedPool is newPool for an engine: the pool shares the client's gate,
// and each pre-warm dial is waited for at most dialBound (see boundedDial). A
// pre-warm dial that has not returned by then fails the pool; the connection
// it brings later is closed and reported closed.
func newBoundedPool[Req any, Res any](ctx context.Context, minConns, maxConns int, dial func(ctx context.Context) (Transport[Req, Res], error), observe observer, gate *Gate, dialBound time.Duration) (*Pool[Req, Res], error) {
	if maxConns <= 0 {
		maxConns = 1
	}
	if minConns < 0 {
		minConns = 0
	}
	if minConns > maxConns {
		minConns = maxConns
	}

	p := &Pool[Req, Res]{
		done:      make(chan struct{}),
		slots:     make(chan struct{}, maxConns),
		inUse:     make(map[Transport[Req, Res]]*connUse),
		maxConns:  maxConns,
		dial:      dial,
		observe:   observe,
		gate:      gate,
		dialBound: dialBound,
	}
	for i := 0; i < maxConns; i++ {
		p.slots <- struct{}{}
	}

	// pre-warm MinConns connections
	for i := 0; i < minConns; i++ {
		r, err := boundedDial(ctx, gate, dialBound, nil, dial, observe, OriginOpen, true, func(r dialOutcome[Req, Res]) {
			closeOrphan(r, observe, true)
		})
		t, meta := r.t, r.meta
		if err == nil && t == nil {
			err = protocol.ErrClientNotOpen
		}
		if err != nil {
			// close what we already opened and propagate the error
			for _, c := range p.idle {
				_ = c.t.Close()
				observe.discarded(ctx, c.meta, true, DiscardOpenFailed, err)
			}
			return nil, err
		}
		p.idle = append(p.idle, idleConn[Req, Res]{t: t, meta: meta})
	}

	return p, nil
}

// acquire obtains a transport from the pool.
// If the pool is closed, returns errPoolClosed.
// It waits for a slot (until the pool is closed or ctx is done), then returns
// an idle connection if there is one and dials a new one otherwise.
func (p *Pool[Req, Res]) acquire(ctx context.Context) (Transport[Req, Res], error) {
	t, _, err := p.acquireConn(ctx)
	return t, err
}

// acquireConn is acquire that also returns the connection's identifier.
func (p *Pool[Req, Res]) acquireConn(ctx context.Context) (Transport[Req, Res], uint64, error) {
	t, id, unhold, err := p.acquireHeld(ctx)
	if err == nil {
		unhold()
	}
	return t, id, err
}

// acquireHeld is acquireConn for a request of the engine. A caller that runs
// the client's transport code for a request (see Gate) gets
// ErrReentrantRequest rather than wait for a slot. With track set, the caller's
// goroutine is registered with the gate from the moment it has a slot (the
// dial runs the application's code) until it calls unhold, once it has
// released or discarded the connection.
func (p *Pool[Req, Res]) acquireHeld(ctx context.Context) (t Transport[Req, Res], id uint64, unhold func(), err error) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil, 0, nil, errPoolClosed
	}

	select {
	case <-p.slots:
	default:
		if p.gate.reentrant() {
			return nil, 0, nil, protocol.ErrReentrantRequest
		}
		// The pool is at capacity: wait for a slot, the pool's close, the
		// start of the engine's Close, or the end of ctx. A slot is held by
		// a request for at most its exchange, which the transport bounds,
		// or by a dial for at most dialBound: a dial no request waits for
		// any more gives its slot back (see acquireHeld below).
		select {
		case <-p.slots:
		case <-p.done:
			return nil, 0, nil, errPoolClosed
		case <-p.stop:
			return nil, 0, nil, errPoolClosed
		case <-ctx.Done():
			return nil, 0, nil, ctx.Err()
		}
	}

	unhold = nop
	if p.track {
		gid := goid.ID()
		p.gate.hold(gid)
		unhold = func() { p.gate.release(gid) }
	}
	fail := func(err error) (Transport[Req, Res], uint64, func(), error) {
		unhold()
		p.slots <- struct{}{}
		return nil, 0, nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return fail(errPoolClosed)
	}
	if len(p.idle) > 0 {
		c := p.idle[0]
		p.idle = p.idle[1:]
		p.inUse[c.t] = &connUse{meta: c.meta}
		p.mu.Unlock()
		return c.t, c.meta.id, unhold, nil
	}
	p.mu.Unlock()

	// The slot is held while dialling, so the pool never exceeds maxConns.
	// The dial runs on a goroutine of its own, waited for at most dialBound:
	// one this request stops waiting for gives the slot back at once, so that
	// no other request waits for it, and the connection it may bring later
	// is closed (closeOrphan). The client bounds how many such dials run at
	// once (its Dialer's connections are counted from the dial on).
	// The request stops waiting once Close begins (p.stop), as it does for a
	// slot: it has sent nothing yet.
	var stop <-chan struct{} = p.done
	if p.stop != nil {
		stop = p.stop
	}
	r, err := boundedDial(ctx, p.gate, p.dialBound, stop, p.dial, p.observe, OriginOnDemand, true, p.closeOrphan)
	if err != nil {
		return fail(err)
	}
	t, meta := r.t, r.meta
	if t == nil {
		// A dial function that reports success without a transport.
		return fail(protocol.ErrClientNotOpen)
	}

	p.mu.Lock()
	if p.closed {
		// CloseAll ran while we were dialling: nobody else will close this one.
		p.mu.Unlock()
		_ = t.Close()
		p.observe.closed(ctx, meta, true)
		return fail(errPoolClosed)
	}
	p.inUse[t] = &connUse{meta: meta}
	p.mu.Unlock()
	return t, meta.id, unhold, nil
}

// closeOrphan closes what a dial no request waits for any more brought, on
// the dial's goroutine: its slot was given back when the request stopped
// waiting.
func (p *Pool[Req, Res]) closeOrphan(r dialOutcome[Req, Res]) {
	closeOrphan(r, p.observe, true)
}

// closeOrphan closes the connection a dial nothing waits for any more
// brought, if any, and reports it closed.
func closeOrphan[Req, Res any](r dialOutcome[Req, Res], o observer, pooled bool) {
	if r.err != nil || r.t == nil {
		return
	}
	_ = r.t.Close()
	o.closed(context.Background(), r.meta, pooled)
}

// nop is the unhold of acquireHeld without track: a function literal there
// would be allocated on every request, the method being generic.
func nop() {}

// release returns a healthy transport to the idle pool, or closes it if the pool
// is closed or the transport was not handed out by acquire.
func (p *Pool[Req, Res]) release(t Transport[Req, Res]) {
	// The closed check and the hand-back happen under one lock: a connection can
	// never be queued after CloseAll has drained the idle list.
	p.mu.Lock()
	use, owned := p.inUse[t]
	delete(p.inUse, t)
	keep := owned && !p.closed
	if keep {
		p.idle = append(p.idle, idleConn[Req, Res]{t: t, meta: use.meta})
	}
	p.mu.Unlock()
	if !keep {
		// Not handed out by acquire, or handed out and then shut by CloseAll,
		// which closes the pool and marks every connection in use under one
		// lock, and reports them: there is nothing left to report.
		_ = t.Close()
	}
	if owned {
		p.slots <- struct{}{}
	}
}

// discard closes an unhealthy transport and frees its slot so that a
// replacement can be dialled, by this caller's next acquire or by a waiter.
func (p *Pool[Req, Res]) discard(t Transport[Req, Res]) {
	p.discardFor(context.Background(), t, DiscardTransportError, nil)
}

// discardFor is discard that reports the connection discarded for reason and
// err, unless CloseAll already reported it closed, through the Recorder of
// ctx when it carries one.
func (p *Pool[Req, Res]) discardFor(ctx context.Context, t Transport[Req, Res], reason DiscardReason, err error) {
	p.mu.Lock()
	use, owned := p.inUse[t]
	delete(p.inUse, t)
	p.mu.Unlock()
	_ = t.Close()
	if owned && !use.shut {
		p.observe.discarded(ctx, use.meta, true, reason, err)
	}
	// A transport that was not handed out by acquire holds no slot.
	if owned {
		p.slots <- struct{}{}
	}
}

// total returns the number of connections the pool currently holds.
func (p *Pool[Req, Res]) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.idle) + len(p.inUse)
}

// Execute acquires a transport, runs the request, and releases or discards it.
func (p *Pool[Req, Res]) Execute(ctx context.Context, req Req) (Res, error) {
	t, err := p.acquire(ctx)
	if err != nil {
		var zero Res
		return zero, err
	}

	res, err := t.ExecuteRequest(ctx, req)
	if err != nil {
		p.discardFor(ctx, t, DiscardTransportError, err)
		return res, err
	}

	p.release(t)

	return res, nil
}

// CloseAll marks the pool closed, wakes goroutines blocked in acquire(), and
// closes every connection: the idle ones, and the ones in use, which makes the
// requests running on them fail at once. Their owners still release or discard
// them afterwards; closing a transport twice is harmless.
func (p *Pool[Req, Res]) CloseAll() error {
	closed, err := p.closeAll()
	for _, m := range closed {
		p.observe.closed(context.Background(), m, true)
	}
	return err
}

// closeAll is CloseAll that returns the connections it closed instead of
// reporting them, for a caller that reports them once it has finished closing.
func (p *Pool[Req, Res]) closeAll() ([]connMeta, error) {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.done)
	}
	conns := p.idle
	p.idle = nil
	var busy []Transport[Req, Res]
	var busyMeta []connMeta
	for t, use := range p.inUse {
		if use.shut {
			// A second CloseAll: already closed and reported.
			continue
		}
		use.shut = true
		busy = append(busy, t)
		busyMeta = append(busyMeta, use.meta)
	}
	p.mu.Unlock()

	var errs []error
	closed := make([]connMeta, 0, len(conns)+len(busy))
	for _, c := range conns {
		if err := c.t.Close(); err != nil {
			errs = append(errs, err)
		}
		closed = append(closed, c.meta)
	}
	for i, t := range busy {
		// Errors of connections that are being torn down under a running request
		// are not interesting to the caller of Close.
		_ = t.Close()
		closed = append(closed, busyMeta[i])
	}

	return closed, errors.Join(errs...)
}
