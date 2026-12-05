// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"fmt"
	"time"

	"github.com/otfabric/go-modbus/internal/protocol"
)

// dialOutcome is what a dial brought: a connection, or the error it failed
// with, or neither (a dial function that reports success without a
// transport: the caller decides what it means).
type dialOutcome[Req, Res any] struct {
	t    Transport[Req, Res]
	meta connMeta
	err  error
}

// boundedDial dials through dialConn on a goroutine of its own, and waits for
// it until ctx ends, bound passes (zero: no bound of its own) or stop is
// closed (nil: never). The dial runs the application's code (a Dialer, its
// connection, TLS callbacks), which may not honour ctx: the caller then stops
// waiting and gets an error that says why, and the dial goes on. When it
// returns (or returned as the caller gave up), orphan is called on the dial's
// goroutine with what it brought (a connection to keep or close). The dial is
// counted in g's abandoned dials from the moment the caller gives up until
// orphan has returned. A dial that ends its goroutine (runtime.Goexit) fails
// with ErrCallbackExited.
//
// The dial's goroutine is registered with g while it runs, so that a request
// made from it fails with ErrReentrantRequest, and its context is marked for
// the same reason (see Gate).
func boundedDial[Req, Res any](ctx context.Context, g *Gate, bound time.Duration, stop <-chan struct{},
	dial func(context.Context) (Transport[Req, Res], error), o observer, origin ConnOrigin, pooled bool,
	orphan func(dialOutcome[Req, Res])) (dialOutcome[Req, Res], error) {

	// The dial's goroutine hands what it brought to the caller over results,
	// or, once the caller gave up waiting (gaveUp closed), to orphan: exactly
	// one of the two, whichever happens first.
	results := make(chan dialOutcome[Req, Res])
	gaveUp := make(chan struct{})
	dctx := ctx
	if g != nil {
		dctx = g.mark(ctx)
	}
	go func() {
		release := g.HoldGoroutine()
		defer release()
		r := dialOutcome[Req, Res]{err: fmt.Errorf("modbus: the dial ended its goroutine: %w", protocol.ErrCallbackExited)}
		defer func() {
			select {
			case results <- r:
			case <-gaveUp:
				// Counted until orphan has dealt with it too: closing a
				// connection runs the application's code.
				defer g.orphanEnded()
				if orphan != nil {
					orphan(r)
				}
			}
		}()
		t, meta, err := dialConn(dctx, dial, o, origin, pooled)
		r = dialOutcome[Req, Res]{t: t, meta: meta, err: mapDialTimeoutGuarded(err)}
	}()

	var expired <-chan time.Time
	if bound > 0 {
		t := time.NewTimer(bound)
		defer t.Stop()
		expired = t.C
	}
	var why error
	select {
	case r := <-results:
		return r, r.err
	case <-ctx.Done():
		why = mapDialTimeout(ctx.Err())
	case <-expired:
		why = &dialBoundError{bound: bound}
	case <-stop:
		why = protocol.ErrClientNotOpen
	}
	g.orphanStarted()
	close(gaveUp)
	return dialOutcome[Req, Res]{}, why
}
