// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// funcObserver is an AttemptObserver of two functions, each optional.
type funcObserver struct {
	attempt func(attempt int, err error)
	redial  func(attempt int, err error)
}

func (o funcObserver) OnAttempt(_ uint8, _ byte, attempt int, _ time.Duration, err error) {
	if o.attempt != nil {
		o.attempt(attempt, err)
	}
}

func (o funcObserver) OnRetryDial(attempt int, _ time.Duration, err error) {
	if o.redial != nil {
		o.redial(attempt, err)
	}
}

func isoReq() *adu.Request { return &adu.Request{UnitID: 1, FunctionCode: 0x03} }

func openEngine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	e := NewEngine(cfg)
	if err := e.Open(context.Background()); err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// With Defer, the observers run once the request has released the turn: one
// that makes a request on the same engine gets it served.
func TestEngine_DeferDeliversAfterTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var e *Engine
		var started bool
		var nested []error
		var events []ConnEventKind
		e = openEngine(t, Config{
			Dial:  func(context.Context) (aduTransport, error) { return &mockTransport{}, nil },
			Defer: true,
			Connections: func(ev ConnEvent) {
				events = append(events, ev.Kind)
			},
			Attempts: funcObserver{attempt: func(int, error) {
				if started {
					return
				}
				started = true
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_, err := e.Execute(ctx, isoReq())
				nested = append(nested, err)
			}},
		})
		if _, err := e.Execute(context.Background(), isoReq()); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(nested) != 1 || nested[0] != nil {
			t.Fatalf("request from OnAttempt: %v, want served", nested)
		}
		synctest.Wait() // the reporter's lane
		if len(events) != 1 || events[0] != ConnDialed {
			t.Errorf("events %v, want the dial of Open", events)
		}
	})
}

// A transport that ends the request's goroutine (runtime.Goexit) while the
// request holds the turn: the turn is released all the same.
func TestEngine_GoexitWhileHoldingTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		e := openEngine(t, Config{
			Defer: true,
			Dial: func(context.Context) (aduTransport, error) {
				return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
					if calls.Add(1) == 1 {
						runtime.Goexit()
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			_, _ = e.Execute(context.Background(), isoReq())
		}()
		<-exited
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := e.Execute(ctx, isoReq()); err != nil {
			t.Fatalf("request after the goroutine exited: %v, want served", err)
		}
	})
}

// A request made with the context of a dial fails at once with
// ErrReentrantRequest instead of waiting for that dial. One made on the
// dial's goroutine with another context is not recognised (since v1.32.0:
// no goroutine identity): it waits within the library's bounds. The request
// that waits for the dial gives the turn up at DialBound; the nested one
// then waits for the dial it runs in, again at most DialBound.
func TestEngine_RequestFromTheRedial(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func(dial context.Context) context.Context
		// want is what the nested request fails with, after took; outer
		// what the request that waits for the dial fails with.
		want, outer error
		took        time.Duration
	}{
		{"dial context", func(dial context.Context) context.Context { return dial }, protocol.ErrReentrantRequest, nil, 0},
		{"dial goroutine", func(context.Context) context.Context { return context.Background() }, protocol.ErrRequestTimedOut, protocol.ErrRequestTimedOut, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const bound = time.Second
				var e *Engine
				var dials atomic.Int32
				type result struct {
					err  error
					took time.Duration
				}
				nested := make(chan result, 1)
				fail := atomic.Bool{}
				start := time.Now()
				e = openEngine(t, Config{
					DialBound: bound,
					Dial: func(ctx context.Context) (aduTransport, error) {
						if dials.Add(1) == 2 {
							_, err := e.Execute(tc.ctx(ctx), isoReq())
							nested <- result{err, time.Since(start)}
						}
						return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
							if fail.Load() {
								return nil, errors.New("link down")
							}
							return &adu.Response{UnitID: req.UnitID}, nil
						}}, nil
					},
				})
				fail.Store(true)
				_, _ = e.Execute(context.Background(), isoReq())
				fail.Store(false)
				start = time.Now()
				_, err := e.Execute(context.Background(), isoReq())
				if tc.outer == nil && err != nil || tc.outer != nil && !errors.Is(err, tc.outer) {
					t.Fatalf("Execute: %v, want %v", err, tc.outer)
				}
				if r := <-nested; !errors.Is(r.err, tc.want) || r.took != tc.took {
					t.Fatalf("request from the dial: %v after %v, want %v after %v", r.err, r.took, tc.want, tc.took)
				}
				synctest.Wait()
				if _, err := e.Execute(context.Background(), isoReq()); err != nil {
					t.Fatalf("request after the dial returned: %v, want its connection used", err)
				}
			})
		})
	}
}

