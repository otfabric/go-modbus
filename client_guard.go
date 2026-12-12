// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/callback"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/session"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// The client calls application code in these places, each through call:
//
//   - the methods of Config.Metrics: ClientMetrics (guardedMetrics),
//     AttemptMetrics (attemptBridge), TLSHandshakeMetrics
//     (reportTLSHandshake), ResponseAnomalyMetrics (anomalyFunc) and
//     ClientConnectionMetrics (connectionObserver);
//   - Config.PDUTap (tapExchange);
//   - Config.RetryPolicy (guardedRetry);
//   - Config.Dialer (dialConn) and the methods of the connections it returns
//     (appConn);
//   - the TLS handshake of tcp+tls (dialTLS), which runs the private key of
//     Config.TLSClientCert, a crypto.Signer that may be the application's.
//
// Config.Logger is guarded by internal/logging. The library holds none of the
// client's locks while it makes these calls.
//
// While a request holds its connection (the session engine's turn, or a slot
// of the pool) the observers and the Logger do not run: what they would be
// told is recorded in the request's deferred.Recorder and delivered once the
// request has let the connection go (see session.Config.Defer). That includes
// the log entry of a callback that does not return normally: callIn records it
// in the Recorder of its context, and callTransport, for the methods of a
// Dialer connection, which have no context, keeps it in transportFailures
// until the request that made the call, or Open or Close, logs it.

// call runs fn, application code that name names. When fn returns, call
// returns fn's error. When fn does not return normally, call logs that at
// error level, with the value it ended with and the stack, and returns an
// error that describes it ("<name> did not return normally: <value>"), which
// the caller handles as the error of that call.
func (mc *Client) call(name string, fn func() error) error {
	fail, err := callback.Run(name, fn)
	if fail != nil {
		mc.logFailure(fail)
	}
	return err
}

func (mc *Client) logFailure(fail *callback.Failure) {
	mc.logger.Errorf("%s did not return normally: %v\n%s", fail.Name, fail.Value, fail.Stack)
}

// callIn is call for code that runs while a request holds its connection, with
// that request's context: the failure is logged through the Recorder of ctx
// (see package deferred), once the request has let the connection go.
func (mc *Client) callIn(ctx context.Context, name string, fn func() error) error {
	fail, err := callback.Run(name, fn)
	if fail != nil {
		deferred.Do(ctx, func() { mc.logFailure(fail) })
	}
	return err
}

// callTransport is call for the methods of a Config.Dialer connection, which
// run while a request holds that connection and have no context: the failure
// is kept in transportFailures, and logged by logTransportFailures.
func (mc *Client) callTransport(name string, fn func() error) error {
	fail, err := callback.Run(name, fn)
	if fail != nil && !mc.transportFailures.add(fail) {
		// Dropped: counted at once, not only in the line that logs it.
		mc.eventsDropped.Add(1)
	}
	return err
}

// callOffLane is call for ClientConnectionMetrics, which runs on the lane
// that delivers the connection events: a failure is not logged there, where
// a Logger that blocks would hold the lane and the security observations
// behind it, but kept in transportFailures and logged on the failure lane
// (since v1.34.0).
func (mc *Client) callOffLane(name string, fn func() error) error {
	fail, err := callback.Run(name, fn)
	if fail != nil {
		if !mc.transportFailures.addObserver(fail) {
			mc.eventsDropped.Add(1)
		}
		mc.logTransportFailures()
	}
	return err
}

// failureLogDepth is the number of failures failureLog keeps.
const failureLogDepth = 16

// failureLog holds what the client logs on its failure lane until it can be
// logged: the failures of a Dialer connection's methods and of
// ClientConnectionMetrics (beyond failureLogDepth they are counted), and the
// number of connection events the lane of ClientConnectionMetrics dropped.
type failureLog struct {
	mu    sync.Mutex
	fails []*callback.Failure
	// dropped counts the failures of Dialer connections, observerDropped
	// those of ClientConnectionMetrics, beyond failureLogDepth;
	// connDropped the connection events not reported.
	dropped, observerDropped, connDropped int
	// pending is set while there is something to log.
	pending atomic.Bool
}

