// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/apperr"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// AttemptObserver receives callbacks for individual retry attempts and re-dials.
// It is called on the goroutine of the request, after the request has released
// the engine's turn or its pool slot (see Config.Defer).
type AttemptObserver interface {
	OnAttempt(unitID uint8, fc byte, attempt int, duration time.Duration, err error)
	OnRetryDial(attempt int, duration time.Duration, err error)
}

// Interrupter is implemented by transports whose pending I/O can be made to fail
// at once without closing the link. The engine uses it to honour the
// cancellation of a request's context while the request is in flight.
type Interrupter interface {
	Interrupt()
}

// Resyncer is implemented by transports that can realign a link they keep: Resync
// makes the next request first discard what is pending on the link. The engine
// calls it, when Config.ResyncSuspect is set, for a response that Config.Suspect
// flags, instead of closing the connection.
type Resyncer interface {
	Resync()
}

// Config configures a session Engine.
type Config struct {
	// Dial opens a new connection. ctx bounds the dial: it is the request's
	// context for a re-dial, and the one passed to Open for the first dial.
	Dial     func(ctx context.Context) (Transport[*adu.Request, *adu.Response], error)
	UsePool  bool
	MinConns int
	MaxConns int
	Retry    RetryPolicy
	Logger   logging.Logger
	Attempts AttemptObserver

	// Broken reports whether err, returned by a transport, leaves that connection
	// unusable for further requests (half a frame consumed, stream out of sync,
	// link down). Such a connection is closed and replaced by a new one before
	// the next request, with or without a RetryPolicy. Nil means every error
	// breaks the connection.
	//
	// It applies to the single connection. A pooled connection is discarded
	// after any error, as it always was.
	Broken func(err error) bool

	// Suspect, if set, is called with every response that was received without
	// error. If it reports true the response is still returned to the caller,
	// but the connection it came from is not used again: the response shows that
	// requests and responses are no longer aligned on that connection.
	Suspect func(req *adu.Request, res *adu.Response) bool

	// ResyncSuspect keeps the single connection after a response that Suspect
	// flags, when its transport implements Resyncer: Resync is called instead,
	// so that the next request first discards what is pending on the link. It
	// is meant for links that are not re-opened lightly (a serial port).
	ResyncSuspect bool

	// Connections, if set, is told what happens to every connection, single
	// or pooled: each dial (Dial's ctx carries the connection's identifier,
	// see internal/connid), each discard after a failure, and each close at
	// shutdown. It is called outside the engine's and the pool's locks, on
	// the goroutine of the request, Open or Close that caused the event; the
	// events of a request once it has released the turn or its slot (see
	// Defer).
	Connections func(ConnEvent)

	// Defer makes every request record what it reports while it holds the
	// turn of the single connection or a slot of the pool (Connections, the
	// Logger, and what the transport and the dial find in the request's
	// context: see package deferred), and deliver it, in order and on its own
	// goroutine, once it has released them. Attempts is called after the
	// release in any case. The client sets it when any of these is the
	// application's. A request records also without Defer when Attempts or
	// Connections is set: the reports of a re-dial, which runs on a goroutine
	// of its own, then reach that request before it returns.
	Defer bool
	// OnDropped, when set, is told after a delivery how many observations a
	// request dropped since the last one (see deferred.Limit), and by the
	// lane of Connections how many events it dropped.
	OnDropped func(n int)
	// SecurityDropped, when set, counts the security observations a request
	// dropped (see deferred.SecurityLimit), as it drops them, and
	// OnSecurityDropped is told of them after a delivery, as OnDropped is.
	SecurityDropped   *atomic.Uint64
	OnSecurityDropped func(n int)
	// Dropped, when set, counts the events the lane of Connections dropped,
	// as it drops them (OnDropped is then not to count them again).
	Dropped *atomic.Uint64

	// Reporter, when set, reports to its function instead of Connections:
	// the client's, which outlives the engine (see Reporter).
	Reporter *Reporter

	// DialBound bounds how long a request waits for a re-dial of the single
	// connection or a dial of a pool connection, and Open for its dials,
	// besides their context and Close. Zero: no bound of its own.
	DialBound time.Duration

	// Gate is shared by the engines of one client (see Gate). Nil: the
	// engine has one of its own.
	Gate *Gate

	// AppTransport says that the connections run the application's code (a
	// dialer of its own): a single connection a request drops is closed once
	// it has released the turn.
	AppTransport bool
}

