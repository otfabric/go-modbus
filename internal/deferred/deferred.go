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
// A Recorder keeps at most Limit ordinary functions (log entries, metrics)
// and, apart from them, at most SecurityLimit security observations
// (TLSHandshakeMetrics, ResponseAnomalyMetrics) between two deliveries: the
// one never takes the capacity of the other (otfabric/engineering OBS-R03,
// since v1.34.0; up to v1.33.x the two shared Limit). It drops what is
// beyond and counts it: a security observation in the owner's counter at
// once, and both kinds in the counts its owner is told after the delivery.
// What it keeps is delivered in the order it was recorded, on the goroutine
// of the request it belongs to.
package deferred

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-modbus/internal/logging"
)

// Limit is the number of ordinary observations a Recorder keeps between two
// deliveries. A request makes a few dozen per attempt at most (the frames it
// skipped are capped per attempt), so the limit is a bound, not a size that
// is reached in normal operation.
const Limit = 256

// SecurityLimit is the number of security observations a Recorder keeps
// between two deliveries, apart from Limit. A request makes at most one TLS
// handshake and a dozen anomalies per attempt (internal/transport caps the
// frames it skips at 10), so the limit is a bound, not a size that is reached
// in normal operation.
const SecurityLimit = 64

// entry is one recorded function; security marks a security observation.
type entry struct {
	fn       func()
	security bool
}

// Recorder holds a request's observations until the request delivers them.
// Do may be called from any goroutine; Flush and Close only by the request
// that owns the Recorder.
type Recorder struct {
	mu     sync.Mutex
	events []entry
	// held and heldSecurity count the entries of events of each kind;
	// dropped and droppedSecurity the ones dropped since the last delivery.
	held, heldSecurity       int
	dropped, droppedSecurity int
	// closed: the request has delivered everything and returned; Do runs its
	// function at once.
	closed bool
	// onDrop is told, after a delivery, how many ordinary observations were
	// dropped since the last one, onSecurityDrop how many security ones.
	onDrop, onSecurityDrop func(n int)
	// securityDropped counts the security observations dropped, as they are
	// dropped (nil: not counted).
	securityDropped *atomic.Uint64
}

// New returns a Recorder that reports to onDrop (nil: nothing) how many
// ordinary observations it dropped.
func New(onDrop func(n int)) *Recorder {
	return &Recorder{onDrop: onDrop}
}

