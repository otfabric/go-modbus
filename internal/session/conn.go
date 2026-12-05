// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-modbus/internal/apperr"
	"github.com/otfabric/go-modbus/internal/connid"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/lane"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// ConnEventKind is what happened to a connection, as reported in a ConnEvent.
type ConnEventKind uint8

const (
	// ConnDialed is a dial that ended, with or without a connection.
	ConnDialed ConnEventKind = iota + 1
	// ConnDiscarded is a connection closed because of a failure.
	ConnDiscarded
	// ConnClosed is a connection closed by the shutdown of its engine or pool.
	ConnClosed
)

// ConnOrigin says why a connection was dialled.
type ConnOrigin uint8

const (
	// OriginOpen is a dial made by Engine.Open or NewPool: the single
	// connection, or one of the pool's MinConns.
	OriginOpen ConnOrigin = iota + 1
	// OriginOnDemand is a pool dial made by a request that found no idle
	// connection.
	OriginOnDemand
	// OriginRedial is a dial of the single connection made by a request that
	// found the engine without one.
	OriginRedial
)

// DiscardReason says why a connection was discarded.
type DiscardReason uint8

const (
	// DiscardTransportError is a connection whose exchange failed.
	DiscardTransportError DiscardReason = iota + 1
	// DiscardSuspectResponse is a connection that returned a response
	// Config.Suspect flagged.
	DiscardSuspectResponse
	// DiscardRetry is the single connection, dropped before a retry.
	DiscardRetry
	// DiscardOpenFailed is a pool connection closed because a later
	// pre-warm dial of the same NewPool failed.
	DiscardOpenFailed
)

// ConnEvent reports what happened to one connection. It is passed to
// Config.Connections on a goroutine of the reporter's own (see reporter),
// outside every lock of the engine and the pool, and outside the engine's
// turn and the pool's slots.
type ConnEvent struct {
	Kind ConnEventKind
	// ID is the connection's identifier (internal/connid), allocated before
	// it was dialled: a failed dial has one too.
	ID uint64
	// Pooled is true for a connection of the pool.
	Pooled bool
	// Origin is set for ConnDialed.
	Origin ConnOrigin
	// Reason is set for ConnDiscarded.
	Reason DiscardReason
	// Duration is how long the dial took (ConnDialed).
	Duration time.Duration
	// Age is the time since the connection was dialled (ConnDiscarded,
	// ConnClosed).
	Age time.Duration
	// Err is the error of the dial (ConnDialed), or the one the connection
	// was discarded for (ConnDiscarded; may be nil).
	Err error
}

// connMeta is what the engine and the pool keep about a connection.
type connMeta struct {
	id     uint64
	dialed time.Time
}

// observer reports to Config.Connections; a nil observer reports nothing.
type observer = *Reporter

// Reporter delivers the events of Config.Connections in the order they
// happened, across the goroutines that cause them, on a goroutine of its own
// (a lane): the goroutines that cause them (a request, Open, Close, a
// re-dial) only queue them, and never deliver another's. So the events of one
// connection (dialled, then discarded or closed) never overtake each other,
// and an observer that blocks holds that goroutine and nothing else: no
// request, no Close. At most deferred.Limit events wait; the others are
// dropped and counted. Since v1.31.0: up to v1.30.0 the request that
// caused an event delivered the queue once it had let its connection go, the
// events of other requests included.
//
// A client makes one Reporter and gives it to the engine of every Open
// (Config.Reporter), so that one goroutine delivers across Open and Close,
// one event at a time (since v1.32.0: up to v1.31.0 each engine had its
// own).
type Reporter struct {
	fn   func(ConnEvent)
	lane *lane.Lane
}

// NewReporter returns a Reporter that reports to fn on l, nil when fn is
// nil.
func NewReporter(fn func(ConnEvent), l *lane.Lane) *Reporter {
	if fn == nil {
		return nil
	}
	return &Reporter{fn: fn, lane: l}
}

// Lane returns the lane of r, nil for a nil r.
func (r *Reporter) Lane() *lane.Lane {
	if r == nil {
		return nil
	}
	return r.lane
}

// newObserver returns an observer that reports to fn on a lane of its own,
// counting what it drops in dropped, nil when fn is nil.
func newObserver(fn func(ConnEvent), dropped *atomic.Uint64, onDrop func(n int)) observer {
	if fn == nil {
		return nil
	}
	return NewReporter(fn, lane.New(deferred.Limit, dropped, onDrop))
}

func (o observer) report(_ context.Context, ev ConnEvent) {
	if o == nil {
		return
	}
	o.lane.Do(func() {
		// The request that caused the event has let its connection go,
		// or will without waiting for this goroutine.
		apperr.Open(ev.Err)
		o.fn(ev)
	})
}

// busy reports whether events wait or are being delivered.
func (o observer) busy() bool { return o != nil && o.lane.Busy() }

func (o observer) discarded(ctx context.Context, m connMeta, pooled bool, reason DiscardReason, err error) {
	o.report(ctx, ConnEvent{Kind: ConnDiscarded, ID: m.id, Pooled: pooled, Reason: reason, Age: time.Since(m.dialed), Err: err})
}

func (o observer) closed(ctx context.Context, m connMeta, pooled bool) {
	o.report(ctx, ConnEvent{Kind: ConnClosed, ID: m.id, Pooled: pooled, Age: time.Since(m.dialed)})
}

// dialConn allocates an identifier, dials with ctx carrying it (connid.With)
// and reports the dial to o. A dial that reports success without a transport
// is reported with ErrClientNotOpen; the caller decides what it means.
func dialConn[Req, Res any](ctx context.Context, dial func(context.Context) (Transport[Req, Res], error), o observer, origin ConnOrigin, pooled bool) (Transport[Req, Res], connMeta, error) {
	m := connMeta{id: connid.Next()}
	start := time.Now()
	t, err := dial(connid.With(ctx, m.id))
	m.dialed = time.Now()
	// A dial runs on a goroutine that holds no turn and no slot: what its
	// connection's code returned may unwrap to the application's errors.
	apperr.Open(err)
	if o != nil {
		reported := err
		if err == nil && t == nil {
			reported = protocol.ErrClientNotOpen
		}
		o.report(ctx, ConnEvent{Kind: ConnDialed, ID: m.id, Pooled: pooled, Origin: origin, Duration: m.dialed.Sub(start), Err: reported})
	}
	return t, m, err
}