// Engine owns the execute/retry/pool layer above transports.
// Execute is safe for concurrent use from multiple goroutines.
// In single-transport mode only one request is in flight at a time; other
// callers wait for their turn. In pool mode (MaxConns > 1), each concurrent
// caller acquires its own transport from the pool.
//
// An engine that has been opened stays open until Close: when its single
// connection has been dropped (see Config.Broken) the next request dials a new
// one. A failed dial fails that request, not the engine.
type Engine struct {
	cfg    Config
	logger *logging.PrefixedLogger

	mu     sync.Mutex
	closed bool
	isOpen bool
	// draining is set by Drain: no attempt starts any more, and closing is
	// closed to wake the requests waiting for the turn, a slot or a retry.
	// inflight counts the attempts running; drained is closed when the last
	// one ends while draining.
	draining bool
	// abandonedAt is set by a Drain whose bound passed with attempts in
	// flight, when it counts them: each of those fails with
	// ErrClientNotOpen whatever its own outcome, so that the count Drain
	// returned is exact (since v1.32.0).
	abandonedAt bool
	// fromCallback: the Close was called from a callback (CloseFromCallback).
	fromCallback  bool
	closing       chan struct{}
	inflight      int
	drained       chan struct{}
	drainedClosed bool
	// done is closed by Close: it wakes callers waiting for their turn or
	// sleeping between retry attempts.
	done chan struct{}
	// closedCtx is cancelled by Close: it ends a re-dial (see redial).
	closedCtx    context.Context
	cancelClosed context.CancelFunc
	// turn serializes single-transport Execute calls. It is a channel rather
	// than a mutex so that waiting can be abandoned on Close and on context
	// cancellation. It is held for one attempt at a time: the application's
	// observers, the RetryPolicy and the wait between attempts run without
	// it, and a re-dial runs on a goroutine of its own (see transport).
	turn chan struct{}
	gate *Gate
	// conns reports to Config.Connections, in order (see reporter).
	conns observer
	pool  *Pool[*adu.Request, *adu.Response]
	// tr is the single connection, nil while there is none; trMeta is what
	// the engine keeps about it.
	tr     Transport[*adu.Request, *adu.Response]
	trMeta connMeta
}

// observe returns the observer of Config.Connections.
func (e *Engine) observe() observer { return e.conns }

// NewEngine creates a session engine from the given config.
func NewEngine(cfg Config) *Engine {
	l := cfg.Logger
	if l == nil {
		l = logging.NopLogger()
	}
	g := cfg.Gate
	if g == nil {
		g = NewGate()
	}
	closedCtx, cancelClosed := context.WithCancel(context.Background())
	conns := cfg.Reporter
	if conns == nil {
		conns = newObserver(cfg.Connections, cfg.Dropped, cfg.OnDropped)
	}
	return &Engine{
		cfg:          cfg,
		logger:       logging.NewPrefixedLogger("session", l),
		done:         make(chan struct{}),
		closing:      make(chan struct{}),
		drained:      make(chan struct{}),
		closedCtx:    closedCtx,
		cancelClosed: cancelClosed,
		turn:         make(chan struct{}, 1),
		gate:         g,
		conns:        conns,
	}
}