// With AppTransport, a request made from the transport of the request that
// holds the turn waits for the turn within its own context (since v1.32.0:
// the library does not identify the goroutine; the client's own transport
// code runs on goroutines of the connection, which the turn holder waits for
// within the connection's deadline), and the connection that request then
// drops is closed after the turn has been released, also the one a retry
// drops.
func TestEngine_AppTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var e *Engine
		var nested []error
		var closedWithTurn []bool
		errTransient := errors.New("transient")
		var n atomic.Int32
		e = openEngine(t, Config{
			AppTransport: true,
			Retry:        fixedRetry{max: 1},
			Broken:       func(err error) bool { return !errors.Is(err, errTransient) },
			Dial: func(context.Context) (aduTransport, error) {
				return &mockTransport{
					execFn: func(ctx context.Context, req *adu.Request) (*adu.Response, error) {
						if n.Add(1) == 1 {
							return nil, errTransient
						}
						nctx, cancel := context.WithTimeout(ctx, time.Second)
						defer cancel()
						_, err := e.Execute(nctx, isoReq())
						nested = append(nested, err)
						return nil, err
					},
					closeFn: func() error {
						closedWithTurn = append(closedWithTurn, len(e.turn) > 0)
						return nil
					},
				}, nil
			},
		})
		start := time.Now()
		_, err := e.Execute(context.Background(), isoReq())
		if !errors.Is(err, protocol.ErrRequestTimedOut) || time.Since(start) != time.Second {
			t.Fatalf("Execute: %v after %v, want the nested request's ErrRequestTimedOut after 1s", err, time.Since(start))
		}
		if len(nested) != 1 || !errors.Is(nested[0], context.DeadlineExceeded) {
			t.Fatalf("nested: %v, want context.DeadlineExceeded", nested)
		}
		// The retry dropped the first connection, the nested request's error
		// the second.
		if len(closedWithTurn) != 2 || closedWithTurn[0] || closedWithTurn[1] {
			t.Fatalf("closed with the turn held: %v, want two closes without it", closedWithTurn)
		}
	})
}

