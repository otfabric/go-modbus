// SPDX-License-Identifier: MIT

package modbus

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultDecisionTimeout is the bound of a decision hook whose timeout is
// zero: ServerConfig.AllowClientTimeout, ServerConfig.AuthorizerTimeout,
// ServerConfig.ConnectionAuthorizerTimeout and Config.RetryDecisionTimeout.
// Since v1.32.0.
const DefaultDecisionTimeout = 5 * time.Second

// MaxDecisionTimeout is the largest bound a decision hook takes: a larger
// timeout is a configuration error. Since v1.32.0.
const MaxDecisionTimeout = time.Minute

// ErrDecisionTimedOut is matched by the error of a decision the library
// made without the application's decision hook (ServerConfig.AllowClient,
// ServerConfig.Authorizer, ServerConfig.ConnectionAuthorizer,
// Config.RetryPolicy): the hook did not return within its bound, or was not
// called because a call of it that had not returned within its bound still
// ran. Such a decision fails closed: the connection or the request is
// refused, the request is not retried. Since v1.32.0.
var ErrDecisionTimedOut = errors.New("modbus: the decision hook did not return within its bound")

// decisionError is the error of a decision made without its hook.
type decisionError struct {
	hook  string
	bound time.Duration
	// notCalled: the hook was not called, as a call that outlived its bound
	// still ran.
	notCalled bool
}

func (e *decisionError) Error() string {
	if e.notCalled {
		return fmt.Sprintf("modbus: %s was not called: a call of it that did not return within %v still runs", e.hook, e.bound)
	}
	return fmt.Sprintf("modbus: %s did not return within %v", e.hook, e.bound)
}

func (e *decisionError) Is(target error) bool { return target == ErrDecisionTimedOut }

// DecisionStats counts the calls of one decision hook of the application
// (see ErrDecisionTimedOut). Since v1.32.0.
type DecisionStats struct {
	// Running is the number of calls of the hook that have not returned,
	// those the library stopped waiting for included.
	Running int
	// Abandoned is the number of calls the library stopped waiting for at
	// the hook's bound that have not returned.
	Abandoned int
	// AbandonedTotal counts the calls the library stopped waiting for at
	// the hook's bound, whether or not they have returned since. It never
	// decreases.
	AbandonedTotal uint64
	// Late counts the calls that returned after the library had stopped
	// waiting for them: their decision was discarded.
	Late uint64
	// NotCalled counts the decisions made without calling the hook,
	// because as many calls as it may leave running were abandoned and
	// still ran: they failed closed.
	NotCalled uint64
}

// decisionHook runs one decision hook of the application with a bound of
// the library's: each call runs on a goroutine of its own, and the caller
// waits for it at most bound. A call that has not returned by then is
// abandoned, counted, and its decision discarded when it returns. At most
// limit abandoned calls run at once (zero: no limit of its own, the caller
// holds its capacity, for example a connection's slot, until they return);
// beyond, the hook is not called.
type decisionHook struct {
	name  string
	bound time.Duration
	limit int64

	running, abandoned   atomic.Int64
	abandonedTotal, late atomic.Uint64
	notCalled            atomic.Uint64

	// afterBound, when set (in tests), runs once the bound has passed and
	// before the call is abandoned.
	afterBound func()
}

// stats returns the counts of h.
func (h *decisionHook) stats() DecisionStats {
	return DecisionStats{
		Running:        int(h.running.Load()),
		Abandoned:      int(h.abandoned.Load()),
		AbandonedTotal: h.abandonedTotal.Load(),
		Late:           h.late.Load(),
		NotCalled:      h.notCalled.Load(),
	}
}

// The states of a decisionCall.
const (
	decisionWaiting int32 = iota
	decisionReturned
	decisionAbandoned
)

// decisionCall is one call of a decision hook. done is closed when the call
// has returned or ended its goroutine; exited is set before, when it ended
// its goroutine (runtime.Goexit).
type decisionCall struct {
	h      *decisionHook
	state  atomic.Int32
	done   chan struct{}
	exited bool
}

