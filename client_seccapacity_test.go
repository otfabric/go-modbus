// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/deferred"
)

// Security-event capacity of the client (otfabric/engineering OBS-R03,
// since v1.34.0): the connection events of ClientConnectionMetrics and the
// TLSHandshakeMetrics and ResponseAnomalyMetrics reports of a request are
// security observations. Their losses are counted in
// ClientInfo.SecurityEventsDropped, apart from the ordinary ones, and the
// lane that delivers the connection events never calls the Logger.

// gatingLogger records its entries; the first entry that contains match
// waits until release closes.
type gatingLogger struct {
	match   string
	release chan struct{}
	entered atomic.Bool

	mu    sync.Mutex
	lines []string
}

func (l *gatingLogger) add(level, format string, args ...any) {
	line := level + " " + fmt.Sprintf(format, args...)
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
	if strings.Contains(line, l.match) && l.entered.CompareAndSwap(false, true) {
		<-l.release
	}
}

func (l *gatingLogger) Debugf(format string, args ...any) { l.add("D", format, args...) }
func (l *gatingLogger) Infof(format string, args ...any)  { l.add("I", format, args...) }
func (l *gatingLogger) Warnf(format string, args ...any)  { l.add("W", format, args...) }
func (l *gatingLogger) Errorf(format string, args ...any) { l.add("E", format, args...) }

func (l *gatingLogger) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, sub) {
			n++
		}
	}
	return n
}

// A Logger that blocks on the line that counts the connection events the
// lane dropped does not hold the lane: the events after it are delivered
// while it blocks. Up to v1.33.x the lane wrote that line itself, and a
// Logger that blocked there held every later connection event.
func TestClientOBSR03_LoggerDoesNotHoldConnectionEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		log := &gatingLogger{match: "connection events were not reported", release: make(chan struct{})}
		var calls atomic.Int32
		d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
			return &failingReadConn{err: io.EOF}, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial, Logger: log, Metrics: &isoMetrics{conn: func(ClientConnectionEvent) {
			if calls.Add(1) == 1 {
				<-release
			}
		}}})
		// Each request fails on its connection (a discard event) and the
		// next dials a new one (a dial event).
		for range 200 {
			_, _ = isoRead(c)
			synctest.Wait()
		}
		info := c.Info()
		if info.SecurityEventsDropped == 0 || info.EventsDropped != info.SecurityEventsDropped {
			t.Fatalf("SecurityEventsDropped %d, EventsDropped %d while ClientConnectionMetrics blocks: want the same count, above 0",
				info.SecurityEventsDropped, info.EventsDropped)
		}

		close(release)
		synctest.Wait()
		if !log.entered.Load() {
			t.Fatal("the drop of connection events was not logged")
		}
		delivered := calls.Load()
		_, _ = isoRead(c)
		synctest.Wait()
		if got := calls.Load(); got <= delivered {
			t.Errorf("%d connection events delivered after the Logger blocked, want more than %d", got, delivered)
		}
		close(log.release)
		synctest.Wait()
		want := fmt.Sprintf("%d connection events were not reported: ClientConnectionMetrics had %d waiting",
			info.SecurityEventsDropped, deferred.Limit)
		if log.count(want) != 1 {
			t.Errorf("no line %q", want)
		}
	})
}