// With AppTransport, a request made from the transport of a pooled request
// gets a free slot; once every slot is held by the requests of that chain,
// the next one waits for a slot within its own context (since v1.32.0).
func TestEngine_AppTransportPoolFull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const slots = 2
		var e *Engine
		var depth int
		var nested []error
		e = openEngine(t, Config{
			UsePool:      true,
			MaxConns:     slots,
			AppTransport: true,
			Dial: func(context.Context) (aduTransport, error) {
				return &mockTransport{execFn: func(ctx context.Context, req *adu.Request) (*adu.Response, error) {
					if depth < slots {
						depth++
						nctx, cancel := context.WithTimeout(ctx, time.Second)
						_, err := e.Execute(nctx, isoReq())
						cancel()
						nested = append(nested, err)
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		if _, err := e.Execute(context.Background(), isoReq()); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		// Innermost first: the third request of the chain found both slots
		// held by its callers and waited for its context; the second got the
		// free one.
		if len(nested) != 2 || !errors.Is(nested[0], protocol.ErrRequestTimedOut) || nested[1] != nil {
			t.Fatalf("nested: %v, want [ErrRequestTimedOut <nil>]", nested)
		}
	})
}

// A request made on the goroutine of a re-dial that no request waits for any
// more takes the free turn, and then waits for the dial it runs in at most
// DialBound (since v1.32.0; up to v1.31.0 it failed at once with
// ErrReentrantRequest).
func TestEngine_RequestFromAnAbandonedRedial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var e *Engine
		var dials atomic.Int32
		abandoned := make(chan struct{})
		nested := make(chan error, 1)
		fail := atomic.Bool{}
		e = openEngine(t, Config{
			DialBound: time.Second,
			Dial: func(context.Context) (aduTransport, error) {
				if dials.Add(1) == 2 {
					<-abandoned
					_, err := e.Execute(context.Background(), isoReq())
					nested <- err
				}
				return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
					if fail.Load() {
						return nil, errors.New("link down")
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		fail.Store(true)
		_, _ = e.Execute(context.Background(), isoReq())
		fail.Store(false)
		if _, err := e.Execute(context.Background(), isoReq()); !errors.Is(err, protocol.ErrRequestTimedOut) {
			t.Fatalf("Execute: %v, want ErrRequestTimedOut at the bound", err)
		}
		if n := e.gate.AbandonedTotal(); n != 1 {
			t.Fatalf("AbandonedTotal = %d, want 1", n)
		}
		close(abandoned)
		start := time.Now()
		if err := <-nested; !errors.Is(err, protocol.ErrRequestTimedOut) || time.Since(start) != time.Second {
			t.Fatalf("request from the dial: %v after %v, want ErrRequestTimedOut after DialBound", err, time.Since(start))
		}
		synctest.Wait()
		if _, err := e.Execute(context.Background(), isoReq()); err != nil {
			t.Fatalf("request after the dial returned: %v, want its connection used", err)
		}
		// The re-dial counts once, however many requests stopped waiting
		// for it.
		if n, total := e.gate.Abandoned(), e.gate.AbandonedTotal(); n != 0 || total != 1 {
			t.Fatalf("Abandoned %d, AbandonedTotal %d once it returned, want 0, 1", n, total)
		}
	})
}

// A request waits for a re-dial no longer than DialBound; the dial goes on,
// the next request waits for that one rather than start another, and uses its
// connection once it brings one.
func TestEngine_DialBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bound = 3 * time.Second
		release := make(chan struct{})
		var dials atomic.Int32
		fail := atomic.Bool{}
		e := openEngine(t, Config{
			DialBound: bound,
			Dial: func(context.Context) (aduTransport, error) {
				if dials.Add(1) == 2 {
					<-release
				}
				return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
					if fail.Load() {
						return nil, errors.New("link down")
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		fail.Store(true)
		_, _ = e.Execute(context.Background(), isoReq())
		fail.Store(false)

		start := time.Now()
		_, err := e.Execute(context.Background(), isoReq())
		if !errors.Is(err, protocol.ErrRequestTimedOut) || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("Execute: %v, want ErrRequestTimedOut and os.ErrDeadlineExceeded", err)
		}
		if !strings.Contains(err.Error(), bound.String()) {
			t.Errorf("error %q does not name the bound", err)
		}
		if d := time.Since(start); d != bound {
			t.Errorf("returned after %v, want %v", d, bound)
		}
		if e.gate.Abandoned() == 0 {
			t.Error("Abandoned() = false while the dial runs and no request waits")
		}

		done := make(chan error, 1)
		go func() {
			_, err := e.Execute(context.Background(), isoReq())
			done <- err
		}()
		synctest.Wait()
		if e.gate.Abandoned() != 0 {
			t.Error("Abandoned() = true while a request waits for the dial")
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("request that joined the dial: %v", err)
		}
		if n := dials.Load(); n != 2 {
			t.Errorf("%d dials, want 2", n)
		}
		if e.gate.Abandoned() != 0 {
			t.Error("Abandoned() = true after the dial ended")
		}
	})
}

// Close ends the wait for a re-dial at once and cancels the dial's context;
// a connection the dial still brings is closed and reported closed.
func TestEngine_CloseDuringRedial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var events []ConnEventKind
		var dials atomic.Int32
		var cause error
		late := &mockTransport{}
		lateClosed := atomic.Bool{}
		late.closeFn = func() error { lateClosed.Store(true); return nil }
		fail := atomic.Bool{}
		e := openEngine(t, Config{
			Connections: func(ev ConnEvent) {
				mu.Lock()
				events = append(events, ev.Kind)
				mu.Unlock()
			},
			Dial: func(ctx context.Context) (aduTransport, error) {
				if dials.Add(1) == 2 {
					<-ctx.Done()
					cause = context.Cause(ctx)
					return late, nil
				}
				return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
					if fail.Load() {
						return nil, errors.New("link down")
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		fail.Store(true)
		_, _ = e.Execute(context.Background(), isoReq())

		done := make(chan error, 1)
		go func() {
			_, err := e.Execute(context.Background(), isoReq())
			done <- err
		}()
		synctest.Wait()
		_ = e.Close()
		if err := <-done; !errors.Is(err, protocol.ErrClientNotOpen) {
			t.Fatalf("request waiting for the dial: %v, want ErrClientNotOpen", err)
		}
		synctest.Wait()
		if !errors.Is(cause, protocol.ErrClientNotOpen) {
			t.Errorf("dial context cause %v, want ErrClientNotOpen", cause)
		}
		if !lateClosed.Load() {
			t.Error("the connection the dial brought after Close is open")
		}
		mu.Lock()
		defer mu.Unlock()
		if last := events[len(events)-1]; last != ConnClosed {
			t.Errorf("events %v, want the late connection reported closed last", events)
		}
	})
}

// A request that joins a re-dial another request started, which then fails,
// dials again itself.
func TestEngine_JoinedRedialFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var dials atomic.Int32
		fail := atomic.Bool{}
		e := openEngine(t, Config{
			Dial: func(context.Context) (aduTransport, error) {
				if dials.Add(1) == 2 {
					<-release
					return nil, errors.New("refused")
				}
				return &mockTransport{execFn: func(_ context.Context, req *adu.Request) (*adu.Response, error) {
					if fail.Load() {
						return nil, errors.New("link down")
					}
					return &adu.Response{UnitID: req.UnitID}, nil
				}}, nil
			},
		})
		fail.Store(true)
		_, _ = e.Execute(context.Background(), isoReq())
		fail.Store(false)

		first := make(chan error, 1)
		go func() {
			_, err := e.Execute(context.Background(), isoReq())
			first <- err
		}()
		synctest.Wait()
		second := make(chan error, 1)
		go func() {
			_, err := e.Execute(context.Background(), isoReq())
			second <- err
		}()
		synctest.Wait()
		close(release)
		if err := <-first; err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("request that started the dial: %v, want its error", err)
		}
		if err := <-second; err != nil {
			t.Fatalf("request that joined it: %v, want served on a dial of its own", err)
		}
		if n := dials.Load(); n != 3 {
			t.Errorf("%d dials, want 3", n)
		}
	})
}

func TestDialBoundError(t *testing.T) {
	err := error(&dialBoundError{bound: time.Second})
	if !errors.Is(err, protocol.ErrRequestTimedOut) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("%v does not match ErrRequestTimedOut and os.ErrDeadlineExceeded", err)
	}
	if want := "connection attempt had not ended after 1s"; !strings.Contains(err.Error(), want) {
		t.Errorf("%q, want it to contain %q", err, want)
	}
}

