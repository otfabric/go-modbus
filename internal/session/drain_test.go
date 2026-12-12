// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// blockingExec is a transport whose exchange signals entered and waits for
// release, whatever its context.
func blockingExec(entered chan<- struct{}, release <-chan struct{}) *mockTransport {
	return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
		entered <- struct{}{}
		<-release
		return &adu.Response{UnitID: req.UnitID, FunctionCode: req.FunctionCode}, nil
	}}
}

// Drain waits for the attempts in flight at most its bound, reports how many
// were still running then, and fails every later request at once. A second
// Drain, or one with nothing in flight, returns at once.
func TestEngine_Drain(t *testing.T) {
	for _, tc := range []struct {
		name      string
		finishes  bool
		abandoned int
	}{
		{"finishes within the bound", true, 0},
		{"still running at the bound", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered := make(chan struct{}, 1)
				release := make(chan struct{})
				tr := blockingExec(entered, release)
				e := NewEngine(Config{Dial: func(context.Context) (aduTransport, error) { return tr, nil }})
				if err := e.Open(context.Background()); err != nil {
					t.Fatal(err)
				}
				done := asyncErr(func() error {
					_, err := e.Execute(context.Background(), &adu.Request{UnitID: 1, FunctionCode: 3})
					return err
				})
				<-entered
				if tc.finishes {
					go func() {
						time.Sleep(time.Second)
						close(release)
					}()
				}
				start := time.Now()
				if n := e.Drain(2 * time.Second); n != tc.abandoned {
					t.Errorf("Drain = %d, want %d", n, tc.abandoned)
				}
				want := 2 * time.Second
				if tc.finishes {
					want = time.Second
				}
				if d := time.Since(start); d != want {
					t.Errorf("Drain took %v, want %v", d, want)
				}
				if n := e.Drain(time.Hour); n != 0 {
					t.Errorf("second Drain = %d, want 0 at once", n)
				}
				if _, err := e.Execute(context.Background(), &adu.Request{}); !errors.Is(err, protocol.ErrClientNotOpen) {
					t.Errorf("request after Drain: %v, want ErrClientNotOpen", err)
				}
				_ = e.Close()
				if !tc.finishes {
					close(release)
				}
				if err := <-done; tc.finishes && err != nil {
					t.Errorf("request in flight: %v, want it to finish", err)
				}
				if n := e.Drain(time.Hour); n != 0 {
					t.Errorf("Drain after Close = %d, want 0", n)
				}
			})
		})
	}
	t.Run("nothing in flight", func(t *testing.T) {
		e := NewEngine(Config{Dial: func(context.Context) (aduTransport, error) { return &mockTransport{}, nil }})
		if err := e.Open(context.Background()); err != nil {
			t.Fatal(err)
		}
		if n := e.Drain(time.Hour); n != 0 {
			t.Errorf("Drain = %d, want 0", n)
		}
		_ = e.Close()
	})
}

// drainingRetry starts the engine's Drain from ShouldRetry and asks for a
// retry: the retry finds the engine draining.
type drainingRetry struct{ e *Engine }

func (r drainingRetry) ShouldRetry(int, error) (bool, time.Duration) {
	r.e.Drain(0)
	return true, 0
}

// A retry that would start once Drain has begun does not: the request fails
// with the attempt's error and ErrClientNotOpen, and the connection the
// attempt failed on is dropped.
func TestEngine_RetryAfterDrainBegan(t *testing.T) {
	failure := errors.New("exchange failed")
	var closes atomic.Int32
	tr := &mockTransport{
		execFn:  func(context.Context, *adu.Request) (*adu.Response, error) { return nil, failure },
		closeFn: func() error { closes.Add(1); return nil },
	}
	// Broken: the error does not break the connection, so the retry is the
	// one that drops it (a retry never runs on the connection its attempt
	// failed on).
	// AppTransport: the dropped connection is closed once the turn is let
	// go, by the request.
	e := NewEngine(Config{
		Dial:         func(context.Context) (aduTransport, error) { return tr, nil },
		Broken:       func(error) bool { return false },
		AppTransport: true,
	})
	e.cfg.Retry = drainingRetry{e}
	if err := e.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := e.Execute(context.Background(), &adu.Request{UnitID: 1, FunctionCode: 3})
	if !errors.Is(err, failure) || !errors.Is(err, protocol.ErrClientNotOpen) {
		t.Fatalf("Execute = %v, want the attempt's error and ErrClientNotOpen", err)
	}
	if n := closes.Load(); n != 1 {
		t.Errorf("%d closes of the failed connection, want 1", n)
	}
	_ = e.Close()
}