// Open dials transport connections (or creates a pool). ctx bounds the dials.
// The lock is not held while dialling: a dial runs the application's code (a
// dialer, the connections it returns, a TLS key), which must not run under it.
// When Close, or another Open, completed meanwhile, what this Open dialled is
// closed again.
func (e *Engine) Open(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return protocol.ErrClientNotOpen
	}
	if e.isOpen {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()

	var pool *Pool[*adu.Request, *adu.Response]
	var tr Transport[*adu.Request, *adu.Response]
	var meta connMeta
	if e.cfg.UsePool && e.cfg.MaxConns > 1 {
		p, err := newBoundedPool[*adu.Request, *adu.Response](ctx, e.cfg.MinConns, e.cfg.MaxConns, e.cfg.Dial, e.observe(), e.gate, e.cfg.DialBound)
		if err != nil {
			return err
		}
		p.stop = e.closing
		pool = p
	} else {
		// Waited for at most DialBound: a dial Open stops waiting for goes
		// on, and the connection it brings is closed (see boundedDial).
		o := e.observe()
		r, err := boundedDial(ctx, e.gate, e.cfg.DialBound, e.done, e.cfg.Dial, o, OriginOpen, false,
			func(r dialOutcome[*adu.Request, *adu.Response]) { closeOrphan(r, o, false) })
		if err != nil {
			return err
		}
		tr, meta = r.t, r.meta
	}

	e.mu.Lock()
	if e.closed || e.isOpen {
		closed := e.closed
		e.mu.Unlock()
		if pool != nil {
			_ = pool.CloseAll()
		}
		if tr != nil {
			_ = tr.Close()
			e.observe().closed(ctx, meta, false)
		}
		if closed {
			return protocol.ErrClientNotOpen
		}
		return nil
	}
	e.pool, e.tr, e.trMeta = pool, tr, meta
	e.isOpen = true
	e.mu.Unlock()
	return nil
}