// decide calls fn, which calls the hook (through the library's guard) and
// keeps its decision, on a goroutine of its own, and waits for it at most
// h.bound. It returns the call, and an error matching ErrDecisionTimedOut
// when the hook was not called, or did not return by then: fn's decision is
// then not to be read, and the call is abandoned (the caller may wait for
// call.done to hold its capacity until it returns). With a nil error, fn
// returned or ended its goroutine (call.exited).
func (h *decisionHook) decide(fn func()) (*decisionCall, error) {
	if h.limit > 0 && h.abandoned.Load() >= h.limit {
		h.notCalled.Add(1)
		return nil, &decisionError{hook: h.name, bound: h.bound, notCalled: true}
	}
	c := &decisionCall{h: h, done: make(chan struct{})}
	h.running.Add(1)
	go c.run(fn)
	t := time.NewTimer(h.bound)
	defer t.Stop()
	select {
	case <-c.done:
		return c, nil
	case <-t.C:
	}
	if h.afterBound != nil {
		h.afterBound()
	}
	if !c.state.CompareAndSwap(decisionWaiting, decisionAbandoned) {
		// It returned as the bound passed.
		<-c.done
		return c, nil
	}
	h.abandoned.Add(1)
	h.abandonedTotal.Add(1)
	return c, &decisionError{hook: h.name, bound: h.bound}
}

func (c *decisionCall) run(fn func()) {
	returned := false
	defer func() {
		c.exited = !returned
		c.h.running.Add(-1)
		if !c.state.CompareAndSwap(decisionWaiting, decisionReturned) {
			// Abandoned: its decision is discarded.
			c.h.abandoned.Add(-1)
			c.h.late.Add(1)
		}
		close(c.done)
	}()
	fn()
	returned = true
}

// wait waits for the abandoned calls of calls to return: what they hold
// stays held until then.
func waitDecisions(calls []*decisionCall) {
	for _, c := range calls {
		<-c.done
	}
}

// decisionTimeout returns the bound of a decision hook configured as d, or
// a configuration error for field.
func decisionTimeout(field string, d time.Duration) (time.Duration, error) {
	switch {
	case d < 0:
		return 0, newConfigurationError(field, "must not be negative")
	case d == 0:
		return DefaultDecisionTimeout, nil
	case d > MaxDecisionTimeout:
		return 0, newConfigurationError(field, fmt.Sprintf("must not exceed MaxDecisionTimeout (%v)", MaxDecisionTimeout))
	}
	return d, nil
}

// ServerDecisionStats counts the calls of the decision hooks of a server
// (see ServerConfig.AllowClientTimeout). Since v1.32.0.
type ServerDecisionStats struct {
	AllowClient          DecisionStats
	Authorizer           DecisionStats
	ConnectionAuthorizer DecisionStats
}

// DecisionStats returns the counts of the calls of the server's decision
// hooks since NewServer (see ServerConfig.AllowClientTimeout). Since
// v1.32.0.
func (ms *Server) DecisionStats() ServerDecisionStats {
	return ServerDecisionStats{
		AllowClient:          ms.allowHook.stats(),
		Authorizer:           ms.authHook.stats(),
		ConnectionAuthorizer: ms.connAuthHook.stats(),
	}
}

// connDecisions are the calls of decision hooks a connection abandoned: the
// connection's goroutine waits for them to return before it gives its slot
// back (wait). pending is the Authorizer's call still running, while the
// connection's further requests are refused without calling it.
type connDecisions struct {
	mu        sync.Mutex
	abandoned []*decisionCall
}

// abandon records c, a call the connection stopped waiting for. A nil d
// (a connection served without its state, in tests) records nothing.
func (d *connDecisions) abandon(c *decisionCall) {
	if d == nil || c == nil {
		return
	}
	d.mu.Lock()
	d.abandoned = append(d.abandoned, c)
	d.mu.Unlock()
}

// pending reports whether an abandoned call of h still runs for the
// connection.
func (d *connDecisions) pending(h *decisionHook) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.abandoned {
		if c.h != h {
			continue
		}
		select {
		case <-c.done:
		default:
			return true
		}
	}
	return false
}

// wait waits for the abandoned calls to return.
func (d *connDecisions) wait() {
	d.mu.Lock()
	calls := d.abandoned
	d.mu.Unlock()
	waitDecisions(calls)
}
