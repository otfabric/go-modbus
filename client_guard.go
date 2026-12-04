// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/callback"
	"github.com/otfabric/go-modbus/internal/deferred"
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
	if fail != nil {
		mc.transportFailures.add(fail)
	}
	return err
}

// failureLogDepth is the number of failures failureLog keeps.
const failureLogDepth = 16

// failureLog holds failures of a Dialer connection's methods until they can
// be logged; beyond failureLogDepth they are counted.
type failureLog struct {
	mu      sync.Mutex
	fails   []*callback.Failure
	dropped int
	// pending is set while fails or dropped is not empty.
	pending atomic.Bool
}

func (l *failureLog) add(f *callback.Failure) {
	l.mu.Lock()
	if len(l.fails) < failureLogDepth {
		l.fails = append(l.fails, f)
	} else {
		l.dropped++
	}
	l.pending.Store(true)
	l.mu.Unlock()
}

// logTransportFailures logs the failures transportFailures holds. It is called
// by a request once Execute has returned, and by Open and Close, with none of
// the client's locks and no connection held.
func (mc *Client) logTransportFailures() {
	l := &mc.transportFailures
	if !l.pending.Load() {
		return
	}
	l.mu.Lock()
	fails, dropped := l.fails, l.dropped
	l.fails, l.dropped = nil, 0
	l.pending.Store(false)
	l.mu.Unlock()
	for _, f := range fails {
		mc.logFailure(f)
	}
	if dropped > 0 {
		mc.logger.Errorf("%d more calls of Dialer connections did not return normally", dropped)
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

// observationsDropped counts n observations a request dropped (see
// deferred.Limit) and logs it.
func (mc *Client) observationsDropped(n int) {
	mc.eventsDropped.Add(uint64(n))
	mc.logger.Warningf("%d events of a request were neither logged nor reported: "+
		"it made more than %d before it let its connection go", n, deferred.Limit)
}

// dialBound is how long a request waits for a re-dial of the single
// connection (session.Config.DialBound): the dial timeout of the network
// transports. A serial port is opened by the library alone: no bound but the
// request's context.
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
type guardedRetry struct {
	p  RetryPolicy
	mc *Client
}

func (g guardedRetry) ShouldRetry(attempt int, err error) (retry bool, delay time.Duration) {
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
	return guardedRetry{p: mc.conf.RetryPolicy, mc: mc}
}

// dialApp calls Config.Dialer through call and returns its connection wrapped
// in an appConn. A dialer that does not return normally fails the dial.
func (mc *Client) dialApp(ctx context.Context, dial Dialer, network string) (net.Conn, error) {
	var conn net.Conn
	err := mc.callIn(ctx, "Config.Dialer", func() error {
		c, err := dial(ctx, network, mc.endpoint)
		conn = c
		return err
	})
	if conn != nil {
		conn = &appConn{conn: conn, mc: mc}
	}
	return conn, err
}

// appConn is a connection returned by Config.Dialer, with every method called
// through call. A method that does not return normally fails with that error,
// as a failed read or write does: the request fails and the connection is not
// used again. LocalAddr and RemoteAddr return nil then.
type appConn struct {
	conn net.Conn
	mc   *Client
}

func (c *appConn) Read(b []byte) (n int, err error) {
	err = c.mc.callTransport("net.Conn.Read (Config.Dialer)", func() error {
		m, err := c.conn.Read(b)
		n = m
		return err
	})
	return n, err
}

func (c *appConn) Write(b []byte) (n int, err error) {
	err = c.mc.callTransport("net.Conn.Write (Config.Dialer)", func() error {
		m, err := c.conn.Write(b)
		n = m
		return err
	})
	return n, err
}

func (c *appConn) Close() error {
	return c.mc.callTransport("net.Conn.Close (Config.Dialer)", c.conn.Close)
}

func (c *appConn) LocalAddr() (a net.Addr) {
	_ = c.mc.callTransport("net.Conn.LocalAddr (Config.Dialer)", func() error { a = c.conn.LocalAddr(); return nil })
	return a
}

func (c *appConn) RemoteAddr() (a net.Addr) {
	_ = c.mc.callTransport("net.Conn.RemoteAddr (Config.Dialer)", func() error { a = c.conn.RemoteAddr(); return nil })
	return a
}

func (c *appConn) SetDeadline(t time.Time) error {
	return c.mc.callTransport("net.Conn.SetDeadline (Config.Dialer)", func() error { return c.conn.SetDeadline(t) })
}

func (c *appConn) SetReadDeadline(t time.Time) error {
	return c.mc.callTransport("net.Conn.SetReadDeadline (Config.Dialer)", func() error { return c.conn.SetReadDeadline(t) })
}

func (c *appConn) SetWriteDeadline(t time.Time) error {
	return c.mc.callTransport("net.Conn.SetWriteDeadline (Config.Dialer)", func() error { return c.conn.SetWriteDeadline(t) })
}

// reportTLSHandshake calls TLSHandshakeMetrics.OnTLSHandshake, when
// Config.Metrics implements it, through call, for the handshake on sock that
// took d and ended with err, through the Recorder of ctx (see package
// deferred).
func (mc *Client) reportTLSHandshake(ctx context.Context, id ConnectionID, sock *tls.Conn, d time.Duration, err error) {
	tm := mc.tlsMetrics
	if tm == nil {
		return
	}
	info := newTLSHandshakeInfo(sock, d, err)
	info.ConnectionID = id
	deferred.Do(ctx, func() {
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