func TestGate_NilAndUnmarked(t *testing.T) {
	var g *Gate
	if g.Abandoned() != 0 || g.AbandonedTotal() != 0 {
		t.Error("a nil Gate reports a dial")
	}
	g.orphanStarted()
	g.orphanEnded()
	g = NewGate()
	if g.marked(context.Background()) {
		t.Error("an unmarked context is marked")
	}
	if NewGate().marked(g.mark(context.Background())) {
		t.Error("a context marked for one gate is marked for another")
	}
	g.orphanStarted()
	if g.Abandoned() != 1 || g.AbandonedTotal() != 1 {
		t.Errorf("Abandoned %d, AbandonedTotal %d with one orphan, want 1, 1", g.Abandoned(), g.AbandonedTotal())
	}
	g.orphanEnded()
	if g.Abandoned() != 0 || g.AbandonedTotal() != 1 {
		t.Errorf("Abandoned %d, AbandonedTotal %d once it ended, want 0, 1", g.Abandoned(), g.AbandonedTotal())
	}
	// A request that stops waiting for a re-dial that has ended counts
	// nothing.
	d, _ := g.startRedial()
	d.waiting.Add(1)
	g.endRedial(d, nil, false)
	g.stopWaiting(d)
	if g.AbandonedTotal() != 1 {
		t.Errorf("AbandonedTotal %d after an ended re-dial, want 1", g.AbandonedTotal())
	}
}