// WithSecurity sets the counter of the security observations r drops, which
// it counts as it drops them, and the function it tells after a delivery how
// many it dropped since the last one (each nil: none), and returns r. It is
// called before r is used.
func (r *Recorder) WithSecurity(dropped *atomic.Uint64, onDrop func(n int)) *Recorder {
	r.securityDropped, r.onSecurityDrop = dropped, onDrop
	return r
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

// Do records fn, an ordinary observation, to be run when r is delivered.
// With a nil or closed r it runs fn at once. Beyond Limit ordinary
// functions, fn is dropped and counted.
func (r *Recorder) Do(fn func()) { r.do(entry{fn: fn}) }

// DoSecurity records fn, a security observation, to be run when r is
// delivered, in order with what Do records. With a nil or closed r it runs
// fn at once. Beyond SecurityLimit security functions, fn is dropped and
// counted; ordinary functions never take its place.
func (r *Recorder) DoSecurity(fn func()) { r.do(entry{fn: fn, security: true}) }

func (r *Recorder) do(e entry) {
	if r == nil {
		e.fn()
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		e.fn()
		return
	}
	r.admitLocked(e)
	r.mu.Unlock()
}

// admitLocked appends e to the entries, or drops and counts it when the
// entries of its kind are at their limit. r.mu is held.
func (r *Recorder) admitLocked(e entry) {
	switch {
	case e.security && r.heldSecurity >= SecurityLimit:
		r.droppedSecurity++
		if r.securityDropped != nil {
			r.securityDropped.Add(1)
		}
		return
	case e.security:
		r.heldSecurity++
	case r.held >= Limit:
		r.dropped++
		return
	default:
		r.held++
	}
	r.events = append(r.events, e)
}

// Len returns how many ordinary and security observations r holds.
func (r *Recorder) Len() (n, security int) {
	if r == nil {
		return 0, 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held, r.heldSecurity
}

// Do is From(ctx).Do(fn).
func Do(ctx context.Context, fn func()) {
	From(ctx).Do(fn)
}

// DoSecurity is From(ctx).DoSecurity(fn).
func DoSecurity(ctx context.Context, fn func()) {
	From(ctx).DoSecurity(fn)
}

// drops are the counts of what a Recorder dropped since its last delivery.
type drops struct{ n, security int }

func (d drops) any() bool { return d.n > 0 || d.security > 0 }

// Append records the observations of from in r, in order, and returns the
// ones it could not record because r was closed meanwhile (nil r: all of
// them). The caller runs those itself. from is left empty. The security
// observations from dropped were counted by from already.
func (r *Recorder) Append(from *Recorder) (left []func()) {
	events, d, _ := from.take(false)
	if r == nil {
		return fns(events)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		left = fns(events)
		if d.any() {
			left = append(left, func() { r.report(d) })
		}
		return left
	}
	r.dropped += d.n
	r.droppedSecurity += d.security
	for _, e := range events {
		r.admitLocked(e)
	}
	return nil
}

// fns returns the functions of events.
func fns(events []entry) []func() {
	out := make([]func(), len(events))
	for i, e := range events {
		out[i] = e.fn
	}
	return out
}

// report tells the owner of r what it dropped.
func (r *Recorder) report(d drops) {
	if d.n > 0 && r.onDrop != nil {
		r.onDrop(d.n)
	}
	if d.security > 0 && r.onSecurityDrop != nil {
		r.onSecurityDrop(d.security)
	}
}

// take returns what r holds and empties it; with close set and nothing held,
// it closes r.
func (r *Recorder) take(close bool) (events []entry, d drops, done bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	events, d = r.events, drops{r.dropped, r.droppedSecurity}
	r.events, r.held, r.heldSecurity, r.dropped, r.droppedSecurity = nil, 0, 0, 0, 0
	if close && len(events) == 0 && !d.any() {
		r.closed = true
		return nil, drops{}, true
	}
	return events, d, false
}

// run runs events, then reports d. When one of them does not return (it
// called runtime.Goexit), the ones after it and the drop counts go back into
// r, ahead of what was recorded meanwhile, for Discard to count.
func (r *Recorder) run(events []entry, d drops) {
	i := 0
	defer func() {
		if i < len(events) {
			r.mu.Lock()
			rest := events[i+1:]
			for _, e := range rest {
				if e.security {
					r.heldSecurity++
				} else {
					r.held++
				}
			}
			r.events = append(rest, r.events...)
			r.dropped += d.n
			r.droppedSecurity += d.security
			r.mu.Unlock()
		}
	}()
	for ; i < len(events); i++ {
		events[i].fn()
	}
	r.report(d)
}

// Discard drops what r holds without running it and returns how many
// ordinary observations that was, those dropped before included. The
// security observations it held are counted as dropped in the counter of
// WithSecurity. A nil r returns 0.
func (r *Recorder) Discard() int {
	if r == nil {
		return 0
	}
	events, d, _ := r.take(false)
	n := d.n
	for _, e := range events {
		if !e.security {
			n++
		} else if r.securityDropped != nil {
			r.securityDropped.Add(1)
		}
	}
	return n
}

// Flush runs the observations recorded so far, in order, on the calling
// goroutine, then reports the ones dropped. A nil r does nothing.
func (r *Recorder) Flush() {
	if r == nil {
		return
	}
	events, d, _ := r.take(false)
	r.run(events, d)
}

// Close flushes r until it holds nothing, then closes it: Do runs its
// function at once from then on. A nil r does nothing.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	for {
		events, d, done := r.take(true)
		if done {
			return
		}
		r.run(events, d)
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