// add keeps f, the failure of a Dialer connection's method, and reports
// whether it did: beyond failureLogDepth it counts it as dropped instead.
func (l *failureLog) add(f *callback.Failure) (kept bool) {
	return l.keep(f, &l.dropped)
}

// addObserver is add for a failure of ClientConnectionMetrics.
func (l *failureLog) addObserver(f *callback.Failure) (kept bool) {
	return l.keep(f, &l.observerDropped)
}

func (l *failureLog) keep(f *callback.Failure, dropped *int) (kept bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) < failureLogDepth {
		l.fails = append(l.fails, f)
		kept = true
	} else {
		*dropped++
	}
	l.pending.Store(true)
	return kept
}

// addConnDropped notes n connection events the lane of
// ClientConnectionMetrics dropped, to be logged.
func (l *failureLog) addConnDropped(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.connDropped += n
	l.pending.Store(true)
}

// logTransportFailures has the failures transportFailures holds logged on
// the client's failure lane, a goroutine of the library's: the Logger is the
// application's code, and neither a request (whose failures may be another's)
// nor Close waits for it. It is called by a request once Execute has
// returned, and by Open and Close. Since v1.31.0: up to v1.30.0 they were
// logged on the goroutine that called it.
func (mc *Client) logTransportFailures() {
	if !mc.transportFailures.pending.Load() {
		return
	}
	// One flush waiting is enough: it logs what is held when it runs.
	mc.failureLane.Do(mc.flushTransportFailures)
}

// flushTransportFailures logs the failures transportFailures holds, on the
// failure lane.
func (mc *Client) flushTransportFailures() {
	l := &mc.transportFailures
	if !l.pending.Load() {
		return
	}
	l.mu.Lock()
	fails, dropped, observerDropped, connDropped := l.fails, l.dropped, l.observerDropped, l.connDropped
	l.fails, l.dropped, l.observerDropped, l.connDropped = nil, 0, 0, 0
	l.pending.Store(false)
	l.mu.Unlock()
	for _, f := range fails {
		mc.logFailure(f)
	}
	if dropped > 0 {
		mc.logger.Errorf("%d more calls of Dialer connections did not return normally", dropped)
	}
	if observerDropped > 0 {
		mc.logger.Errorf("%d more calls of ClientConnectionMetrics did not return normally", observerDropped)
	}
	if connDropped > 0 {
		mc.logger.Warningf("%d connection events were not reported: "+
			"ClientConnectionMetrics had %d waiting", connDropped, deferred.Limit)
	}
}

// defersObservations reports whether the session engine must record a
// request's observations and deliver them once the request has let its
// connection go (session.Config.Defer): whenever the Logger or one of the
// observers it would call meanwhile is the application's.
func (mc *Client) defersObservations() bool {
	if mc.conf.Logger != nil || mc.tlsMetrics != nil || mc.anomalyMetrics != nil {
		return true
	}
	switch mc.conf.Metrics.(type) {
	case AttemptMetrics, ClientConnectionMetrics:
		return true
	}
	return false
}

// connectionEventsDropped is told, on the lane of ClientConnectionMetrics,
// that n of its events were dropped (counted in securityEventsDropped as they
// were). It does not log there: a Logger that blocks would hold the lane. It
// hands n to the failure lane, which logs it, and does not wait (since
// v1.34.0; up to v1.33.x it logged on the lane).
func (mc *Client) connectionEventsDropped(n int) {
	mc.transportFailures.addConnDropped(n)
	mc.logTransportFailures()
}

// observationsDropped counts n ordinary observations a request dropped (see
// deferred.Limit) and logs it.
func (mc *Client) observationsDropped(n int) {
	mc.eventsDropped.Add(uint64(n))
	mc.logger.Warningf("%d events of a request were neither logged nor reported: "+
		"it made more than %d before it let its connection go", n, deferred.Limit)
}