// A ClientConnectionMetrics that panics is logged on the failure lane, not on
// the lane that delivers the connection events: while the Logger blocks on
// the first failure, the events after it are delivered. Beyond the depth of
// the failure log, the failures are counted as ordinary losses, not as
// security ones.
func TestClientOBSR03_ObserverFailureLoggedOffTheLane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &gatingLogger{match: "ClientConnectionMetrics.OnClientConnection did not return normally", release: make(chan struct{})}
		var calls atomic.Int32
		d := &isoDialer{dial: func(context.Context, int) (net.Conn, error) {
			return &failingReadConn{err: io.EOF}, nil
		}}
		c := isoClient(t, Config{Dialer: d.Dial, Logger: log, Metrics: &isoMetrics{conn: func(ClientConnectionEvent) {
			calls.Add(1)
			panic("connection observer failed")
		}}})
		const requests = 20
		for range requests {
			_, _ = isoRead(c)
			synctest.Wait()
		}
		if !log.entered.Load() {
			t.Fatal("the failure was not logged")
		}
		if got := calls.Load(); got < 2*requests-1 {
			t.Errorf("%d connection events delivered while the Logger blocks, want at least %d", got, 2*requests-1)
		}
		info := c.Info()
		if info.SecurityEventsDropped != 0 || info.EventsDropped == 0 {
			t.Errorf("SecurityEventsDropped %d, EventsDropped %d: want 0 and the failures beyond the failure log",
				info.SecurityEventsDropped, info.EventsDropped)
		}
		close(log.release)
		synctest.Wait()
		if log.count("more calls of ClientConnectionMetrics did not return normally") != 1 {
			t.Error("no line for the failures beyond the failure log")
		}
	})
}

// The security observations a request drops are counted in
// SecurityEventsDropped as they are dropped, and logged after the delivery;
// the ordinary ones in EventsDropped only, which also holds the total.
func TestClientInfo_SecurityEventsDropped(t *testing.T) {
	log := &e2eLogger{}
	c, err := New(Config{URL: "tcp://127.0.0.1:502", Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	r := deferred.New(c.observationsDropped).WithSecurity(&c.securityEventsDropped, c.securityObservationsDropped)
	for range deferred.Limit + 3 {
		r.Do(func() {})
	}
	for range deferred.SecurityLimit + 2 {
		r.DoSecurity(func() {})
	}
	if got := c.Info().SecurityEventsDropped; got != 2 {
		t.Fatalf("SecurityEventsDropped = %d before the delivery, want 2", got)
	}
	r.Flush()
	info := c.Info()
	if info.SecurityEventsDropped != 2 || info.EventsDropped != 5 {
		t.Fatalf("SecurityEventsDropped %d, EventsDropped %d, want 2 and 5", info.SecurityEventsDropped, info.EventsDropped)
	}
	if !log.has("W ", "3 events of a request were neither logged nor reported") ||
		!log.has("W ", "2 security reports of a request (TLSHandshakeMetrics, ResponseAnomalyMetrics) were not made") {
		t.Fatalf("no warnings for the drops:\n%s", log.dump())
	}
}

// A ClientConnectionMetrics that fails on the close Close reports, while
// Close waits for its lane, has its failure logged on the failure lane, and
// Close waits for that too: with a Logger that blocks there, Close counts the
// failure lane in AbandonedDeliveries. Close takes the failure lane's mark
// only once the connection lane has delivered.
func TestClientOBSR03_CloseWaitsForTheObserverFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		log := &gatingLogger{match: "ClientConnectionMetrics.OnClientConnection did not return normally", release: make(chan struct{})}
		d := &isoDialer{}
		c, err := New(Config{URL: "tcp://device:502", Timeout: isoTimeout, DialTimeout: isoDialTimeout,
			Dialer: d.Dial, Logger: log, Metrics: &isoMetrics{conn: func(ev ClientConnectionEvent) {
				if ev.Kind == ClientConnectionClosed {
					// Close is waiting for this lane by then.
					time.Sleep(time.Millisecond)
					panic("connection observer failed")
				}
			}}})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := c.Open(); err != nil {
			t.Fatalf("Open: %v", err)
		}
		if _, err := isoRead(c); err != nil {
			t.Fatalf("request: %v", err)
		}
		synctest.Wait()
		_ = c.Close()
		if !log.entered.Load() {
			t.Error("the observer's failure was not logged before Close returned")
		}
		if info := c.Info(); info.AbandonedDeliveries != 1 {
			t.Errorf("AbandonedDeliveries = %d with the Logger blocked on the failure, want 1", info.AbandonedDeliveries)
		}
		close(log.release)
		synctest.Wait()
		if info := c.Info(); info.AbandonedDeliveries != 0 {
			t.Errorf("AbandonedDeliveries = %d once the Logger returned, want 0", info.AbandonedDeliveries)
		}
	})
}