// A dial that ends its goroutine with runtime.Goexit ends the re-dial with
// ErrCallbackExited: the request fails with it, and the next one dials again.
// The security observation it recorded before (a TLS handshake) is counted
// as dropped (since v1.34.0).
func TestEngine_RedialThatExits(t *testing.T) {
	var dials atomic.Int32
	var securityDropped atomic.Uint64
	e := NewEngine(Config{SecurityDropped: &securityDropped, Dial: func(ctx context.Context) (aduTransport, error) {
		if dials.Add(1) == 2 {
			deferred.DoSecurity(ctx, func() { t.Error("a security observation of a dial that exited was delivered") })
			runtime.Goexit()
		}
		return &mockTransport{}, nil
	}})
	if err := e.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if close := e.dropTransport(context.Background(), e.tr, DiscardTransportError, nil); close != nil {
		close()
	}
	if _, err := e.Execute(context.Background(), &adu.Request{}); !errors.Is(err, protocol.ErrCallbackExited) {
		t.Fatalf("request whose re-dial exited: %v, want ErrCallbackExited", err)
	}
	if _, err := e.Execute(context.Background(), &adu.Request{}); err != nil {
		t.Fatalf("request after it: %v", err)
	}
	if e.gate.Abandoned() != 0 {
		t.Error("the re-dial that exited is still the client's")
	}
	if n := securityDropped.Load(); n != 1 {
		t.Errorf("security observations dropped = %d, want the 1 the dial recorded", n)
	}
	_ = e.Close()
}

// panicTimeout is a dial error whose Timeout panics.
type panicTimeout struct{}

func (panicTimeout) Error() string   { return "panics" }
func (panicTimeout) Timeout() bool   { panic("timeout") }
func (panicTimeout) Temporary() bool { return false }

func TestMapDialTimeoutGuarded(t *testing.T) {
	var err error = panicTimeout{}
	if got := mapDialTimeoutGuarded(err); got != err {
		t.Errorf("an error whose Timeout panics: %v, want it unmapped", got)
	}
	if got := mapDialTimeoutGuarded(context.DeadlineExceeded); !errors.Is(got, protocol.ErrRequestTimedOut) {
		t.Errorf("a timeout: %v, want ErrRequestTimedOut", got)
	}
}

// abandonedWrite is a timeout of a write the client abandoned.
type abandonedWrite struct{}

func (abandonedWrite) Error() string   { return "write abandoned" }
func (abandonedWrite) Timeout() bool   { return true }
func (abandonedWrite) Unwrap() []error { return []error{protocol.ErrOutcomeUnknown} }

// mapTimeout keeps ErrOutcomeUnknown: a write the client abandoned may still
// be delivered.
func TestMapTimeout_OutcomeUnknown(t *testing.T) {
	unknown := &net.OpError{Op: "write", Err: os.ErrDeadlineExceeded}
	err := mapTimeout(abandonedWrite{})
	if !errors.Is(err, protocol.ErrRequestTimedOut) || !errors.Is(err, protocol.ErrOutcomeUnknown) {
		t.Errorf("mapTimeout = %v, want ErrRequestTimedOut and ErrOutcomeUnknown", err)
	}
	if err := mapTimeout(unknown); err != protocol.ErrRequestTimedOut {
		t.Errorf("mapTimeout of a plain timeout = %v, want ErrRequestTimedOut", err)
	}
}