// securityObservationsDropped logs that a request dropped n security
// observations (see deferred.SecurityLimit), counted in
// securityEventsDropped as they were.
func (mc *Client) securityObservationsDropped(n int) {
	mc.logger.Warningf("%d security reports of a request (TLSHandshakeMetrics, ResponseAnomalyMetrics) were not made: "+
		"it made more than %d before it let its connection go", n, deferred.SecurityLimit)
}

// dialBound is how long Open, the pool's dials and a request wait for a dial
// (session.Config.DialBound): the dial timeout of the network transports. A
// serial port is opened by the library alone: no bound but the request's
// context.
func (mc *Client) dialBound() time.Duration {
	switch mc.transportType {
	case modbusRTU, modbusASCII:
		return 0
	default:
		return mc.dialTimeout()
	}
}

// guardedMetrics is Config.Metrics with every method called through call: a
// method that does not return normally is logged, and the request goes on as
// if it had returned.
type guardedMetrics struct {
	m  ClientMetrics
	mc *Client
}

func (g guardedMetrics) OnRequest(unitID uint8, fc FunctionCode) {
	_ = g.mc.call("ClientMetrics.OnRequest", func() error { g.m.OnRequest(unitID, fc); return nil })
}

func (g guardedMetrics) OnResponse(unitID uint8, fc FunctionCode, d time.Duration) {
	_ = g.mc.call("ClientMetrics.OnResponse", func() error { g.m.OnResponse(unitID, fc, d); return nil })
}

func (g guardedMetrics) OnError(unitID uint8, fc FunctionCode, d time.Duration, err error) {
	_ = g.mc.call("ClientMetrics.OnError", func() error { g.m.OnError(unitID, fc, d, err); return nil })
}

func (g guardedMetrics) OnTimeout(unitID uint8, fc FunctionCode, d time.Duration) {
	_ = g.mc.call("ClientMetrics.OnTimeout", func() error { g.m.OnTimeout(unitID, fc, d); return nil })
}

// attemptBridge adapts the public AttemptMetrics interface to the internal
// session.AttemptObserver interface, calling each method through call.
type attemptBridge struct {
	am AttemptMetrics
	mc *Client
}

func (ab *attemptBridge) OnAttempt(unitID uint8, fc byte, attempt int, d time.Duration, err error) {
	_ = ab.mc.call("AttemptMetrics.OnAttempt", func() error {
		ab.am.OnAttempt(unitID, FunctionCode(fc), attempt, d, err)
		return nil
	})
}

func (ab *attemptBridge) OnRetryDial(attempt int, d time.Duration, err error) {
	_ = ab.mc.call("AttemptMetrics.OnRetryDial", func() error {
		ab.am.OnRetryDial(attempt, d, err)
		return nil
	})
}

// guardedRetry is Config.RetryPolicy called through call. A ShouldRetry that
// does not return normally counts as (false, 0): the request is not retried
// and returns the error of its attempt.
//
// A policy of the application is a decision hook (since v1.32.0): it runs
// on a goroutine of its own, and the request waits for it at most
// Config.RetryDecisionTimeout (retryHook); one that does not return by then,
// or ends its goroutine, or is not called because as many calls as the
// client leaves running were abandoned, fails closed, and the request
// returns the error of its attempt joined with the reason (see Decide). The
// policies of this package are the library's code: they are called on the
// request's goroutine.
type guardedRetry struct {
	p  RetryPolicy
	mc *Client
	// app: p is the application's (see session.Builtin).
	app bool
}

func (g guardedRetry) ShouldRetry(attempt int, err error) (retry bool, delay time.Duration) {
	retry, delay, _ = g.Decide(attempt, err)
	return retry, delay
}

