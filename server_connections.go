// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
)

// ErrConnectionClosed is the error ConnectionCloseMetrics and
// ServerConnectionMetrics report with CloseByApplication, for a connection the
// application closed with Server.CloseConnection. Since v1.24.0.
var ErrConnectionClosed = errors.New("modbus: connection closed by the application")

// serverConn is the entry of one connection in Server.conns, from the moment
// the accept loop counts it in tcpClients until its goroutine ends. Its fields
// other than closed are guarded by Server.lock.
type serverConn struct {
	// conn is the connection's socket in tcpClients: the TLS one once the
	// handshake has completed.
	conn net.Conn
	// cancel cancels the connection's context; nil until its goroutine has
	// started.
	cancel context.CancelFunc
	// closed is set by CloseConnection.
	closed atomic.Bool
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
	var cancel context.CancelFunc
	if sc != nil {
		sc.closed.Store(true)
		conn, cancel = sc.conn, sc.cancel
	}
	ms.lock.Unlock()
	if sc == nil {
		return false
	}
	if cancel != nil {
		cancel()
	}
	_ = conn.Close()
	return true
}