// The error of a wait for a dial that reached its bound is a timeout.
func TestDialBoundError_IsATimeout(t *testing.T) {
	var err error = &dialBoundError{bound: time.Second}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() || !ne.(interface{ Temporary() bool }).Temporary() {
		t.Errorf("%v is not a net.Error timeout", err)
	}
	for _, target := range []error{protocol.ErrRequestTimedOut, os.ErrDeadlineExceeded, context.DeadlineExceeded} {
		if !errors.Is(err, target) {
			t.Errorf("%v does not match %v", err, target)
		}
	}
}

// boundedDial stops waiting when stop is closed: the dial goes on, counted
// by the gate as an orphan until it returns, and what it brings goes to
// orphan.
func TestBoundedDial_Stop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &Gate{}
		stop := make(chan struct{})
		release := make(chan struct{})
		var orphaned atomic.Int32
		dial := func(context.Context) (aduTransport, error) {
			<-release
			return &mockTransport{}, nil
		}
		errc := make(chan error, 1)
		go func() {
			_, err := boundedDial(context.Background(), g, 0, stop, dial, nil, OriginOnDemand, true,
				func(r dialOutcome[*adu.Request, *adu.Response]) {
					if r.t != nil {
						orphaned.Add(1)
					}
				})
			errc <- err
		}()
		synctest.Wait()
		close(stop)
		if err := <-errc; !errors.Is(err, protocol.ErrClientNotOpen) {
			t.Errorf("boundedDial = %v, want ErrClientNotOpen", err)
		}
		if g.Abandoned() == 0 {
			t.Error("the gate does not count the dial nobody waits for")
		}
		close(release)
		synctest.Wait()
		if g.Abandoned() != 0 {
			t.Error("the gate still counts the dial once it returned")
		}
		if n := orphaned.Load(); n != 1 {
			t.Errorf("%d connections went to orphan, want 1", n)
		}
	})
}

// A pre-warm dial that has not returned at dialBound fails the pool; the
// connection it brings later is closed.
func TestNewBoundedPool_PrewarmPastItsBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var closes atomic.Int32
		dial := func(context.Context) (aduTransport, error) {
			<-release
			return &mockTransport{closeFn: func() error { closes.Add(1); return nil }}, nil
		}
		_, err := newBoundedPool(context.Background(), 1, 1, dial, nil, &Gate{}, time.Second)
		var bound *dialBoundError
		if !errors.As(err, &bound) {
			t.Fatalf("newBoundedPool = %v, want the dial's bound", err)
		}
		close(release)
		synctest.Wait()
		if n := closes.Load(); n != 1 {
			t.Errorf("%d late connections closed, want 1", n)
		}
	})
}

// The error of a failed re-dial reads and unwraps as the dial's error.
func TestRedialError(t *testing.T) {
	failure := errors.New("dial failed")
	var err error = &redialError{err: failure}
	if err.Error() != failure.Error() || !errors.Is(err, failure) {
		t.Errorf("redialError = %q, want the dial's error", err)
	}
}

// closingObserver closes its engine when it is told of a re-dial: it runs on
// the request's goroutine, once the re-dial has returned.
type closingObserver struct{ e *Engine }

func (closingObserver) OnAttempt(uint8, byte, int, time.Duration, error) {}
func (o closingObserver) OnRetryDial(int, time.Duration, error)          { _ = o.e.Close() }

// A re-dial that fails while Close runs ends the request with the dial's
// error and ErrClientNotOpen.
func TestEngine_RedialFailsAsTheEngineCloses(t *testing.T) {
	failure := errors.New("dial failed")
	var dials atomic.Int32
	e := NewEngine(Config{Dial: func(context.Context) (aduTransport, error) {
		if dials.Add(1) == 2 {
			return nil, failure
		}
		return &mockTransport{}, nil
	}})
	e.cfg.Attempts = closingObserver{e}
	if err := e.Open(context.Background()); err != nil {
		t.Fatal(err)
	}
	if close := e.dropTransport(context.Background(), e.tr, DiscardTransportError, nil); close != nil {
		close()
	}
	_, err := e.Execute(context.Background(), &adu.Request{})
	if !errors.Is(err, failure) || !errors.Is(err, protocol.ErrClientNotOpen) {
		t.Fatalf("request whose re-dial failed as the engine closed: %v, want the dial's error and ErrClientNotOpen", err)
	}
}