// Execute sends a request and returns the response, applying the configured
// RetryPolicy. It is safe for concurrent use.
//
// A context that is already done fails the call with its error before anything
// is sent. Cancelling the context while the request is in flight makes the call
// return promptly with an error matching context.Canceled.
//
// On the single connection the request holds the turn for one attempt at a
// time. Between two attempts it delivers what it recorded (Config.Defer),
// reports the attempt to Config.Attempts, asks the RetryPolicy and waits,
// all without the turn: another request may run between two attempts. A
// retry never runs on the connection its attempt failed on.
//
// A request made with a context of a dial of this client fails with
// ErrReentrantRequest instead of waiting for the dial its caller is (see
// Gate).
func (e *Engine) Execute(ctx context.Context, req *adu.Request) (*adu.Response, error) {
	e.mu.Lock()
	if e.closed || !e.isOpen || e.draining {
		e.mu.Unlock()
		return nil, protocol.ErrClientNotOpen
	}
	pool := e.pool
	policy := e.cfg.Retry
	e.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.gate.marked(ctx) {
		return nil, protocol.ErrReentrantRequest
	}

	var rec *deferred.Recorder
	if e.cfg.Defer || e.cfg.Attempts != nil || e.conns != nil {
		rec = deferred.New(e.cfg.OnDropped).WithSecurity(e.cfg.SecurityDropped, e.cfg.OnSecurityDropped)
		ctx = deferred.With(ctx, rec)
		// Last: after the turn has been released, also when a callback ends
		// the goroutine.
		defer rec.Close()
	}
	held := false
	defer func() {
		if held {
			e.releaseTurn()
		}
	}()

	obs := e.cfg.Attempts

	var lastErr error
	// failedOn is the single connection the last attempt failed on: the retry
	// drops it, if it still is the single connection, before it runs.
	var failedOn Transport[*adu.Request, *adu.Response]
	for attempt := 0; ; attempt++ {
		if pool == nil {
			if err := e.takeTurn(ctx); err != nil {
				if attempt > 0 && errors.Is(err, protocol.ErrClientNotOpen) {
					return nil, errors.Join(lastErr, protocol.ErrClientNotOpen)
				}
				return nil, err
			}
			held = true
		}
		var closeFailed func()
		if failedOn != nil {
			// A retry always runs on a fresh connection, whether or not the
			// error was one that breaks the connection.
			closeFailed = e.dropTransport(ctx, failedOn, DiscardRetry, lastErr)
		}
		if !e.beginAttempt() {
			// Close is draining: no attempt starts any more. (Reached by a
			// retry; the first attempt finds the turn or a slot first, which
			// fail the same way once Close has begun.)
			if closeFailed != nil {
				closeFailed()
			}
			return nil, errors.Join(lastErr, protocol.ErrClientNotOpen)
		}
		attemptStart := time.Now()
		res, used, closeUsed, err := e.executeOnce(ctx, req, pool, attempt)
		abandoned := e.endAttempt()
		if held {
			e.releaseTurn()
			held = false
		}
		// The connection is let go: the application's errors in err may
		// unwrap to the application's code again.
		apperr.Open(err)
		// Without the turn: what the application's code does from here on
		// holds no other request.
		if closeFailed != nil {
			closeFailed()
		}
		if closeUsed != nil {
			closeUsed()
		}
		rec.Flush()

		if redial, ok := errors.AsType[*redialError](err); ok {
			// The single connection could not be re-established. That ends this
			// request (the failed attempts before it, if any, are reported with
			// it), but not the engine: the next request dials again.
			if e.isClosed() {
				return nil, errors.Join(lastErr, redial.err, protocol.ErrClientNotOpen)
			}
			return nil, errors.Join(lastErr, redial.err)
		}
		lastErr = err
		if obs != nil {
			obs.OnAttempt(req.UnitID, req.FunctionCode, attempt, time.Since(attemptStart), err)
		}
		if err == nil {
			// Closing a connection takes a moment, and a TLS one tells the peer first:
			// a response can still arrive once Close has begun. An attempt the
			// drain counted abandoned fails too, also when it ended before
			// Close closed its connection. One that ended before either
			// keeps its response, whatever Close has done since, unless
			// its own OnAttempt closed the client.
			if abandoned || (obs != nil && e.closedInside()) {
				return nil, protocol.ErrClientNotOpen
			}
			return res, nil
		}
		// Close tears the connections down under the running requests: whatever
		// the transport reported, the reason is that the client is closed. A
		// failed attempt is not retried once Close drains.
		if e.isClosing() {
			if errors.Is(err, protocol.ErrClientNotOpen) {
				return nil, err
			}
			return nil, errors.Join(err, protocol.ErrClientNotOpen)
		}
		// Likewise for a cancelled context: the interrupted I/O reports a timeout.
		// An expired deadline is left as it is (a request timeout).
		if cerr := ctx.Err(); cerr != nil && errors.Is(cerr, context.Canceled) {
			return nil, cerr
		}

		// An attempt whose write may still be delivered is never retried:
		// the retry's write could land before it (since v1.32.0).
		if outcomeUnknown(err) {
			return nil, err
		}
		var retry bool
		var delay time.Duration
		var why error
		if d, ok := policy.(Decider); ok {
			retry, delay, why = d.Decide(attempt, err)
		} else if policy != nil {
			retry, delay = policy.ShouldRetry(attempt, err)
		}
		if why != nil {
			// The decision failed closed: say why.
			return nil, errors.Join(err, why)
		}
		if !retry {
			return nil, err
		}

		e.logger.Debugf("retrying unit=0x%02x fc=0x%02x (attempt %d, delay %v): %v",
			req.UnitID, req.FunctionCode, attempt+1, delay, err)

		failedOn = used

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-e.closing:
				timer.Stop()
				return nil, errors.Join(err, protocol.ErrClientNotOpen)
			case <-timer.C:
			}
		}
	}
}

// Decider is a RetryPolicy that also says why it decided without its
// policy (it failed closed): Execute then returns the attempt's error
// joined with that reason.
type Decider interface {
	Decide(attempt int, err error) (retry bool, delay time.Duration, why error)
}

