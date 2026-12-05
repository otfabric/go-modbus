// SPDX-License-Identifier: MIT

package session

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/lane"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// alwaysRetry retries every error at once.
type alwaysRetry struct{}

func (alwaysRetry) ShouldRetry(int, error) (bool, time.Duration) { return true, 0 }

// decider is a Decider that fails closed with why.
type decider struct{ why error }

func (decider) ShouldRetry(int, error) (bool, time.Duration) { return true, 0 }

func (d decider) Decide(int, error) (bool, time.Duration, error) { return false, 0, d.why }

// An attempt whose outcome is unknown is never retried, whatever the
// policy: the request returns ErrOutcomeUnknown after one attempt (since
// v1.32.0).
func TestEngine_UnknownOutcomeIsNotRetried(t *testing.T) {
	var attempts atomic.Int32
	e := openEngine(t, Config{
		Dial: func(context.Context) (aduTransport, error) {
			return &mockTransport{execFn: func(context.Context, *adu.Request) (*adu.Response, error) {
				attempts.Add(1)
				return nil, fmt.Errorf("write: %w", protocol.ErrOutcomeUnknown)
			}}, nil
		},
		Retry: alwaysRetry{},
	})
	if _, err := e.Execute(context.Background(), isoReq()); !errors.Is(err, protocol.ErrOutcomeUnknown) {
		t.Fatalf("Execute: %v, want ErrOutcomeUnknown", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("%d attempts, want 1", n)
	}
}

// A Decider that fails closed ends the request with the attempt's error
// joined with its reason.
func TestEngine_DeciderFailsClosed(t *testing.T) {
	attemptErr := errors.New("link down")
	why := errors.New("the policy did not answer")
	var attempts atomic.Int32
	e := openEngine(t, Config{
		Dial: func(context.Context) (aduTransport, error) {
			return &mockTransport{execFn: func(context.Context, *adu.Request) (*adu.Response, error) {
				attempts.Add(1)
				return nil, attemptErr
			}}, nil
		},
		Retry: decider{why: why},
	})
	_, err := e.Execute(context.Background(), isoReq())
	if !errors.Is(err, attemptErr) || !errors.Is(err, why) {
		t.Fatalf("Execute: %v, want the attempt's error joined with the reason", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("%d attempts, want 1", n)
	}
}

// panicIs is an error whose Is method panics.
type panicIs struct{}

func (panicIs) Error() string { return "panicIs" }
func (panicIs) Is(error) bool { panic("Is") }

// An error whose Is panics counts as an unknown outcome: nothing is retried
// on a guess.
func TestOutcomeUnknown(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("x"), false},
		{fmt.Errorf("w: %w", protocol.ErrOutcomeUnknown), true},
		{panicIs{}, true},
	} {
		if got := outcomeUnknown(tc.err); got != tc.want {
			t.Errorf("outcomeUnknown(%T) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestIsRetryable_OutcomeUnknown(t *testing.T) {
	if IsRetryable(fmt.Errorf("w: %w", protocol.ErrOutcomeUnknown), true) {
		t.Fatal("IsRetryable(ErrOutcomeUnknown, true) = true, want false")
	}
}

type customPolicy struct{}

func (customPolicy) ShouldRetry(int, error) (bool, time.Duration) { return false, 0 }

func TestBuiltin(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    RetryPolicy
		want bool
	}{
		{"NoRetry", NoRetry(), true},
		{"ExponentialBackoff", ExponentialBackoff(time.Millisecond, time.Second, 3), true},
		{"NewExponentialBackoff", NewExponentialBackoff(ExponentialBackoffConfig{}), true},
		{"the application's", customPolicy{}, false},
		{"nil", nil, false},
	} {
		if got := Builtin(tc.p); got != tc.want {
			t.Errorf("Builtin(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestReporterLane(t *testing.T) {
	var r *Reporter
	if r.Lane() != nil {
		t.Error("nil Reporter: Lane() != nil")
	}
	l := lane.New(1, new(atomic.Uint64), nil)
	if got := NewReporter(func(ConnEvent) {}, l).Lane(); got != l {
		t.Errorf("Lane() = %p, want %p", got, l)
	}
}

// A re-dial is abandoned, and counted, only when the last of the requests
// waiting for it stops waiting.
func TestGate_StopWaitingCountsTheLast(t *testing.T) {
	g := &Gate{}
	d, own := g.startRedial()
	if !own {
		t.Fatal("startRedial: not own")
	}
	d.waiting.Add(2)
	g.stopWaiting(d)
	if n := g.AbandonedTotal(); n != 0 {
		t.Fatalf("AbandonedTotal = %d with one request still waiting, want 0", n)
	}
	g.stopWaiting(d)
	if n := g.AbandonedTotal(); n != 1 {
		t.Fatalf("AbandonedTotal = %d once the last stopped waiting, want 1", n)
	}
	g.endRedial(d, nil, false)
}