// The connection events are delivered in the order they were reported, on
// the reporter's own goroutine: the goroutine that reports never delivers, so
// an observer that blocks holds no request and no Close; one reported from
// the observer is delivered after the one being delivered; an observer that
// ends its goroutine leaves the rest to a new one; beyond the bound, events
// are dropped and counted.
func TestReporterOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []uint64
		var dropped []int
		block := make(chan struct{})
		var o observer
		o = newObserver(func(ev ConnEvent) {
			got = append(got, ev.ID)
			switch ev.ID {
			case 10:
				o.report(context.Background(), ConnEvent{ID: 11})
			case 20:
				runtime.Goexit()
			case 30:
				<-block
			}
		}, nil, func(n int) { dropped = append(dropped, n) })
		if newObserver(nil, nil, nil) != nil {
			t.Fatal("an observer without a function")
		}
		var none observer
		none.report(context.Background(), ConnEvent{ID: 99}) // reports nothing
		if none.busy() {
			t.Fatal("a nil observer is busy")
		}

		o.report(context.Background(), ConnEvent{ID: 1})
		o.report(context.Background(), ConnEvent{ID: 2})
		o.report(context.Background(), ConnEvent{ID: 10})
		synctest.Wait()
		if want := []uint64{1, 2, 10, 11}; !slices.Equal(got, want) {
			t.Fatalf("delivered %v, want %v", got, want)
		}

		// An observer that ends its goroutine.
		got = nil
		o.report(context.Background(), ConnEvent{ID: 20})
		o.report(context.Background(), ConnEvent{ID: 21})
		synctest.Wait()
		if want := []uint64{20, 21}; !slices.Equal(got, want) {
			t.Fatalf("delivered %v, want %v", got, want)
		}

		// An observer that blocks: reporting does not wait; beyond the bound,
		// events are dropped, counted once the lane catches up.
		got = nil
		o.report(context.Background(), ConnEvent{ID: 30})
		synctest.Wait()
		if !o.busy() {
			t.Fatal("the reporter is not busy while the observer blocks")
		}
		for i := range deferred.Limit + 2 {
			o.report(context.Background(), ConnEvent{ID: uint64(100 + i)})
		}
		close(block)
		synctest.Wait()
		if len(got) != 1+deferred.Limit || len(dropped) != 1 || dropped[0] != 2 {
			t.Fatalf("delivered %d, dropped %v, want %d and [2]", len(got), dropped, 1+deferred.Limit)
		}
	})
}