// outcomeUnknown reports whether err matches ErrOutcomeUnknown. err may
// unwrap to the application's errors, whose methods errors.Is calls: one
// that panics counts as unknown, so that nothing is retried on a guess.
func outcomeUnknown(err error) (unknown bool) {
	defer func() {
		if recover() != nil {
			unknown = true
		}
	}()
	return errors.Is(err, protocol.ErrOutcomeUnknown)
}

// takeTurn waits for the turn of the single connection, until ctx is done or
// Close begins.
func (e *Engine) takeTurn(ctx context.Context) error {
	// A free turn is taken first, also once Close or Drain has begun: the
	// caller decides then (a retry drops the connection its attempt failed
	// on before it finds the engine draining).
	select {
	case e.turn <- struct{}{}:
		return nil
	default:
	}
	select {
	case e.turn <- struct{}{}:
		return nil
	case <-e.closing:
		return protocol.ErrClientNotOpen
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseTurn gives the turn back.
func (e *Engine) releaseTurn() {
	<-e.turn
}

// redialError marks the failure to re-establish the single connection.
type redialError struct{ err error }

func (r *redialError) Error() string { return r.err.Error() }
func (r *redialError) Unwrap() error { return r.err }

// dialBoundError is the error of Open, or a request, that stopped waiting for
// a dial at Config.DialBound: the dial goes on (see Gate). It is a timeout:
// it matches ErrRequestTimedOut, os.ErrDeadlineExceeded and
// context.DeadlineExceeded, like a dial that ended at its timeout, and is a
// net.Error whose Timeout reports true.
type dialBoundError struct{ bound time.Duration }

func (e *dialBoundError) Error() string {
	return fmt.Sprintf("%v: the connection attempt had not ended after %v", protocol.ErrRequestTimedOut, e.bound)
}
func (e *dialBoundError) Unwrap() []error {
	return []error{protocol.ErrRequestTimedOut, os.ErrDeadlineExceeded, context.DeadlineExceeded}
}

// Timeout reports true: see net.Error.
func (e *dialBoundError) Timeout() bool { return true }

// Temporary reports true, as a timeout of package net does.
func (e *dialBoundError) Temporary() bool { return true }

// CloseFromCallback tells the engine, before Drain, that the Close which
// begins was called from a callback of the library.
func (e *Engine) CloseFromCallback() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.fromCallback = true
}

// closedInside reports whether a Close called from a callback has closed the
// engine.
func (e *Engine) closedInside() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed && e.fromCallback
}

func (e *Engine) isClosed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed
}

// isClosing reports whether Close has begun: it drains, or has closed.
func (e *Engine) isClosing() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.closed || e.draining
}

// beginAttempt counts an attempt that starts, unless Close drains or has
// closed the engine.
func (e *Engine) beginAttempt() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.draining {
		return false
	}
	e.inflight++
	return true
}

// endAttempt counts an attempt that ended, and tells Drain when it was the
// last. It reports whether Close had given the attempt up by then: a Drain had
// counted it abandoned, or the engine was closed. This is decided here, under
// the lock that ends the drain, and not later: once the last attempt has
// ended Close goes on, and may have closed the engine before the request of
// that attempt returns.
func (e *Engine) endAttempt() (abandoned bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	abandoned = e.abandonedAt || e.closed
	e.inflight--
	if e.draining && e.inflight == 0 && !e.drainedClosed {
		e.drainedClosed = true
		close(e.drained)
	}
	return abandoned
}

