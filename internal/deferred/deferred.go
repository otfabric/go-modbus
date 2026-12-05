// SPDX-License-Identifier: MIT

// Package deferred holds the observations a client request makes while it
// holds its connection, and delivers them once it has let the connection go.
//
// A request of a single-connection client holds the engine's turn while it
// dials and exchanges; one of a pool holds its slot. Every other request of
// the client waits for that turn or slot. The application's observers
// (AttemptMetrics, ResponseAnomalyMetrics, ClientConnectionMetrics,
// TLSHandshakeMetrics) and its Logger must not run while they are held: one
// that blocks would hold every other request with it. So the library records
// what it would have reported, as a function, in the request's Recorder,
// which travels in the request's context, and the request runs the functions
// in order, on its own goroutine, once it has released the turn or slot.
//
// A Recorder keeps at most Limit functions between two deliveries; it drops
// the others and counts them, and its owner reports the count.
package deferred

import (
	"context"
	"sync"

	"github.com/otfabric/go-modbus/internal/logging"
)

// Limit is the number of observations a Recorder keeps between two
// deliveries. A request makes a few dozen per attempt at most (the frames it
// skipped are capped per attempt), so the limit is a bound, not a size that
// is reached in normal operation.
const Limit = 256

// Recorder holds a request's observations until the request delivers them.
// Do may be called from any goroutine; Flush and Close only by the request
// that owns the Recorder.
type Recorder struct {
	mu      sync.Mutex
	events  []func()
	dropped int
	// closed: the request has delivered everything and returned; Do runs its
	// function at once.
	closed bool
	// onDrop is told, after a delivery, how many observations were dropped
	// since the last one.
	onDrop func(n int)
}

// New returns a Recorder that reports to onDrop (nil: nothing) how many
// observations it dropped.
func New(onDrop func(n int)) *Recorder {
	return &Recorder{onDrop: onDrop}
}

type key struct{}

// With returns ctx carrying r.
func With(ctx context.Context, r *Recorder) context.Context {
	return context.WithValue(ctx, key{}, r)
}

// From returns the Recorder ctx carries, nil if none.
func From(ctx context.Context) *Recorder {
	r, _ := ctx.Value(key{}).(*Recorder)
	return r
}

// Do records fn, to be run when r is delivered. With a nil or closed r it
// runs fn at once. Beyond Limit functions, fn is dropped and counted.
func (r *Recorder) Do(fn func()) {
	if r == nil {
		fn()
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		fn()
		return
	}
	if len(r.events) >= Limit {
		r.dropped++
		r.mu.Unlock()
		return
	}
	r.events = append(r.events, fn)
	r.mu.Unlock()
}

// Do is From(ctx).Do(fn).
func Do(ctx context.Context, fn func()) {
	From(ctx).Do(fn)
}

// Append records the observations of from in r, in order, and returns the
// ones it could not record because r was closed meanwhile (nil r: all of
// them). The caller runs those itself. from is left empty.
func (r *Recorder) Append(from *Recorder) (left []func()) {
	from.mu.Lock()
	events, dropped := from.events, from.dropped
	from.events, from.dropped = nil, 0
	from.mu.Unlock()
	if r == nil {
		return events
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		if dropped > 0 && r.onDrop != nil {
			left = append(events, func() { r.onDrop(dropped) })
			return left
		}
		return events
	}
	r.dropped += dropped
	for _, fn := range events {
		if len(r.events) >= Limit {
			r.dropped++
			continue
		}
		r.events = append(r.events, fn)
	}
	return nil
}

// take returns what r holds and empties it; with close set and nothing held,
// it closes r.
func (r *Recorder) take(close bool) (events []func(), dropped int, done bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	events, dropped = r.events, r.dropped
	r.events, r.dropped = nil, 0
	if close && len(events) == 0 && dropped == 0 {
		r.closed = true
		return nil, 0, true
	}
	return events, dropped, false
}

// run runs events, then reports dropped. When one of them does not return
// (it called runtime.Goexit), the ones after it and the drop count go back
// into r, ahead of what was recorded meanwhile, for Discard to count.
func (r *Recorder) run(events []func(), dropped int) {
	i := 0
	defer func() {
		if i < len(events) {
			r.mu.Lock()
			r.events = append(events[i+1:], r.events...)
			r.dropped += dropped
			r.mu.Unlock()
		}
	}()
	for ; i < len(events); i++ {
		events[i]()
	}
	if dropped > 0 && r.onDrop != nil {
		r.onDrop(dropped)
	}
}

// Discard drops what r holds without running it and returns how many
// observations that was, those dropped before included. A nil r returns 0.
func (r *Recorder) Discard() int {
	if r == nil {
		return 0
	}
	events, dropped, _ := r.take(false)
	return len(events) + dropped
}

// Flush runs the observations recorded so far, in order, on the calling
// goroutine, then reports the ones dropped. A nil r does nothing.
func (r *Recorder) Flush() {
	if r == nil {
		return
	}
	events, dropped, _ := r.take(false)
	r.run(events, dropped)
}

// Close flushes r until it holds nothing, then closes it: Do runs its
// function at once from then on. A nil r does nothing.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	for {
		events, dropped, done := r.take(true)
		if done {
			return
		}
		r.run(events, dropped)
	}
}

// Logger returns l with every call recorded in r, to be made when r is
// delivered; l itself when r is nil. The arguments are kept as they are,
// except byte slices, which are copied: the frame buffers they come from may
// be reused before the entry is written.
func Logger(r *Recorder, l logging.Logger) logging.Logger {
	if r == nil || l == nil {
		return l
	}
	return &recordedLogger{r: r, l: l}
}

type recordedLogger struct {
	r *Recorder
	l logging.Logger
}

func (rl *recordedLogger) Debugf(format string, args ...any) {
	args = own(args)
	rl.r.Do(func() { rl.l.Debugf(format, args...) })
}

func (rl *recordedLogger) Infof(format string, args ...any) {
	args = own(args)
	rl.r.Do(func() { rl.l.Infof(format, args...) })
}

func (rl *recordedLogger) Warnf(format string, args ...any) {
	args = own(args)
	rl.r.Do(func() { rl.l.Warnf(format, args...) })
}

func (rl *recordedLogger) Errorf(format string, args ...any) {
	args = own(args)
	rl.r.Do(func() { rl.l.Errorf(format, args...) })
}

// own copies args, and every byte slice among them.
func own(args []any) []any {
	out := make([]any, len(args))
	for i, a := range args {
		if b, ok := a.([]byte); ok {
			a = append([]byte(nil), b...)
		}
		out[i] = a
	}
	return out
}