// Close during the delay before a retry ends the request at once with the
// attempt's error and ErrClientNotOpen.
func TestEngine_CloseDuringTheRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("exchange failed")
		e := NewEngine(Config{
			Dial: func(context.Context) (aduTransport, error) {
				return &mockTransport{execFn: func(context.Context, *adu.Request) (*adu.Response, error) { return nil, failure }}, nil
			},
			Retry: fixedRetry{max: 1, delay: time.Hour},
		})
		if err := e.Open(context.Background()); err != nil {
			t.Fatal(err)
		}
		done := asyncErr(func() error {
			_, err := e.Execute(context.Background(), &adu.Request{})
			return err
		})
		synctest.Wait()
		start := time.Now()
		_ = e.Close()
		err := <-done
		if !errors.Is(err, failure) || !errors.Is(err, protocol.ErrClientNotOpen) {
			t.Errorf("request closed during its retry delay: %v, want the attempt's error and ErrClientNotOpen", err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("the request returned %v after Close, want at once", d)
		}
	})
}

// A pool closed while one of its dials runs, by the dial itself, closes the
// connection the dial brings and gives the slot back. (p.stop, not p.done,
// ends the wait for a dial: the dial is waited for.)
func TestPool_ClosedByItsDial(t *testing.T) {
	late := &fakeTransport{}
	var p *Pool[*adu.Request, *adu.Response]
	p, err := NewPool(context.Background(), 0, 1, func(context.Context) (aduTransport, error) {
		_ = p.CloseAll()
		return late, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p.stop = make(chan struct{})
	if _, err := p.acquire(context.Background()); !errors.Is(err, protocol.ErrClientNotOpen) {
		t.Fatalf("acquire: %v, want ErrClientNotOpen", err)
	}
	late.mu.Lock()
	closed := late.closed
	late.mu.Unlock()
	if !closed {
		t.Error("the connection of the dial that closed its pool was not closed")
	}
	if n := len(p.slots); n != 1 {
		t.Errorf("%d free slots, want 1", n)
	}
}

// A context that ends during the delay before a retry ends the request at
// once with the context's error.
func TestEngine_CancelDuringTheRetryDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := NewEngine(Config{
			Dial: func(context.Context) (aduTransport, error) {
				return &mockTransport{execFn: func(context.Context, *adu.Request) (*adu.Response, error) {
					return nil, errors.New("exchange failed")
				}}, nil
			},
			Retry: fixedRetry{max: 1, delay: time.Hour},
		})
		if err := e.Open(context.Background()); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = e.Close() }()
		ctx, cancel := context.WithCancel(context.Background())
		done := asyncErr(func() error {
			_, err := e.Execute(ctx, &adu.Request{})
			return err
		})
		synctest.Wait()
		start := time.Now()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("request cancelled during its retry delay: %v, want context.Canceled", err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("the request returned %v after the cancel, want at once", d)
		}
	})
}

// An attempt Drain counted as still running at its bound fails with
// ErrClientNotOpen, also when it ends with a response before Close has
// closed the engine: the count Drain returned is exact (since v1.32.0; up
// to v1.31.0 the request succeeded and the count was one too high).
func TestEngine_DrainCountIsExact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		tr := blockingExec(entered, release)
		e := openEngine(t, Config{Dial: func(context.Context) (aduTransport, error) { return tr, nil }})
		done := make(chan error, 1)
		go func() {
			_, err := e.Execute(context.Background(), &adu.Request{UnitID: 1, FunctionCode: 3})
			done <- err
		}()
		<-entered
		if n := e.Drain(time.Second); n != 1 {
			t.Fatalf("Drain = %d, want 1", n)
		}
		close(release)
		if err := <-done; !errors.Is(err, protocol.ErrClientNotOpen) {
			t.Fatalf("the attempt Drain counted: %v, want ErrClientNotOpen", err)
		}
	})
}