// Drain begins Close gracefully: no attempt starts any more, the requests
// waiting for the turn, a slot or a retry fail with ErrClientNotOpen, and
// the attempts in flight are waited for at most bound. It returns how many
// were still running then: Close abandons them (CloseDeferred closes their
// connections under them). Modbus has no release service: an attempt is
// either finished or abandoned.
func (e *Engine) Drain(bound time.Duration) (abandoned int) {
	e.mu.Lock()
	if e.closed || e.draining {
		e.mu.Unlock()
		return 0
	}
	e.draining = true
	close(e.closing)
	if e.inflight == 0 {
		e.mu.Unlock()
		return 0
	}
	drained := e.drained
	e.mu.Unlock()
	t := time.NewTimer(bound)
	defer t.Stop()
	select {
	case <-drained:
		return 0
	case <-t.C:
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.abandonedAt = e.inflight > 0
	return e.inflight
}

// transport returns the single connection, dialling a new one if there is none.
// Only the goroutine holding the turn calls it.
//
// The dial runs the application's code (a dialer, the connection it returns,
// TLS callbacks), so it runs on a goroutine of its own (redial), and this
// request waits for it only until its context ends, the engine is closed or
// Config.DialBound passes. A dial it stops waiting for goes on, as the
// client's one re-dial (see Gate): the next request that needs a connection
// waits for that one, within its own bounds, rather than start another, and
// uses its connection if it brings one. It also returns the connection's
// identifier.
func (e *Engine) transport(ctx context.Context, attempt int) (Transport[*adu.Request, *adu.Response], uint64, error) {
	// bound is started when the request first waits for a dial, not for a
	// request that finds its connection in place.
	var bound <-chan time.Time
	for {
		e.mu.Lock()
		if e.closed || e.draining {
			e.mu.Unlock()
			return nil, 0, protocol.ErrClientNotOpen
		}
		if e.tr != nil {
			tr, id := e.tr, e.trMeta.id
			e.mu.Unlock()
			return tr, id, nil
		}
		e.mu.Unlock()

		d, own := e.gate.startRedial()
		if own {
			go e.redial(ctx, d, attempt)
		}
		if bound == nil && e.cfg.DialBound > 0 {
			t := time.NewTimer(e.cfg.DialBound)
			defer t.Stop()
			bound = t.C
		}
		d.waiting.Add(1)
		select {
		case <-d.done:
			d.waiting.Add(-1)
			if own {
				if d.noConn {
					// A dial function that reports success without a transport.
					return nil, 0, protocol.ErrClientNotOpen
				}
				if d.err != nil {
					// Mapped by the dial's goroutine: the dial error's
					// methods are the application's code.
					return nil, 0, &redialError{err: d.err}
				}
			}
			// A connection is in place, or the dial this request waited for was
			// another's and failed, or was for an engine that is closed: look
			// again, and dial if there still is none.
		case <-ctx.Done():
			e.gate.stopWaiting(d)
			return nil, 0, &redialError{err: mapDialTimeout(ctx.Err())}
		case <-e.closing:
			// Close has begun: a request waiting for a connection has sent
			// nothing, and Close does not wait for it.
			e.gate.stopWaiting(d)
			return nil, 0, protocol.ErrClientNotOpen
		case <-bound:
			e.gate.stopWaiting(d)
			return nil, 0, &redialError{err: &dialBoundError{bound: e.cfg.DialBound}}
		}
	}
}

// redial dials the single connection for d, on a goroutine of its own, and
// installs it unless the engine was closed meanwhile, in which case nobody
// else would close it. The dial's context is that of the request that started
// it, also cancelled when the engine is closed (cause ErrClientNotOpen). It reports the dial (Config.Connections,
// Config.Attempts, the Logger) through the Recorder of the request that
// started it, while that one records, and on its own goroutine otherwise:
// either way once d has ended, so that an observer that blocks does not keep
// the client's re-dial running.
func (e *Engine) redial(ctx context.Context, d *redial, attempt int) {
	// A Dialer (or the connection's code, or a TLS callback) that ends this
	// goroutine with runtime.Goexit must not leave the re-dial running for
	// good: it ends with ErrCallbackExited, and the next request dials again.
	// Its drops are told of by the request's Recorder it is appended to;
	// the security ones are counted here, as they happen.
	local := deferred.New(nil).WithSecurity(e.cfg.SecurityDropped, nil)
	ended := false
	defer func() {
		if !ended {
			// What the dial recorded is not delivered: the security
			// observations among it (a TLS handshake) are counted as
			// dropped; the log entries are lost, as the goroutine is.
			local.Discard()
			e.gate.endRedial(d, fmt.Errorf("modbus: the dial ended its goroutine: %w", protocol.ErrCallbackExited), false)
		}
	}()
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(e.closedCtx, func() { cancel(protocol.ErrClientNotOpen) })
	defer stop()
	dctx := deferred.With(e.gate.mark(cctx), local)

	start := time.Now()
	t, meta, err := dialConn(dctx, e.cfg.Dial, e.observe(), OriginRedial, false)
	duration := time.Since(start)
	if t != nil {
		e.mu.Lock()
		install := !e.closed && e.tr == nil
		if install {
			e.tr, e.trMeta = t, meta
		}
		e.mu.Unlock()
		if !install {
			// Close ran while we were dialling. (Without the lock: closing it
			// may run the application's code.)
			_ = t.Close()
			e.observe().closed(dctx, meta, false)
		}
	}
	if obs := e.cfg.Attempts; obs != nil {
		local.Do(func() { obs.OnRetryDial(attempt, duration, err) })
	}
	if err != nil {
		local.Do(func() { e.logger.Errorf("reconnect failed (attempt %d): %v", attempt, err) })
	}
	left := deferred.From(ctx).Append(local)
	ended = true
	e.gate.endRedial(d, mapDialTimeoutGuarded(err), err == nil && t == nil)
	for _, fn := range left {
		fn()
	}
}

// dropTransport forgets the single connection if it still is tr, so that the
// next request dials a new one, reports it discarded for reason and err, and
// closes it. On a connection of the application (Config.AppTransport) it
// returns the close instead, for the caller to run once it has released the
// turn: the close is the application's code. It returns nil otherwise.
func (e *Engine) dropTransport(ctx context.Context, tr Transport[*adu.Request, *adu.Response], reason DiscardReason, err error) (closeIt func()) {
	e.mu.Lock()
	cur, meta := e.tr, e.trMeta
	if cur == nil || cur != tr {
		e.mu.Unlock()
		return nil
	}
	e.tr, e.trMeta = nil, connMeta{}
	e.mu.Unlock()
	if e.cfg.AppTransport {
		e.observe().discarded(ctx, meta, false, reason, err)
		return func() { _ = cur.Close() }
	}
	_ = cur.Close()
	e.observe().discarded(ctx, meta, false, reason, err)
	return nil
}

// executeOnce runs one attempt of req on a connection of the pool, or on the
// single connection. On the single connection it also returns the connection
// it used, and a close to run once the turn has been released (see
// dropTransport).
func (e *Engine) executeOnce(ctx context.Context, req *adu.Request, pool *Pool[*adu.Request, *adu.Response], attempt int) (res *adu.Response, used Transport[*adu.Request, *adu.Response], closeIt func(), err error) {
	if pool != nil {
		tr, id, err := pool.acquireHeld(ctx)
		if err != nil {
			return nil, nil, nil, mapTimeout(err)
		}
		res, err := e.exchange(ctx, tr, req)
		setConnID(res, id)
		switch {
		case err != nil:
			pool.discardFor(ctx, tr, DiscardTransportError, err)
		case e.suspect(req, res):
			pool.discardFor(ctx, tr, DiscardSuspectResponse, nil)
		default:
			pool.release(tr)
		}
		return res, nil, nil, mapTimeout(err)
	}

	tr, id, err := e.transport(ctx, attempt)
	if err != nil {
		return nil, nil, nil, err
	}
	res, err = e.exchange(ctx, tr, req)
	setConnID(res, id)
	switch {
	case err != nil:
		if e.cfg.Broken == nil || e.cfg.Broken(err) {
			closeIt = e.dropTransport(ctx, tr, DiscardTransportError, err)
		}
	case e.suspect(req, res):
		if r, ok := tr.(Resyncer); ok && e.cfg.ResyncSuspect {
			r.Resync()
		} else {
			closeIt = e.dropTransport(ctx, tr, DiscardSuspectResponse, nil)
		}
	}
	return res, tr, closeIt, mapTimeout(err)
}

// setConnID records on res, when there is one, the connection it came from.
func setConnID(res *adu.Response, id uint64) {
	if res != nil {
		res.ConnectionID = id
	}
}

func (e *Engine) suspect(req *adu.Request, res *adu.Response) bool {
	return e.cfg.Suspect != nil && res != nil && e.cfg.Suspect(req, res)
}

// exchange runs req on tr. If ctx is done while the exchange is in flight, the
// transport's pending I/O is interrupted so that the call returns at once.
func (e *Engine) exchange(ctx context.Context, tr Transport[*adu.Request, *adu.Response], req *adu.Request) (*adu.Response, error) {
	in, ok := tr.(Interrupter)
	if !ok || ctx.Done() == nil {
		return tr.ExecuteRequest(ctx, req)
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		in.Interrupt()
		close(interrupted)
	})
	res, err := tr.ExecuteRequest(ctx, req)
	if !stop() {
		// The interrupt is running or has run: let it finish before the transport
		// is used again, so that it cannot hit the next request.
		<-interrupted
	}
	return res, err
}

