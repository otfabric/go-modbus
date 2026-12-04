// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
)

// ErrConnectionClosed is the error ConnectionCloseMetrics and
// ServerConnectionMetrics report with CloseByApplication, for a connection the
// application closed with Server.CloseConnection. Since v1.24.0.
var ErrConnectionClosed = errors.New("modbus: connection closed by the application")

// ErrServerStopped is the cause (context.Cause) of the context the server
// hands a RequestHandler method and its decision points
// (ServerConfig.Authorizer, ServerConfig.ConnectionAuthorizer) once it is
// cancelled because the server stopped (Shutdown, Stop). See RequestHandler,
// "Why the context ended". Since v1.25.0.
var ErrServerStopped = errors.New("modbus: server stopped")

// ErrConnectionEnded is matched by the cause (context.Cause) of the context
// the server hands a RequestHandler method and its decision points once it is
// cancelled because the connection ended for a reason other than the
// server's stop (ErrServerStopped) or Server.CloseConnection
// (ErrConnectionClosed): the client disconnected or shut down its sending
// side, a read from it or a write to it failed or timed out, the server
// closed it after a malformed request or ErrProtocolError, or a callback
// called runtime.Goexit. The cause also wraps the error that ended the
// connection where there is one, as ConnectionCloseMetrics reports it (io.EOF
// for a client that closed it, ErrCallbackExited, ...). See RequestHandler,
// "Why the context ended". Since v1.25.0.
var ErrConnectionEnded = errors.New("modbus: connection ended")

// handlerCause returns the cause the context of a connection is cancelled
// with when it ends with reason and err, as ConnectionCloseMetrics reports
// them. The cause of a stop or a CloseConnection is set before the socket is
// closed (Shutdown cancels the run, CloseConnection the connection), so
// those reasons only repeat it.
func handlerCause(reason CloseReason, err error) error {
	if reason == CloseServerStopped {
		return ErrServerStopped
	}
	if reason == CloseByApplication {
		return ErrConnectionClosed
	}
	if err == nil || errors.Is(err, ErrConnectionEnded) {
		return ErrConnectionEnded
	}
	return fmt.Errorf("%w: %w", ErrConnectionEnded, err)
}

// DecisionEnded reports whether the events that end a decision of the
// server have happened for the request or the connection whose context is
// ctx, as the server's own decision points see them (see ErrDecisionEnded):
// ErrServerStopped once the server stopped (Shutdown, Stop), else
// ErrConnectionClosed once the application closed the connection
// (Server.CloseConnection), else nil. A client that disconnected does not end
// a decision, and nil is returned for it.
//
// ctx is the context the server passed to a RequestHandler method or a
// decision point, or one derived from it; for any other context it returns
// nil. Unlike context.Cause(ctx), which keeps the first reason ctx was
// cancelled for, it reports the server's state when it is called: a handler
// that decides something itself (whether to store a write, say) calls it
// after its decision, and refuses when it is not nil, so that a decision
// that returns after the server stopped grants nothing, also when its client
// had left before. It does not allocate. Since v1.25.0.
func DecisionEnded(ctx context.Context) error {
	st := connFrom(ctx)
	switch {
	case st.run != nil && st.run.ctx.Err() != nil:
		return ErrServerStopped
	case st.sc != nil && st.sc.closed.Load():
		return ErrConnectionClosed
	}
	return nil
}

// serverConn is the entry of one connection in Server.conns, from the moment
// the accept loop counts it in tcpClients (before ServerConfig.AllowClient is
// asked about it) until its goroutine ends. Its fields
// other than closed are guarded by Server.lock.
type serverConn struct {
	// conn is the connection's socket in tcpClients: the TLS one once the
	// handshake has completed.
	conn net.Conn
	// cancel cancels the connection's context; nil until its goroutine has
	// started.
	cancel context.CancelCauseFunc
	// closed is set by CloseConnection.
	closed atomic.Bool
	// evicted is set when the connection was closed during its admission
	// (its TLS handshake, or before AllowClient returned) to make room for a
	// newer one. Guarded by Server.lock.
	evicted bool
	// lingering is set when the connection was evicted after it started its
	// admission: it is then counted in Server.evictedHandshakes and
	// Server.evictedBySource until its goroutine ends. Guarded by
	// Server.lock.
	lingering bool
	// id is the connection's ConnectionID; source is its source, which
	// MaxClientsPerHost and MaxPendingPerHost count by (see sourceOf); seq
	// orders the connections by admission.
	id     ConnectionID
	source string
	seq    uint64
	// admitting is set while the connection is in admission (see
	// ServerConfig.MaxPendingPerHost), and running once it started it:
	// AllowClient, the TLS handshake. A connection in admission that has not
	// started waits in Server.waitingBySource until start is closed.
	// Guarded by Server.lock.
	admitting bool
	running   bool
	start     chan struct{}
}

// CloseConnection closes the connection id, which the server is serving or
// whose TLS handshake or ServerConfig.ConnectionAuthorizer is in progress, and
// reports whether there was one. It is how an application revokes what a
// decision granted, for example after a certificate or a role was withdrawn:
// a decision lasts until the connection ends, and nothing asks again.
//
// The connection's context is cancelled and its socket closed at once; the
// request in progress, if any, is not answered, and no request of the
// connection that the server already read is dispatched after it. A decision
// that is still being made for the connection refuses it, whatever it returns
// (see ErrDecisionEnded). A connection that was being served is reported
// closed with CloseByApplication and ErrConnectionClosed; one that was not
// yet served is reported as the handshake or the authorizer ends: a failed
// handshake, or RejectNotAuthorized.
//
// id is the ConnectionID of TLSHandshakeInfo, AuthorizationRequest,
// ServerConnectionEvent and the other reports. CloseConnection may be called
// from any goroutine, the server's callbacks included: a RequestAuthorizer
// can close the connection of a request it refuses. It returns false for a
// connection that has already ended, was refused, or was never accepted.
// Since v1.24.0.
func (ms *Server) CloseConnection(id ConnectionID) bool {
	ms.lock.Lock()
	sc := ms.conns[id]
	var conn net.Conn
	var cancel context.CancelCauseFunc
	if sc != nil {
		sc.closed.Store(true)
		conn, cancel = sc.conn, sc.cancel
	}
	ms.lock.Unlock()
	if sc == nil {
		return false
	}
	if cancel != nil {
		cancel(ErrConnectionClosed)
	}
	_ = conn.Close()
	return true
}
