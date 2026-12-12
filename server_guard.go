// SPDX-License-Identifier: MIT

package modbus

import (
	"crypto/tls"
	"fmt"
	"net"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/callback"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// The server calls application code in these places, each through call, on
// the goroutine of a connection or a goroutine that delivers the events of
// the accept loop (acceptLane: its report lane through callTo, which logs a
// failure on its log lane), never on the accept loop itself:
//
//   - the RequestHandler methods (safeDispatch), and the methods of the error a
//     handler returns, which choose the answer (answerFor);
//   - the methods of ServerConfig.Metrics: ServerMetrics (reportMetrics),
//     ConnectionMetrics (reportRejected), ConnectionLifecycleMetrics
//     (reportOpened, reportClosed), ConnectionCloseMetrics
//     (reportCloseReason), AcceptErrorMetrics (reportAcceptError),
//     TLSHandshakeMetrics (reportTLSHandshake), ProtocolViolationMetrics
//     (reportViolation), ServerConnectionMetrics (reportServerConn) and
//     AuthorizationDecisionMetrics (reportDecision);
//   - ServerConfig.AllowClient (allowClient), ServerConfig.PDUTap
//     (tapServerExchange), ServerConfig.Authorizer (authorize), with the
//     methods of the error it returns, and ServerConfig.ConnectionAuthorizer
//     (authorizeConnection);
//   - the TLS handshake of tcp+tls (startTLS), which runs the private key of
//     ServerConfig.TLSServerCert, a crypto.Signer that may be the
//     application's.
//
// ServerConfig.Logger is guarded by internal/logging. The server holds none of
// its locks while it makes these calls, so a failure is logged where it
// happens.

// call runs fn, application code that name names, and returns fn's error.
// When fn panics, call logs that at error level, as line() followed by the
// value fn ended with and the stack, and returns an error that describes it
// ("<name> did not return normally: <value>"), which the caller handles as
// the error of that call. line is only called then.
//
// When fn calls runtime.Goexit, nothing can stop the goroutine from ending:
// call logs it the same way and the goroutine goes on ending, through the
// deferred functions of its callers. Those release what the goroutine holds
// and report the outcome with ErrCallbackExited; nothing after the call runs.
func (ms *Server) call(name string, line func() string, fn func() error) error {
	returned := false
	defer func() {
		if !returned {
			ms.logger.Errorf("%s: runtime.Goexit\n%s", line(), debug.Stack())
		}
	}()
	fail, err := callback.Run(name, fn)
	returned = true
	if fail != nil {
		ms.logger.Errorf("%s: %v\n%s", line(), fail.Value, fail.Stack)
	}
	return err
}

// ErrCallbackExited is the error of what ends when a callback of the server
// (a handler method, an authorizer, ServerConfig.AllowClient, a method of
// ServerConfig.Metrics, the Logger, ServerConfig.PDUTap) calls
// runtime.Goexit: it ends the goroutine the server called it on, which
// nothing can prevent. The server then releases what that goroutine held and
// reports the outcome with this error: ConnectionCloseMetrics and
// ServerConnectionMetrics report the connection closed with
// CloseCallbackExited, AuthorizationDecisionMetrics a decision that Failed,
// ServerMetrics.OnError the request in progress. Since v1.24.0.
//
// On the client, it is the error of a method of a Config.Dialer connection
// that called runtime.Goexit on the goroutine the client runs it on, and of
// the request that used it (since v1.30.0), and of a Config.Dialer that
// called it during the re-dial of the single connection (since v1.31.0).
var ErrCallbackExited = protocol.ErrCallbackExited

// reportRejected reports sock, the connection id closed for reason (err,
// when not nil, says why), to ConnectionMetrics.OnConnectionRejected and
// then, unless a Shutdown was called from it, to ServerConnectionMetrics,
// when ServerConfig.Metrics implements them, through call: a method that
// does not return normally is logged, and the server goes on as if it had
// returned.
func (ms *Server) reportRejected(share *runShare, sock net.Conn, id ConnectionID, reason RejectReason, err error) {
	addr := sock.RemoteAddr().String()
	ms.reportRejectedAddr(nil, addr, reason)
	if share.released.Load() {
		return
	}
	ms.reportServerConn(nil, ServerConnectionEvent{
		Kind: ServerConnectionRejected, ConnectionID: id,
		RemoteAddr: addr, LocalAddr: addrString(sock.LocalAddr()),
		RejectReason: reason, Err: err,
	})
}

// reportRejectedConn reports ev, a ServerConnectionRejected event, to
// ConnectionMetrics.OnConnectionRejected and then, unless a Shutdown was
// called from it, to ServerConnectionMetrics, as reportRejected does.
func (ms *Server) reportRejectedConn(share *runShare, ev ServerConnectionEvent) {
	ms.reportRejectedAddr(nil, ev.RemoteAddr, ev.RejectReason)
	if share.released.Load() {
		return
	}
	ms.reportServerConn(nil, ev)
}

// reportRejectedAddr calls ConnectionMetrics.OnConnectionRejected, when
// ServerConfig.Metrics implements it, through callTo with logFail.
func (ms *Server) reportRejectedAddr(logFail func(string), addr string, reason RejectReason) {
	cm, ok := ms.metrics.(ConnectionMetrics)
	if !ok {
		return
	}
	_ = ms.callTo(logFail, "ConnectionMetrics.OnConnectionRejected", func() string {
		return fmt.Sprintf("ConnectionMetrics.OnConnectionRejected for %s did not return normally", addr)
	}, func() error {
		cm.OnConnectionRejected(addr, reason)
		return nil
	})
}

// allowClient asks ServerConfig.AllowClient, through call, whether to serve an
// accepted connection (which is set): false when it does not return
// normally. It waits for it at most ServerConfig.AllowClientTimeout: false,
// with why matching ErrDecisionTimedOut, when it has not returned by then, and
// the call, which goes on, is recorded in dec. One that ends its goroutine
// (runtime.Goexit) ends the caller's too, as it did when it ran there.
func (ms *Server) allowClient(sock net.Conn, dec *connDecisions) (allowed bool, why error) {
	remote := sock.RemoteAddr()
	ok := false
	c, why := ms.allowHook.decide(func() {
		_ = ms.call("ServerConfig.AllowClient", func() string {
			return fmt.Sprintf("ServerConfig.AllowClient for %s did not return normally", remote)
		}, func() error {
			ok = ms.conf.AllowClient.AllowClient(remote)
			return nil
		})
	})
	if why != nil {
		dec.abandon(c)
		return false, why
	}
	if c.exited {
		runtime.Goexit()
	}
	return ok, nil
}

// reportOpened and reportClosed call ConnectionLifecycleMetrics.OnConnectionOpened
// and OnConnectionClosed, when ServerConfig.Metrics implements it, through
// call, as reportRejected does.
func (ms *Server) reportOpened(addr, role string) {
	lm, ok := ms.metrics.(ConnectionLifecycleMetrics)
	if !ok {
		return
	}
	_ = ms.call("ConnectionLifecycleMetrics.OnConnectionOpened", func() string {
		return fmt.Sprintf("ConnectionLifecycleMetrics.OnConnectionOpened for %s did not return normally", addr)
	}, func() error {
		lm.OnConnectionOpened(addr, role)
		return nil
	})
}

// reportCloseReason calls ConnectionCloseMetrics.OnConnectionCloseReason, when
// ServerConfig.Metrics implements it, through call, as reportRejected does.
func (ms *Server) reportCloseReason(addr string, reason CloseReason, err error) {
	cm, ok := ms.metrics.(ConnectionCloseMetrics)
	if !ok {
		return
	}
	_ = ms.call("ConnectionCloseMetrics.OnConnectionCloseReason", func() string {
		return fmt.Sprintf("ConnectionCloseMetrics.OnConnectionCloseReason for %s did not return normally", addr)
	}, func() error {
		cm.OnConnectionCloseReason(addr, reason, err)
		return nil
	})
}

func (ms *Server) reportClosed(addr string) {
	lm, ok := ms.metrics.(ConnectionLifecycleMetrics)
	if !ok {
		return
	}
	_ = ms.call("ConnectionLifecycleMetrics.OnConnectionClosed", func() string {
		return fmt.Sprintf("ConnectionLifecycleMetrics.OnConnectionClosed for %s did not return normally", addr)
	}, func() error {
		lm.OnConnectionClosed(addr)
		return nil
	})
}

// reportServerConn calls ServerConnectionMetrics.OnServerConnection, when
// ServerConfig.Metrics implements it, through callTo with logFail.
func (ms *Server) reportServerConn(logFail func(string), ev ServerConnectionEvent) {
	cm := ms.connMetrics
	if cm == nil {
		return
	}
	_ = ms.callTo(logFail, "ServerConnectionMetrics.OnServerConnection", func() string {
		return fmt.Sprintf("ServerConnectionMetrics.OnServerConnection (%s) for %s did not return normally", ev.Kind, ev.RemoteAddr)
	}, func() error {
		cm.OnServerConnection(ev)
		return nil
	})
}

// reportAcceptError calls AcceptErrorMetrics.OnAcceptError, when
// ServerConfig.Metrics implements it, through callTo with logFail.
func (ms *Server) reportAcceptError(logFail func(string), err error, retryIn time.Duration) {
	am := ms.acceptMetrics
	if am == nil {
		return
	}
	_ = ms.callTo(logFail, "AcceptErrorMetrics.OnAcceptError", func() string {
		return "AcceptErrorMetrics.OnAcceptError did not return normally"
	}, func() error {
		am.OnAcceptError(err, retryIn)
		return nil
	})
}

// reportTLSHandshake calls TLSHandshakeMetrics.OnTLSHandshake, when
// ServerConfig.Metrics implements it, through call, for the handshake on sock
// that took d and ended with err. tlsSock is nil when the handshake could not
// be started.
func (ms *Server) reportTLSHandshake(id ConnectionID, sock net.Conn, tlsSock *tls.Conn, d time.Duration, role string, roleErr, err error) {
	tm := ms.tlsMetrics
	if tm == nil {
		return
	}
	var info TLSHandshakeInfo
	if tlsSock != nil {
		info = newTLSHandshakeInfo(tlsSock, d, err)
	} else {
		info = TLSHandshakeInfo{
			LocalAddr:  addrString(sock.LocalAddr()),
			RemoteAddr: addrString(sock.RemoteAddr()),
			Err:        err,
			Duration:   d,
		}
	}
	info.ConnectionID = id
	if err == nil {
		info.Role, info.RoleErr = role, roleErr
	}
	_ = ms.call("TLSHandshakeMetrics.OnTLSHandshake", func() string {
		return fmt.Sprintf("TLSHandshakeMetrics.OnTLSHandshake for %s did not return normally", info.RemoteAddr)
	}, func() error {
		tm.OnTLSHandshake(info)
		return nil
	})
}

// reportRequestViolation reports req, a framed request that breaks the
// structure of its function code, to ProtocolViolationMetrics (see
// reportViolation). code is the exception answered (0: none).
func (ms *Server) reportRequestViolation(req *adu.Request, txnID uint16, id ConnectionID, clientAddr, clientRole string, err error, code ExceptionCode, closed bool) {
	if ms.violationMetrics == nil {
		return
	}
	ms.reportViolation(ProtocolViolation{
		ConnectionID:    id,
		RequestSeq:      req.Seq,
		ClientAddr:      clientAddr,
		ClientRole:      clientRole,
		TransactionID:   txnID,
		Length:          adu.Uint16(len(req.Payload) + 2),
		UnitID:          req.UnitID,
		FunctionCode:    FunctionCode(req.FunctionCode),
		HasFunctionCode: true,
		Err:             err,
		Exception:       code,
		Closed:          closed,
	})
}

// reportViolation calls ProtocolViolationMetrics.OnProtocolViolation through
// call. ms.violationMetrics must not be nil.
func (ms *Server) reportViolation(v ProtocolViolation) {
	_ = ms.call("ProtocolViolationMetrics.OnProtocolViolation", func() string {
		return fmt.Sprintf("ProtocolViolationMetrics.OnProtocolViolation for %s did not return normally", v.ClientAddr)
	}, func() error {
		ms.violationMetrics.OnProtocolViolation(v)
		return nil
	})
}