// Decide is ShouldRetry that also returns why it did not retry when the
// decision failed closed without the policy's answer: an error matching
// ErrDecisionTimedOut, or ErrCallbackExited.
func (g guardedRetry) Decide(attempt int, err error) (retry bool, delay time.Duration, why error) {
	if !g.app {
		r, d := g.ask(attempt, err)
		return r, d, nil
	}
	// r and d are read only once the call has returned in time.
	var r bool
	var d time.Duration
	c, why := g.mc.retryHook.decide(func() { r, d = g.ask(attempt, err) })
	if why != nil {
		return false, 0, why
	}
	if c.exited {
		return false, 0, fmt.Errorf("modbus: RetryPolicy.ShouldRetry ended its goroutine: %w", ErrCallbackExited)
	}
	return r, d, nil
}

// ask calls the policy through call: (false, 0) when it does not return
// normally.
func (g guardedRetry) ask(attempt int, err error) (retry bool, delay time.Duration) {
	if g.mc.call("RetryPolicy.ShouldRetry", func() error {
		retry, delay = g.p.ShouldRetry(attempt, err)
		return nil
	}) != nil {
		return false, 0
	}
	return retry, delay
}

// retryPolicy returns Config.RetryPolicy guarded, nil when there is none.
func (mc *Client) retryPolicy() RetryPolicy {
	if mc.conf.RetryPolicy == nil {
		return nil
	}
	return guardedRetry{p: mc.conf.RetryPolicy, mc: mc, app: !session.Builtin(mc.conf.RetryPolicy)}
}

// dialApp calls Config.Dialer through call and returns its connection wrapped
// in an appConn. A dialer that does not return normally fails the dial.
func (mc *Client) dialApp(ctx context.Context, dial Dialer, network string) (net.Conn, error) {
	n, ok := mc.reserveDialerConn()
	if !ok {
		return nil, mc.errAbandonedConns(n)
	}
	// The reservation is the connection's from here on; a dial without one
	// (or one that ends its goroutine) gives it back.
	kept := false
	defer func() {
		if !kept {
			mc.liveConns.Add(-1)
		}
	}()
	var conn net.Conn
	err := mc.callIn(ctx, "Config.Dialer", func() error {
		c, err := dial(ctx, network, mc.endpoint)
		conn = c
		return err
	})
	if conn != nil {
		conn, kept = newAppConn(conn, mc), true
	}
	return conn, err
}

// reportTLSHandshake calls TLSHandshakeMetrics.OnTLSHandshake, when
// Config.Metrics implements it, through call, for the handshake on sock that
// took d and ended with err, through the Recorder of ctx (see package
// deferred), as a security observation.
func (mc *Client) reportTLSHandshake(ctx context.Context, id ConnectionID, sock *tls.Conn, d time.Duration, err error) {
	tm := mc.tlsMetrics
	if tm == nil {
		return
	}
	info := newTLSHandshakeInfo(sock, d, err)
	info.ConnectionID = id
	deferred.DoSecurity(ctx, func() {
		_ = mc.call("TLSHandshakeMetrics.OnTLSHandshake", func() error { tm.OnTLSHandshake(info); return nil })
	})
}

// anomalyFunc returns the function a transport reports what it tolerated to
// (see ResponseAnomalyMetrics): ResponseAnomalyMetrics.OnResponseAnomaly
// called through call, nil when Config.Metrics does not implement it. id is
// the connection of the transport the function is for.
func (mc *Client) anomalyFunc(id ConnectionID) inttrans.AnomalyFunc {
	am := mc.anomalyMetrics
	if am == nil {
		return nil
	}
	return func(req *adu.Request, a inttrans.Anomaly) {
		ra := ResponseAnomaly{
			Kind:                  ResponseAnomalyKind(a.Kind),
			ConnectionID:          id,
			UnitID:                req.UnitID,
			FunctionCode:          FunctionCode(req.FunctionCode),
			ExpectedTransactionID: a.Expected,
			TransactionID:         a.TransactionID,
			ProtocolID:            a.ProtocolID,
			Discarded:             a.Discarded,
		}
		_ = mc.call("ResponseAnomalyMetrics.OnResponseAnomaly", func() error { am.OnResponseAnomaly(ra); return nil })
	}
}
