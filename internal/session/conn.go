// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"sync"
	"time"

	"github.com/otfabric/go-modbus/internal/connid"
	"github.com/otfabric/go-modbus/internal/deferred"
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
// Config.Connections, outside every lock of the engine and the pool, and
// outside the engine's turn and the pool's slots: an event of a request is
// recorded in the request's deferred.Recorder and delivered once the request
// has released them.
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
type observer = *reporter

// reporter delivers the events of Config.Connections in the order they
// happened, across the goroutines that cause them.
//
// An event is queued when it happens, which may be while its request holds
// the turn or a slot. It is delivered by drain, which the request runs once it
// has let them go (through the deferred.Recorder of its context, at the
// event's place among the request's other reports), and which Open, Close and
// a re-dial no request waits for run at once. One goroutine delivers at a
// time: a drain that finds another one delivering leaves its events to it.
// So the events of one connection (dialled, then discarded or closed) never
// overtake each other, although the goroutines that cause them deliver at
// different times; and an observer that blocks holds the goroutine that
// delivers, never the turn or a slot. The queue keeps at most deferred.Limit
// events; the others are dropped and counted (onDrop).
type reporter struct {
	fn     func(ConnEvent)
	onDrop func(n int)

	mu       sync.Mutex
	queue    []ConnEvent
	dropped  int
	draining bool
}

// newObserver returns an observer that reports to fn, nil when fn is nil.
func newObserver(fn func(ConnEvent), onDrop func(n int)) observer {
	if fn == nil {
		return nil
	}
	return &reporter{fn: fn, onDrop: onDrop}
}

func (o observer) report(ctx context.Context, ev ConnEvent) {
	if o == nil {
		return
	}
	o.mu.Lock()
	if len(o.queue) < deferred.Limit {
		o.queue = append(o.queue, ev)
	} else {
		o.dropped++
	}
	o.mu.Unlock()
	deferred.Do(ctx, o.drain)
}

// drain delivers the queued events, unless another goroutine is delivering
// them. An fn that does not return (runtime.Goexit) leaves the events it did
// not reach queued, for the next drain.
func (o observer) drain() {
	o.mu.Lock()
	if o.draining {
		o.mu.Unlock()
		return
	}
	o.draining = true
	for {
		events, dropped := o.queue, o.dropped
		o.queue, o.dropped = nil, 0
		if len(events) == 0 && dropped == 0 {
			o.draining = false
			o.mu.Unlock()
			return
		}
		o.mu.Unlock()
		o.deliver(events, dropped)
		o.mu.Lock()
	}
}

func (o observer) deliver(events []ConnEvent, dropped int) {
	i := 0
	defer func() {
		if i < len(events) {
			// fn ended the goroutine: give the rest back and the turn to
			// deliver to the next drain.
			o.mu.Lock()
			o.queue = append(events[i+1:len(events):len(events)], o.queue...)
			o.dropped += dropped
			o.draining = false
			o.mu.Unlock()
		}
	}()
	for ; i < len(events); i++ {
		o.fn(events[i])
	}
	if dropped > 0 && o.onDrop != nil {
		o.onDrop(dropped)
	}
}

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
	if o != nil {
		reported := err
		if err == nil && t == nil {
			reported = protocol.ErrClientNotOpen
		}
		o.report(ctx, ConnEvent{Kind: ConnDialed, ID: m.id, Pooled: pooled, Origin: origin, Duration: m.dialed.Sub(start), Err: reported})
	}
	return t, m, err
}