// mapTimeout turns I/O timeouts into ErrRequestTimedOut.
// mapDialTimeout is mapTimeout for the error of a dial: a dial that timed out
// also matches ErrRequestTimedOut, as it did before dials took a context, and
// the dial error stays reachable with errors.Is and errors.As.
func mapDialTimeout(err error) error {
	if err != nil && os.IsTimeout(err) && !errors.Is(err, protocol.ErrRequestTimedOut) {
		return fmt.Errorf("%w: %w", protocol.ErrRequestTimedOut, err)
	}
	return err
}

// mapDialTimeoutGuarded is mapDialTimeout for the goroutine of a dial: the
// methods of a dial error are the application's code, and one that panics
// leaves the error unmapped rather than end the process.
func mapDialTimeoutGuarded(err error) (mapped error) {
	defer func() {
		if recover() != nil {
			mapped = err
		}
	}()
	return mapDialTimeout(err)
}

func mapTimeout(err error) error {
	if err != nil && os.IsTimeout(err) {
		// A write the client abandoned may still be delivered: the request
		// says so (ErrOutcomeUnknown), and still matches ErrRequestTimedOut.
		if errors.Is(err, protocol.ErrOutcomeUnknown) {
			return fmt.Errorf("%w: %w", protocol.ErrRequestTimedOut, err)
		}
		return protocol.ErrRequestTimedOut
	}
	return err
}

