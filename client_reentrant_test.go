// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/callback"
	"github.com/otfabric/go-modbus/internal/deferred"
)

// The new API of v1.29.0: ErrReentrantRequest, ClientInfo.AbandonedDial and
// ClientInfo.EventsDropped. The behaviour behind them is tested in
// client_isolation_test.go.

// A request made from the client's own Dialer, with the context it was
// handed, fails at once with ErrReentrantRequest, for the single connection
// and for a pool.
func TestErrReentrantRequest_FromTheDialer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		maxConns int
		// dial is the dial, from 0, that makes the nested request: a re-dial
		// of the single connection, the first dial of a pool's request.
		dial int
	}{{"single connection", 0, 1}, {"pool", 2, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var c *Client
				var nested error
				var took time.Duration = -1
				d := &isoDialer{}
				d.dial = func(ctx context.Context, n int) (net.Conn, error) {
					if n == tc.dial {
						start := time.Now()
						_, nested = c.ReadHoldingRegisters(ctx, 1, 0, 2)
						took = time.Since(start)
					}
					return nil, nil
				}
				conf := Config{URL: "tcp://device:502", Dialer: d.Dial, MaxConns: tc.maxConns,
					Timeout: isoTimeout, DialTimeout: isoDialTimeout}
				var err error
				if c, err = New(conf); err != nil {
					t.Fatal(err)
				}
				if tc.maxConns == 0 {
					if err := c.Open(); err != nil {
						t.Fatal(err)
					}
					d.drop(0)
					synctest.Wait()
					_, _ = isoRead(c)
				} else if err := c.Open(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				if _, err := isoRead(c); err != nil {
					t.Fatalf("the request that dialled: %v", err)
				}
				if !errors.Is(nested, ErrReentrantRequest) || took != 0 {
					t.Fatalf("request from the Dialer: %v after %v, want ErrReentrantRequest at once", nested, took)
				}
			})
		})
	}
}

// AbandonedDial is true while a re-dial runs that no request waits for.
func TestClientInfo_AbandonedDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := &isoDialer{}
		d.dial = func(_ context.Context, n int) (net.Conn, error) {
			if n == 1 {
				<-release
			}
			return nil, nil
		}
		c := isoClient(t, Config{Dialer: d.Dial})
		if c.Info().AbandonedDial {
			t.Fatal("AbandonedDial before any re-dial")
		}
		d.drop(0)
		synctest.Wait()
		_, _ = isoRead(c) // fails on the dropped connection
		if _, err := isoRead(c); !errors.Is(err, ErrRequestTimedOut) {
			t.Fatalf("request waiting for the re-dial: %v, want ErrRequestTimedOut at the dial timeout", err)
		}
		if !c.Info().AbandonedDial {
			t.Fatal("AbandonedDial = false while the re-dial runs and no request waits")
		}
		close(release)
		synctest.Wait()
		if c.Info().AbandonedDial {
			t.Fatal("AbandonedDial = true after the re-dial returned")
		}
		if _, err := isoRead(c); err != nil {
			t.Fatalf("request after the re-dial returned: %v, want its connection used", err)
		}
	})
}

// EventsDropped counts the observations a request dropped, and each drop is
// logged.
func TestClientInfo_EventsDropped(t *testing.T) {
	log := &e2eLogger{}
	c, err := New(Config{URL: "tcp://127.0.0.1:502", Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	r := deferred.New(c.observationsDropped)
	for range deferred.Limit + 3 {
		r.Do(func() {})
	}
	r.Flush()
	if got := c.Info().EventsDropped; got != 3 {
		t.Fatalf("EventsDropped = %d, want 3", got)
	}
	if !log.has("W ", "3 events of a request were neither logged nor reported") {
		t.Fatalf("no warning for the drop:\n%s", log.dump())
	}
}

// The failures of a Dialer connection's methods are logged after the request,
// up to failureLogDepth of them; the others are counted in one line.
func TestClientTransportFailuresBeyondTheDepth(t *testing.T) {
	log := &e2eLogger{}
	c, err := New(Config{URL: "tcp://127.0.0.1:502", Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	c.logTransportFailures() // nothing pending
	for range failureLogDepth + 2 {
		c.transportFailures.add(&callback.Failure{Name: "net.Conn.Write", Value: "gone", Stack: []byte("goroutine 1")})
	}
	c.logTransportFailures()
	waitLanes() // logged on the client's failure lane
	n := strings.Count(log.dump(), "net.Conn.Write did not return normally")
	if n != failureLogDepth {
		t.Errorf("%d failures logged, want %d", n, failureLogDepth)
	}
	if !log.has("E ", "2 more calls of Dialer connections did not return normally") {
		t.Fatalf("no line for the failures beyond the depth:\n%s", log.dump())
	}
	// A flush that finds the failures logged by the one before it (two can
	// be queued on the lane) logs nothing more.
	before := log.dump()
	c.flushTransportFailures()
	if after := log.dump(); after != before {
		t.Errorf("a flush with nothing pending logged:\n%s", strings.TrimPrefix(after, before))
	}
}