// Close shuts down the engine and all transport connections, including the ones
// requests are running on: those requests, and the callers waiting for their
// turn or between two retry attempts, return promptly with ErrClientNotOpen.
func (e *Engine) Close() error {
	report, err := e.CloseDeferred()
	report()
	return err
}

// CloseDeferred is Close that does not report the connections it closes to
// Config.Connections: it returns report, which does, for a caller that must
// finish closing before it runs the application's code (a Close called from
// that code would otherwise wait for itself). report is never nil.
func (e *Engine) CloseDeferred() (report func(), err error) {
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		close(e.done)
		if !e.draining {
			e.draining = true
			close(e.closing)
		}
		e.cancelClosed()
	}
	e.isOpen = false
	pool, tr, meta := e.pool, e.tr, e.trMeta
	e.pool, e.tr, e.trMeta = nil, nil, connMeta{}
	e.mu.Unlock()

	var errs []error
	var closed []connMeta
	if pool != nil {
		c, err := pool.closeAll()
		if err != nil {
			errs = append(errs, err)
		}
		closed = c
	}
	pooled := len(closed)
	if tr != nil {
		if err := tr.Close(); err != nil {
			errs = append(errs, err)
		}
		closed = append(closed, meta)
	}
	o := e.observe()
	return func() {
		for i, m := range closed {
			o.closed(context.Background(), m, i < pooled)
		}
	}, errors.Join(errs...)
}
