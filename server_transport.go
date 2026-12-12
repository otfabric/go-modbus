// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/connid"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/logging"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// The accept loop waits after an Accept that failed before it tries again: 5 ms
// after the first failure, twice as long after each one that follows, up to 1 s.
// An Accept that succeeds starts the sequence over. (net/http's Server does the
// same.) A listener that keeps failing, for want of file descriptors say, is
// then retried about once a second and logged as often, not in a tight loop.
const (
	acceptBackoffMin = 5 * time.Millisecond
	acceptBackoffMax = time.Second
)

// nextAcceptBackoff returns the wait after one more failed Accept, given the
// previous wait (zero after an Accept that succeeded).
func nextAcceptBackoff(prev time.Duration) time.Duration {
	if prev <= 0 {
		return acceptBackoffMin
	}
	return min(2*prev, acceptBackoffMax)
}

// acceptTCPClients accepts new client connections for one Start..Stop cycle, as
// long as the configured connection limit allows it.
//
// The accept loop runs no application code. A connection it admits takes its
// slot (MaxClients, MaxClientsPerHost) here and is handed to its own
// goroutine, which asks ServerConfig.AllowClient before anything is read. The
// refusals it decides here and the Accept calls that fail are logged and
// reported through the lanes of run (acceptLane), which never wait for the
// application.
func (ms *Server) acceptTCPClients(run *serverRun) {
	defer run.wg.Done()
	var backoff time.Duration
	for {
		sock, err := run.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			backoff = nextAcceptBackoff(backoff)
			ms.acceptFailedf(run, err, backoff, "failed to accept client connection (next attempt in %v): %v", backoff, err)
			// The wait ends early when the server stops.
			timer := time.NewTimer(backoff)
			select {
			case <-timer.C:
			case <-run.ctx.Done():
				timer.Stop()
				return
			}
			continue
		}
		backoff = 0
		ms.admit(run, sock)
	}
}

// admit gives sock, a connection the accept loop of run accepted, its slot
// and its goroutine, or closes it and reports the refusal.
//
// While a slot is free a connection is admitted, whatever its source holds.
// When every slot is taken, a connection that would start an admission
// (AllowClient, the TLS handshake) and whose source holds fewer than its
// share (MaxPendingPerHost) replaces a connection of the source that holds
// the most above its share: the newest of those still waiting for their
// turn, which never ran the application's code (see evictOverShareLocked).
// When no source holds more than its share, a tcp+tls connection replaces
// the oldest handshake, as before v1.28.0 (see evictPendingTLSLocked).
func (ms *Server) admit(run *serverRun, sock net.Conn) {
	id := ConnectionID(connid.Next())
	accepted, perHost, stopping := false, false, false
	var sc *serverConn
	var share *runShare
	var evicted net.Conn
	var evictedID ConnectionID
	var evictedCancel context.CancelCauseFunc
	evictedReason := RejectTLSHandshakeEvicted
	ms.lock.Lock()
	// ms.run != run once the server has been stopped (and maybe started again).
	if ms.started && ms.run == run {
		host := sourceOf(sock)
		// A plain tcp connection without AllowClient is admitted here.
		admitting := ms.transportType == modbusTCPOverTLS || ms.conf.AllowClient != nil
		limit := ms.pendingLimit()
		full := uint(len(ms.tcpClients)) >= ms.conf.MaxClients
		switch {
		case ms.conf.MaxClientsPerHost > 0 && ms.hostClientsLocked(host) >= ms.conf.MaxClientsPerHost:
			// Refused before MaxClients is looked at: it evicts nobody.
			perHost = true
		case !full || !admitting:
		case limit > 0 && ms.pendingClientsLocked(host) >= limit:
			// Its source holds its share: it replaces nobody.
			perHost = true
		default:
			if limit > 0 {
				evicted, evictedID, evictedCancel = ms.evictOverShareLocked()
				if evicted != nil && ms.transportType != modbusTCPOverTLS {
					evictedReason = RejectAdmissionEvicted
				}
			}
			if evicted == nil && ms.transportType == modbusTCPOverTLS && ms.evictedHandshakes < ms.conf.MaxClients {
				// A connection closed to make room stays counted until its
				// goroutine ends: at the bound, a new connection is refused.
				evicted, evictedID, evictedCancel = ms.evictPendingTLSLocked(host)
			}
		}
		if !perHost && uint(len(ms.tcpClients)) < ms.conf.MaxClients {
			ms.tcpClients = append(ms.tcpClients, sock)
			if ms.transportType == modbusTCPOverTLS {
				ms.tlsPending = append(ms.tlsPending, sock)
				if ms.pendingIDs == nil {
					ms.pendingIDs = make(map[net.Conn]ConnectionID)
				}
				ms.pendingIDs[sock] = id
			}
			ms.admitSeq++
			sc = &serverConn{conn: sock, id: id, source: host, seq: ms.admitSeq}
			if admitting {
				ms.beginAdmissionLocked(sc, limit)
			}
			if ms.conns == nil {
				ms.conns = make(map[ConnectionID]*serverConn)
			}
			ms.conns[id] = sc
			accepted = true
			// Registered under the lock: Shutdown clears started under the same lock before
			// it waits, so this Add can never run concurrently with its Wait.
			share = run.wg.newShare()
		}
	} else {
		stopping = true
	}
	ms.lock.Unlock()

	if accepted {
		go ms.handleTCPClient(run, share, sock, id, sc)
	}
	if evicted != nil {
		// Its admission fails and its goroutine ends.
		if evictedCancel != nil {
			// Ends the handshake's context, which its callbacks see, and
			// the wait for its turn.
			evictedCancel(errHandshakeEvicted)
		}
		_ = evicted.SetDeadline(time.Now())
		_ = evicted.Close()
		ms.acceptRefused(run, evicted, evictedID, evictedReason,
			"max. number of concurrent connections reached, closing %v (admission not completed) for %v",
			addrString(evicted.RemoteAddr()), addrString(sock.RemoteAddr()))
	}
	if accepted {
		return
	}
	addr := addrString(sock.RemoteAddr())
	_ = sock.Close()
	switch {
	case stopping:
		// Accepted while the server stops: not refused for a limit, not
		// reported.
	case perHost:
		ms.acceptRefused(run, sock, id, RejectPerHostLimit,
			"max. number of concurrent connections per host reached, rejecting %v", addr)
	default:
		ms.acceptRefused(run, sock, id, RejectMaxClients,
			"max. number of concurrent connections reached, rejecting %v", addr)
	}
}

// sourceOf returns the source of conn that ServerConfig.MaxClientsPerHost
// counts by: an IPv4 address (an IPv4-mapped IPv6 address included), or the
// /64 prefix of an IPv6 address, without its zone. A remote address that is
// not an IP address is its own source, its port included when it has no
// host part.
func sourceOf(conn net.Conn) string {
	addr := conn.RemoteAddr()
	if addr == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.WithZone("").Unmap()
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, 64).Masked().String()
}

// pendingLimit returns the share of one source (see
// ServerConfig.MaxPendingPerHost), 0 for no limit.
func (ms *Server) pendingLimit() uint {
	switch n := ms.conf.MaxPendingPerHost; n {
	case UnlimitedPendingPerHost:
		return 0
	case 0:
		return max(1, ms.conf.MaxClients/defaultPendingShare)
	default:
		return n
	}
}

// pendingClientsLocked returns the number of connections source holds in
// admission: those of tcpClients in admission, and those closed to make room
// for a newer one whose goroutine has not ended. ms.lock must be held.
func (ms *Server) pendingClientsLocked(source string) uint {
	return ms.admittingBySource[source] + ms.evictedBySource[source]
}

// beginAdmissionLocked records that sc, a connection just admitted, is in
// admission. It starts at once while its source runs fewer than limit
// admissions, those of its connections closed to make room included (all
// when limit is 0); else it waits for its turn, which keeps the
// application's code that one source runs at once (AllowClient, the TLS
// handshake), also on goroutines that outlive their slot, within its share.
// ms.lock must be held.
func (ms *Server) beginAdmissionLocked(sc *serverConn, limit uint) {
	sc.admitting = true
	addCount(&ms.admittingBySource, sc.source)
	if limit == 0 || ms.runningBySource[sc.source]+ms.evictedBySource[sc.source] < limit {
		sc.running = true
		addCount(&ms.runningBySource, sc.source)
		return
	}
	sc.start = make(chan struct{})
	if ms.waitingBySource == nil {
		ms.waitingBySource = make(map[string][]*serverConn)
	}
	ms.waitingBySource[sc.source] = append(ms.waitingBySource[sc.source], sc)
}

// endAdmissionLocked ends the admission of sc, if it is in admission, and
// starts the next connection of its source that waits for its turn. ms.lock
// must be held.
func (ms *Server) endAdmissionLocked(sc *serverConn) {
	if !sc.admitting {
		return
	}
	sc.admitting = false
	dropCount(ms.admittingBySource, sc.source)
	if sc.running {
		sc.running = false
		dropCount(ms.runningBySource, sc.source)
	} else {
		q := ms.waitingBySource[sc.source]
		for i, w := range q {
			if w == sc {
				q = append(q[:i], q[i+1:]...)
				break
			}
		}
		if len(q) == 0 {
			delete(ms.waitingBySource, sc.source)
		} else {
			ms.waitingBySource[sc.source] = q
		}
	}
	ms.startWaitingLocked(sc.source)
}

// startWaitingLocked starts, oldest first, the connections of source that
// wait for their turn, while their source runs fewer admissions than its
// share. ms.lock must be held.
func (ms *Server) startWaitingLocked(source string) {
	limit := ms.pendingLimit()
	q := ms.waitingBySource[source]
	for len(q) > 0 && (limit == 0 || ms.runningBySource[source]+ms.evictedBySource[source] < limit) {
		sc := q[0]
		q = q[1:]
		sc.running = true
		addCount(&ms.runningBySource, source)
		close(sc.start)
	}
	if len(q) == 0 {
		delete(ms.waitingBySource, source)
	} else {
		ms.waitingBySource[source] = q
	}
}

// evictOverShareLocked makes room for a new connection, from a source below
// its share, when every MaxClients slot is taken: it removes from tcpClients
// the newest connection still waiting for its turn of the source that holds
// the most connections in admission above its share (the newest such
// connection on a tie), and returns it with the function that cancels its
// context (nil when its goroutine has not made it yet: the goroutine then
// cancels it itself), for the caller to close. A source has connections
// waiting exactly when it holds more than its share (see
// beginAdmissionLocked and startWaitingLocked); they never ran the
// application's code: the goroutine of the one removed ends as soon as its
// context does, and it is not counted after that. It returns nil when no
// source holds more than its share. ms.lock must be held.
func (ms *Server) evictOverShareLocked() (net.Conn, ConnectionID, context.CancelCauseFunc) {
	var victim *serverConn
	var most uint
	for source, q := range ms.waitingBySource {
		n := ms.pendingClientsLocked(source)
		newest := q[len(q)-1]
		if victim == nil || n > most || (n == most && newest.seq > victim.seq) {
			victim, most = newest, n
		}
	}
	if victim == nil {
		return nil, 0, nil
	}
	ms.dropPendingLocked(victim.conn)
	ms.removeTCPClientLocked(victim.conn)
	victim.evicted = true
	ms.endAdmissionLocked(victim)
	delete(ms.conns, victim.id)
	return victim.conn, victim.id, victim.cancel
}

// addCount adds one to (*counts)[key], making the map when it is nil.
func addCount(counts *map[string]uint, key string) {
	if *counts == nil {
		*counts = make(map[string]uint)
	}
	(*counts)[key]++
}

// dropCount takes one from counts[key], removing the key at zero.
func dropCount(counts map[string]uint, key string) {
	if n := counts[key]; n > 1 {
		counts[key] = n - 1
	} else {
		delete(counts, key)
	}
}

// hostClientsLocked returns the number of connections in tcpClients (those
// still in admission included) whose source is source. ms.lock must be held.
func (ms *Server) hostClientsLocked(source string) uint {
	var n uint
	for _, c := range ms.tcpClients {
		if sourceOf(c) == source {
			n++
		}
	}
	return n
}

// evictPendingTLSLocked makes room for a new connection from host when every
// MaxClients slot is taken: it removes from tcpClients one connection whose TLS
// handshake has not completed and returns it, for the caller to close; nil if
// there is none to remove. Connections that completed their handshake are
// never chosen.
//
// The victim is the oldest pending connection from the host with the most
// pending connections, so that peers that do not complete their handshakes
// mostly displace one another rather than clients from other hosts. A host
// that already has as many pending connections as any other displaces its own
// oldest one; a host with fewer displaces the oldest of a host with more.
// It also returns the victim's ConnectionID, and the function that cancels
// its context (nil when its goroutine has not made it yet: the goroutine
// then cancels it itself). The victim stays counted in evictedHandshakes
// until its goroutine ends. ms.lock must be held.
func (ms *Server) evictPendingTLSLocked(host string) (net.Conn, ConnectionID, context.CancelCauseFunc) {
	i := pickPendingVictim(ms.tlsPending, host)
	if i < 0 {
		return nil, 0, nil
	}
	victim := ms.tlsPending[i]
	id := ms.pendingIDs[victim]
	ms.dropPendingLocked(victim)
	ms.removeTCPClientLocked(victim)
	var cancel context.CancelCauseFunc
	if sc := ms.conns[id]; sc != nil {
		sc.evicted = true
		cancel = sc.cancel
		// It started its admission (see admit): out of its slot, it stays
		// counted, also against its source, until its goroutine ends.
		sc.lingering = true
		ms.evictedHandshakes++
		addCount(&ms.evictedBySource, sc.source)
		ms.endAdmissionLocked(sc)
	}
	delete(ms.conns, id)
	return victim, id, cancel
}

// errHandshakeEvicted is the cause of the context of a connection closed
// during its TLS handshake to make room for a newer one.
var errHandshakeEvicted = fmt.Errorf("%w: closed during its TLS handshake to make room for a newer connection", ErrConnectionEnded)

// pickPendingVictim returns the index in pending (oldest first) of the
// connection evictPendingTLSLocked removes for a new connection from host, -1
// if pending is empty.
func pickPendingVictim(pending []net.Conn, host string) int {
	if len(pending) == 0 {
		return -1
	}
	counts := make(map[string]int, len(pending))
	for _, c := range pending {
		counts[sourceOf(c)]++
	}
	most := 0
	for _, n := range counts {
		most = max(most, n)
	}
	target := host
	if counts[host] < most {
		// The host whose oldest pending connection is the oldest among the
		// hosts with the most of them.
		for _, c := range pending {
			if h := sourceOf(c); counts[h] == most {
				target = h
				break
			}
		}
	}
	for i, c := range pending {
		if sourceOf(c) == target {
			return i
		}
	}
	return -1
}

// removeTCPClientLocked removes conn from tcpClients, if it is there. ms.lock
// must be held.
func (ms *Server) removeTCPClientLocked(conn net.Conn) {
	for i := range ms.tcpClients {
		if ms.tcpClients[i] == conn {
			ms.tcpClients[i] = ms.tcpClients[len(ms.tcpClients)-1]
			ms.tcpClients = ms.tcpClients[:len(ms.tcpClients)-1]
			return
		}
	}
}

// handshakeDoneLocked records that the TLS handshake of sock completed, and
// replaces it with tlsSock in tcpClients and in sc. It reports false if sock
// was evicted meanwhile (it is then no longer counted, and must not be
// served). ms.lock must be held.
func (ms *Server) handshakeDoneLocked(sock net.Conn, tlsSock *tls.Conn, sc *serverConn) bool {
	if !ms.dropPendingLocked(sock) {
		return false
	}
	sc.conn = tlsSock
	ms.endAdmissionLocked(sc)
	for i := range ms.tcpClients {
		if ms.tcpClients[i] == sock {
			ms.tcpClients[i] = tlsSock
			break
		}
	}
	return true
}

// dropPendingLocked removes sock from tlsPending and reports whether it was
// there. ms.lock must be held.
func (ms *Server) dropPendingLocked(sock net.Conn) bool {
	for i, c := range ms.tlsPending {
		if c == sock {
			ms.tlsPending = append(ms.tlsPending[:i], ms.tlsPending[i+1:]...)
			delete(ms.pendingIDs, sock)
			return true
		}
	}
	return false
}

// handleTCPClient handles a single TCP client connection, whose identifier is
// id. A per-connection context is derived from the run's stop context and
// cancelled when the client disconnects, when the server stops, and when this
// function returns; it carries the connection's connState.
//
// The connection's goroutines (this one and the reader of serveConn) hold
// one count of run.wg between them, which a Shutdown called on either gives
// back (see runShare).
func (ms *Server) handleTCPClient(run *serverRun, share *runShare, sock net.Conn, id ConnectionID, sc *serverConn) {
	defer share.done()
	// A connection closed to make room for a newer one is counted until its
	// goroutine ends (see evictPendingTLSLocked).
	defer func() {
		ms.lock.Lock()
		if sc.lingering {
			ms.evictedHandshakes--
			dropCount(ms.evictedBySource, sc.source)
			ms.startWaitingLocked(sc.source)
		}
		ms.lock.Unlock()
	}()

	connCtx, connCancel := context.WithCancelCause(run.ctx)
	// A connection that ends without an earlier cause (a failed handshake,
	// one refused by ConnectionAuthorizer) ends with ErrConnectionEnded.
	defer connCancel(ErrConnectionEnded)
	ms.lock.Lock()
	sc.cancel = connCancel
	if sc.closed.Load() {
		// Closed by Server.CloseConnection before its context existed.
		connCancel(ErrConnectionClosed)
	}
	if sc.evicted {
		// Closed to make room for a newer connection before its context
		// existed.
		connCancel(errHandshakeEvicted)
	}
	ms.lock.Unlock()
	// dec holds the decision calls the connection stopped waiting for: its
	// slot is given back once they have returned.
	dec := &connDecisions{}
	st := connState{id: id, localAddr: addrString(sock.LocalAddr()), run: run, share: share, sc: sc, dec: dec}

	// The socket is closed and the connection's slot given back however this
	// goroutine ends, also when a callback on it calls runtime.Goexit (see
	// call). asking: ServerConfig.AllowClient is being asked about the
	// connection; deciding: ServerConfig.ConnectionAuthorizer is. One that
	// exits refuses it, reported as rejected.
	var tlsSock *tls.Conn
	asking, deciding := false, false
	var rejected ServerConnectionEvent
	defer func() {
		reportAsking := asking && !share.released.Load() && connCtx.Err() == nil
		if tlsSock != nil {
			_ = tlsSock.Close()
		}
		_ = sock.Close()
		if reportAsking {
			ms.reportRejected(share, sock, id, RejectNotAllowed, nil)
		}
		if deciding && !share.released.Load() {
			rejected.Err = &connNotAuthorizedError{cause: fmt.Errorf("%w: %w", errConnectionAuthorizerFailed, ErrCallbackExited)}
			ms.reportRejectedConn(share, rejected)
		}
		// A decision call the connection stopped waiting for still runs:
		// its context ends now, and the connection keeps its slot, and its
		// share of the server's cycle, until the call returns.
		connCancel(ErrConnectionEnded)
		dec.wait()
		ms.lock.Lock()
		ms.endAdmissionLocked(sc)
		ms.dropPendingLocked(sock)
		ms.removeTCPClientLocked(sock)
		if tlsSock != nil {
			ms.removeTCPClientLocked(tlsSock)
		}
		delete(ms.conns, id)
		ms.lock.Unlock()
	}()

	if sc.start != nil {
		// Its source runs its share of admissions: it waits for its turn,
		// or until it is closed (to make room for a newer connection, by
		// CloseConnection, or because the server stops).
		select {
		case <-sc.start:
		case <-connCtx.Done():
			ms.lock.Lock()
			evicted := sc.evicted
			ms.lock.Unlock()
			if evicted {
				// Reported as evicted; it ran, and runs, no application
				// code.
				return
			}
			if ms.conf.AllowClient != nil {
				// As if AllowClient had been asked: whatever it answered,
				// the connection is not served and not reported again.
				return
			}
			// On tcp+tls the handshake, with its context ended, runs no
			// callback and is reported failed, as for any connection
			// closed before its handshake began.
		}
	}

	if ms.conf.AllowClient != nil {
		// Before anything is read, while the connection holds its slot.
		asking = true
		allowed, why := ms.allowClient(sock, dec)
		asking = false
		if share.released.Load() {
			// A Shutdown called from AllowClient: no further callback.
			return
		}
		if connCtx.Err() != nil {
			// The server stopped, the application closed the connection or
			// it was closed to make room for a newer one (reported then)
			// while AllowClient was asked: whatever it answered, the
			// connection is not served and not reported again.
			return
		}
		if !allowed {
			if why != nil {
				ms.logger.Warningf("rejecting %v: not allowed: %v", sock.RemoteAddr(), why)
			} else {
				ms.logger.Warningf("rejecting %v: not allowed", sock.RemoteAddr())
			}
			_ = sock.Close()
			ms.reportRejected(share, sock, id, RejectNotAllowed, why)
			return
		}
	}
	if ms.transportType != modbusTCPOverTLS {
		// Admitted: AllowClient allowed it, or there is none.
		ms.lock.Lock()
		ms.endAdmissionLocked(sc)
		ms.lock.Unlock()
	}

	switch ms.transportType {
	case modbusTCP, modbusRTUOverTCP, modbusASCIIOverTCP:
		ms.serveConn(run, share, withConn(connCtx, st), connCancel,
			ms.newServerStream(sock), sock.RemoteAddr().String(), "")

	case modbusTCPOverTLS:
		start := time.Now()
		hs, clientRole, roleErr, err := ms.startTLS(connCtx, sock)
		tlsSock = hs
		handshakeTime := time.Since(start)
		ms.reportTLSHandshake(id, sock, tlsSock, handshakeTime, clientRole, roleErr, err)
		admitted := false
		if err == nil {
			ms.lock.Lock()
			admitted = ms.handshakeDoneLocked(sock, tlsSock, sc)
			ms.lock.Unlock()
		}
		switch {
		case err != nil:
			ms.logger.Warningf("TLS handshake with %s failed: %v",
				sock.RemoteAddr().String(), err)
		case share.released.Load():
			// A Shutdown called from OnTLSHandshake: no further callback.
		case !admitted:
			// Closed to make room for a newer connection while the
			// handshake was completing.
		default:
			// connCancel cancels the parent, and with it this context.
			st.roleErr = roleErr
			ctx := withConn(connCtx, st)
			if ms.conf.ConnectionAuthorizer != nil {
				rejected = ServerConnectionEvent{
					Kind: ServerConnectionRejected, ConnectionID: id,
					RemoteAddr: addrString(sock.RemoteAddr()), LocalAddr: st.localAddr,
					Role: clientRole, RoleErr: roleErr,
					RejectReason: RejectNotAuthorized,
				}
				deciding = true
				authErr := ms.authorizeConnection(ctx, dec, id, tlsSock, handshakeTime, clientRole, roleErr)
				deciding = false
				if share.released.Load() {
					// A Shutdown called from the authorizer: no further
					// callback, and the connection is not served.
					break
				}
				if authErr == nil && st.decisionEnded() {
					// Allowed once the server had stopped or the
					// application had closed the connection: refused.
					authErr = &connNotAuthorizedError{cause: ErrDecisionEnded}
				}
				if authErr != nil {
					ms.logger.Warningf("rejecting %v: %v", sock.RemoteAddr(), authErr)
					_ = tlsSock.Close()
					rejected.Err = authErr
					ms.reportRejectedConn(share, rejected)
					break
				}
			}
			if sc.closed.Load() {
				// Closed by Server.CloseConnection before it was served.
				break
			}
			ms.serveConn(run, share, ctx, connCancel,
				ms.newServerStream(tlsSock), sock.RemoteAddr().String(), clientRole)
		}

	default:
		ms.logger.Errorf("unimplemented transport type %v", ms.transportType)
	}
}

// serverPipelineDepth is the number of requests a client may have sent ahead of
// the one being served before the server stops reading from its socket.
const serverPipelineDepth = 16

// answeredCloseDrain bounds how long the server reads and discards what a
// client still sends after the server answered a request whose PDU length it
// rejected and half-closed the connection. Closing a socket with unread data
// makes the system send a reset, which can discard the answer at the client
// before it reads it.
const answeredCloseDrain = 100 * time.Millisecond

// serveConn serves one Modbus/TCP connection.
//
// Requests are read by a goroutine of their own and handed, in order, to the
// loop below, which dispatches them one at a time and writes the responses. The
// reader keeps watching the socket while a handler runs, which is how a client
// that disconnects is noticed: the read fails and connCtx, which the handlers
// receive, is cancelled. (A client that only shuts down its sending side cannot
// be told apart from one that left, and has the same effect.) Requests that were
// already read are still served, in order.
//
// ServerConfig.Timeout is an idle timeout: it limits how long the server waits
// for (the rest of) a request while it has none to answer. The read deadline is
// therefore armed only while no request is being served; a slow handler does
// not time out its own connection. Each response is written under a deadline of
// its own (see inttrans.TCP.WriteFrame).
//
// The reader joins share, the connection's count of run.wg. Once a Shutdown
// called on either goroutine has released share, no further request is
// dispatched and no response is written: the shutdown does not wait for this
// connection, so it must not run the application's code again after the
// callback that called Shutdown, apart from the outcome of the request that
// callback belongs to.
func (ms *Server) serveConn(run *serverRun, share *runShare, connCtx context.Context, connCancel context.CancelCauseFunc, t inttrans.ServerStream, clientAddr, clientRole string) {
	type inbound struct {
		req      *adu.Request
		txnID    uint16
		received time.Time
		// lengthErr: the transport rejected the request's MBAP length before
		// reading its PDU (inttrans.RequestLengthError); req has no payload.
		lengthErr *inttrans.RequestLengthError
	}
	// readLog: the reader never runs the application's Logger. It records
	// its entries here, at most deferred.Limit of them, dropping and counting
	// the others, and this goroutine writes them before it dispatches the
	// next request and when the connection ends.
	var readLog *deferred.Recorder
	if ms.conf.Logger != nil && !logging.IsNop(ms.conf.Logger) {
		readLog = deferred.New(ms.readLogDropped)
		t.RecordReads(func(l logging.Logger) logging.Logger { return deferred.Logger(readLog, l) })
	}
	// serial: the requests are frames of a serial line (rtuovertcp,
	// asciiovertcp), whose broadcasts (unit id 0) are not answered.
	serial := ms.transportType == modbusRTUOverTCP || ms.transportType == modbusASCIIOverTCP
	queue := make(chan inbound, serverPipelineDepth)
	quit := make(chan struct{})
	readerDone := make(chan struct{})

	// Opened before the reader starts, closed once the socket is closed and
	// the reader has ended. A Shutdown called from either callback, or from
	// any callback of the connection in between, ends its callbacks.
	st := connFrom(connCtx)
	// cause is the first reason the connection ended for, set by the reader or
	// by the loop below.
	var cause closeCause
	// badFrame is the frame the reader could not frame (an MBAP header, the
	// start of an RTU frame), written by the reader before it ends
	// (hasBadFrame), read once it has.
	var badFrame inttrans.BadFrame
	hasBadFrame := false
	// lifecycleOpened and eventOpened: OnConnectionOpened and the
	// ServerConnectionOpened event were reported (a callback that exits in
	// one of them has been told), so the close is reported to the same
	// interfaces. exited: serveConn did not return normally, because a
	// callback called runtime.Goexit; the connection is then closed with
	// CloseCallbackExited.
	lifecycleOpened, eventOpened, exited := false, false, true
	var opened time.Time
	defer func() {
		if exited {
			cause.set(CloseCallbackExited, ErrCallbackExited)
			_ = t.Close()
		}
		if share.released.Load() {
			return
		}
		if hasBadFrame && ms.violationMetrics != nil {
			reason, err := cause.get()
			if reason == CloseMalformedFrame {
				ms.reportViolation(ProtocolViolation{
					ConnectionID:    st.id,
					ClientAddr:      clientAddr,
					ClientRole:      clientRole,
					TransactionID:   badFrame.TransactionID,
					ProtocolID:      badFrame.ProtocolID,
					Length:          badFrame.Length,
					UnitID:          badFrame.UnitID,
					FunctionCode:    FunctionCode(badFrame.FunctionCode),
					HasFunctionCode: badFrame.HasFunctionCode,
					Err:             err,
					Closed:          true,
				})
				if share.released.Load() {
					return
				}
			}
		}
		reason, err := cause.get()
		if lifecycleOpened {
			ms.reportClosed(clientAddr)
			if share.released.Load() {
				return
			}
			ms.reportCloseReason(clientAddr, reason, err)
			if share.released.Load() {
				return
			}
		}
		if eventOpened {
			ms.reportServerConn(nil, ServerConnectionEvent{
				Kind: ServerConnectionClosed, ConnectionID: st.id,
				RemoteAddr: clientAddr, LocalAddr: st.localAddr,
				Role: clientRole, RoleErr: st.roleErr,
				CloseReason: reason, Err: err, Age: time.Since(opened),
			})
		}
	}()

	// Opened before the reader starts, closed once the socket is closed and
	// the reader has ended. A Shutdown called from either callback, or from
	// any callback of the connection in between, ends its callbacks.
	lifecycleOpened = true
	ms.reportOpened(clientAddr, clientRole)
	if share.released.Load() {
		_ = t.Close()
		exited = false
		return
	}
	opened = time.Now()
	eventOpened = true
	ms.reportServerConn(nil, ServerConnectionEvent{
		Kind: ServerConnectionOpened, ConnectionID: st.id,
		RemoteAddr: clientAddr, LocalAddr: st.localAddr,
		Role: clientRole, RoleErr: st.roleErr,
	})
	if share.released.Load() {
		_ = t.Close()
		exited = false
		return
	}

	// pending counts the requests read and not yet answered. It and the read
	// deadline change together, under mu. draining: the connection is being
	// closed after an answer, and the read deadline is that of the drain,
	// which the reader must not lift.
	var mu sync.Mutex
	pending := 0
	draining := false
	// The read deadline is the earliest of the limits that apply (see
	// armLocked): the idle timeout (ServerConfig.Timeout, or
	// FirstRequestTimeout until the first request has been read) while no
	// request is pending, from idleSince; and FrameTimeout from the first
	// byte of a request (frameDeadline) while one is being read (inFrame).
	// limit is the close reason of the deadline set last.
	received, inFrame := false, false
	idleSince := time.Now()
	var frameDeadline time.Time
	limit := CloseIdleTimeout
	armLocked := func() {
		if draining {
			return
		}
		var d time.Time
		limit = CloseIdleTimeout
		if pending == 0 {
			idle := ms.conf.Timeout
			if !received && ms.conf.FirstRequestTimeout > 0 {
				idle, limit = ms.conf.FirstRequestTimeout, CloseFirstRequestTimeout
			}
			d = idleSince.Add(idle)
		}
		if inFrame && (d.IsZero() || frameDeadline.Before(d)) {
			d, limit = frameDeadline, CloseFrameTimeout
		}
		_ = t.SetReadDeadline(d)
	}
	mu.Lock()
	armLocked()
	mu.Unlock()
	if ms.conf.FrameTimeout > 0 {
		t.SetOnFrameStart(func() {
			mu.Lock()
			inFrame, frameDeadline = true, time.Now().Add(ms.conf.FrameTimeout)
			armLocked()
			mu.Unlock()
		})
	}

	go func() {
		defer close(readerDone)
		defer close(queue)
		for {
			req, txnID, err := t.ReadFrame()
			var lengthErr *inttrans.RequestLengthError
			if err != nil && !errors.As(err, &lengthErr) {
				// Disconnected, idle for too long, not speaking Modbus/TCP, or
				// closed by the server.
				badFrame, hasBadFrame = t.BadFrame()
				reason, rerr := readCloseReason(run.ctx, st.sc, err)
				if reason == CloseIdleTimeout {
					// Which of the limits ran out.
					mu.Lock()
					reason = limit
					mu.Unlock()
				}
				cause.set(reason, rerr)
				connCancel(handlerCause(reason, rerr))
				return
			}
			if ms.otherUnit(req.UnitID) {
				// Another slave's frame (ServerConfig.UnitIDs): dropped
				// before it is served, as a slave on a serial line ignores
				// it (MODBUS over Serial Line V1.02, 2.2). It is not a
				// request of this server.
				ms.frameDropped(nil)
				mu.Lock()
				inFrame = false
				armLocked()
				mu.Unlock()
				continue
			}
			var readAt time.Time
			if ms.conf.PDUTap != nil {
				readAt = time.Now()
			}
			mu.Lock()
			pending++
			received, inFrame = true, false
			armLocked()
			mu.Unlock()
			select {
			case queue <- inbound{req: req, txnID: txnID, received: readAt, lengthErr: lengthErr}:
			case <-quit:
				return
			case <-connCtx.Done():
				// The server stopped, or the connection was closed: the loop
				// dispatches nothing more, and may be in a callback that ignores
				// it. The reader ends without waiting for it.
				return
			}
			if lengthErr != nil {
				// The stream is out of step: nothing after this request is
				// read. The loop below answers it and closes the connection.
				return
			}
		}
	}()

	// A callback of the loop below that calls runtime.Goexit ends it: the
	// reader is then stopped here, before the close is reported. stopped: the
	// loop ended normally and stops the reader itself.
	stopped := false
	defer func() {
		if !stopped {
			cause.set(CloseCallbackExited, ErrCallbackExited)
			connCancel(handlerCause(CloseCallbackExited, ErrCallbackExited))
			close(quit)
			_ = t.Close()
			<-readerDone
			// A goroutine that is ending runs no more of the application's
			// code: the reader's entries left are dropped and counted.
			ms.readerLogDropped.Add(uint64(readLog.Discard()))
		}
	}()

	// drainAfterAnswer: the loop ended on a request it answered and must close
	// the connection after (see answeredCloseDrain).
	drainAfterAnswer := false
	// seq numbers the requests of the connection, in the order read.
	var seq uint64
	for in := range queue {
		readLog.Flush()
		if share.released.Load() {
			break
		}
		if run.ctx.Err() != nil {
			// Stopped: a request read before the server stopped is not
			// dispatched after, as its answer could not be written.
			cause.set(CloseServerStopped, run.ctx.Err())
			break
		}
		if st.sc != nil && st.sc.closed.Load() {
			// Closed by Server.CloseConnection: nothing more is dispatched.
			cause.set(CloseByApplication, ErrConnectionClosed)
			break
		}
		seq++
		in.req.Seq, in.req.TransactionID = seq, in.txnID
		var res *adu.Response
		var closeLink bool
		if in.lengthErr != nil {
			res = ms.serveLengthError(in.req, in.txnID, st.id, clientAddr, clientRole, in.lengthErr)
			closeLink = true
		} else {
			res, closeLink = ms.serveRequest(connCtx, in.req, in.txnID, clientAddr, clientRole)
		}
		if serial && in.req.UnitID == 0 {
			// A broadcast is not answered (MODBUS over Serial Line V1.02,
			// 2.1).
			res = nil
		}
		if !share.released.Load() {
			ms.tapServerExchange(connCtx, in.req, res, clientAddr, clientRole, in.received)
		}
		if closeLink {
			cause.set(CloseProtocolError, ErrProtocolError)
		}
		if share.released.Load() {
			break
		}
		// res is nil when the handler chose not to answer (ErrNoResponse).
		// A response that could not be written, or only in part, leaves the
		// stream out of step, and a client that does not read would hold the
		// connection forever: close it. With closeLink the response is a best
		// effort before the connection is closed.
		if res != nil {
			if writeErr := t.WriteFrame(in.txnID, res); writeErr != nil {
				ms.logger.Warningf("failed to write response, closing link (client address: '%s'): %v", clientAddr, writeErr)
				reason, err := writeCloseReason(run.ctx, st.sc, writeErr)
				cause.set(reason, err)
				connCancel(handlerCause(reason, err))
				break
			}
		}
		if closeLink {
			drainAfterAnswer = res != nil
			break
		}
		mu.Lock()
		pending--
		if pending == 0 {
			idleSince = time.Now()
			armLocked()
		}
		mu.Unlock()
	}

	// The context ends with the reason the loop ended for (a request the
	// server closes the connection after, say), unless it ended before.
	connCancel(handlerCause(cause.get()))
	// Closing the socket ends the reader if it is still reading; quit ends it if
	// it is waiting to hand over a request.
	stopped = true
	close(quit)
	if drainAfterAnswer && !share.released.Load() {
		// The answer is written: half-close, so that it is followed by a FIN,
		// and read and discard what the client still sends for a short while
		// (the reader, until it stops at its next handover, then here), so
		// that closing does not reset the connection under the answer. What
		// is read is not served.
		if hc, ok := t.Conn().(interface{ CloseWrite() error }); ok {
			_ = hc.CloseWrite()
		}
		mu.Lock()
		draining = true
		_ = t.SetReadDeadline(time.Now().Add(answeredCloseDrain))
		mu.Unlock()
		<-readerDone
		_, _ = io.Copy(io.Discard, t.Conn())
	}
	_ = t.Close()
	<-readerDone
	readLog.Flush()
	exited = false
}

// closeCause records the first reason a connection ended for. It is set by the
// reader and by the serving loop of serveConn, read once both have ended.
type closeCause struct {
	mu     sync.Mutex
	reason CloseReason
	err    error
}

func (c *closeCause) set(reason CloseReason, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason == 0 {
		c.reason, c.err = reason, err
	}
}

func (c *closeCause) get() (CloseReason, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reason, c.err
}

// readCloseReason classifies err, the error that ended the reader of a
// connection of the run whose context is runCtx; sc is its entry in
// Server.conns (nil in tests that serve a bare transport).
func readCloseReason(runCtx context.Context, sc *serverConn, err error) (CloseReason, error) {
	switch {
	case runCtx.Err() != nil:
		// Shutdown cancels the run before it closes the sockets.
		return CloseServerStopped, err
	case sc != nil && sc.closed.Load():
		// CloseConnection sets closed before it closes the socket.
		return CloseByApplication, ErrConnectionClosed
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return CloseClientClosed, err
	case errors.Is(err, os.ErrDeadlineExceeded):
		return CloseIdleTimeout, err
	case errors.Is(err, ErrInvalidMBAPLength), errors.Is(err, ErrUnknownProtocolID),
		errors.Is(err, ErrBadCRC), errors.Is(err, ErrProtocolError):
		// An MBAP header, or an rtuovertcp frame, the reader cannot frame.
		return CloseMalformedFrame, err
	default:
		return CloseReadFailed, err
	}
}

// writeCloseReason classifies err, a response write that failed on a
// connection of the run whose context is runCtx; sc as for readCloseReason.
func writeCloseReason(runCtx context.Context, sc *serverConn, err error) (CloseReason, error) {
	if runCtx.Err() != nil {
		// Shutdown closed the socket under the write.
		return CloseServerStopped, err
	}
	if sc != nil && sc.closed.Load() {
		return CloseByApplication, ErrConnectionClosed
	}
	return CloseWriteFailed, err
}

// serverTransport is what handleTransport needs from a transport.
type serverTransport interface {
	ReadRequest() (*adu.Request, uint16, error)
	WriteResponse(res *adu.Response) error
	Close() error
}

// handleTransport reads requests from the transport, dispatches them to the
// appropriate handler, and writes responses, strictly one after the other. It
// is the serving loop for a transport that cannot be read while a response is
// pending. Connections (tcp, tcp+tls, rtuovertcp, asciiovertcp) are served by
// serveConn, serial lines by serveLine and datagrams by serveDatagrams; the unit tests drive the dispatch logic through this loop,
// which neither taps requests (ServerConfig.PDUTap) nor reports close reasons.
func (ms *Server) handleTransport(connCtx context.Context, t serverTransport, clientAddr string, clientRole string) {
	var seq uint64
	for {
		req, txnID, err := t.ReadRequest()
		if err != nil {
			return
		}
		seq++
		req.Seq, req.TransactionID = seq, txnID
		res, closeLink := ms.serveRequest(connCtx, req, txnID, clientAddr, clientRole)
		if res != nil {
			if writeErr := t.WriteResponse(res); writeErr != nil {
				ms.logger.Warningf("failed to write response: %v", writeErr)
			}
		}
		if closeLink {
			_ = t.Close()
			return
		}
	}
}

// serveRequest dispatches one request and returns the response to send.
// closeLink is true when the connection must be closed after res, if any, is
// written: when a handler returned ErrProtocolError (res is nil), or the
// length of the request PDU disagrees with its function code or byte count
// (res is the Illegal Data Value exception; see malformedRequestError). A
// request that is otherwise malformed is answered with Illegal Data Value and
// the connection kept. res is nil with closeLink false when the handler
// returned ErrNoResponse, or the request carried an exception function code
// (errExceptionFCRequest): nothing is sent and the connection is kept.
func (ms *Server) serveRequest(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (res *adu.Response, closeLink bool) {
	// report calls the ServerMetrics hook of the request's outcome; it is set
	// only when ms.metrics is.
	var report func(hook metricsHook, err error)
	var reqStart time.Time
	if ms.metrics != nil {
		// Every return reports the outcome to OnResponse or OnError (outcome).
		// A callback that calls runtime.Goexit ends the goroutine before: the
		// request, not answered, is then reported as an error on the way out,
		// unless a Shutdown called from the callback released the connection.
		outcome := false
		defer func() {
			if !outcome {
				if share := connFrom(ctx).share; share == nil || !share.released.Load() {
					var d time.Duration
					if !reqStart.IsZero() {
						d = time.Since(reqStart)
					}
					ms.reportMetrics(metricsOnError, req, clientAddr, d, ErrCallbackExited)
				}
			}
		}()
		report = func(hook metricsHook, err error) {
			outcome = true
			ms.reportMetrics(hook, req, clientAddr, time.Since(reqStart), err)
		}
		ms.reportMetrics(metricsOnRequest, req, clientAddr, 0, nil)
		reqStart = time.Now()
	}

	res, err := ms.safeDispatch(ctx, req, txnID, clientAddr, clientRole)

	if err == nil && res == nil {
		err = ErrServerDeviceFailure
		ms.logger.Errorf("internal server error (req: %v, res: %v, err: %v)", req, res, err)
	}
	// A response that does not fit in a frame cannot be sent: the handler returned
	// more data than the function code can carry.
	if err == nil && len(res.Payload)+2 > adu.MBAPLengthMax {
		ms.logger.Errorf("response to FC 0x%02x from %s is %d bytes long, the maximum is %d: answering with Server Device Failure",
			req.FunctionCode, clientAddr, len(res.Payload)+1, adu.MBAPLengthMax-1)
		err = ErrServerDeviceFailure
	}

	if err != nil {
		// The server's own errors are not wrapped: a type assertion, which
		// calls none of the methods of a handler's error, finds them.
		if err == ErrProtocolError {
			// A handler that returned ErrProtocolError itself.
			ms.logger.Warningf("protocol error, closing link (client address: '%s'): FC 0x%02x: %v", clientAddr, req.FunctionCode, err)
			if ms.metrics != nil {
				report(metricsOnError, err)
			}
			return nil, true
		}
		if malformed, ok := err.(*malformedRequestError); ok && malformed.closeLink && !ms.framesDelimited() {
			// A PDU whose length disagrees with its function code or byte
			// count (see malformedRequestError): answered, then closed.
			ms.logger.Warningf("protocol error, closing link (client address: '%s'): FC 0x%02x: %v: answering with Illegal Data Value", clientAddr, req.FunctionCode, err)
			if ms.metrics != nil {
				report(metricsOnError, err)
			}
			ms.reportRequestViolation(req, txnID, connFrom(ctx).id, clientAddr, clientRole, err, exIllegalDataValue, true)
			return exceptionResponse(req, txnID, exIllegalDataValue), true
		}

		if ms.metrics != nil {
			report(metricsOnError, err)
		}
		switch e := err.(type) {
		case exceptionFCRequestError:
			ms.logger.Warningf("request with exception function code 0x%02x from %s not answered", req.FunctionCode, clientAddr)
			ms.reportRequestViolation(req, txnID, connFrom(ctx).id, clientAddr, clientRole, err, 0, false)
			return nil, false
		case *malformedRequestError:
			ms.logger.Warningf("malformed FC 0x%02x request from %s (%s): answering with Illegal Data Value", req.FunctionCode, clientAddr, e.reason)
			ms.reportRequestViolation(req, txnID, connFrom(ctx).id, clientAddr, clientRole, err, exIllegalDataValue, false)
		default:
		}
		silent, code := ms.answerFor(req, clientAddr, err)
		if silent {
			return nil, false
		}
		res = exceptionResponse(req, txnID, code)
	} else if ms.metrics != nil {
		report(metricsOnResponse, nil)
	}
	return res, false
}

// framesDelimited reports whether the server's framing delimits each request
// by itself (a CRC, an LRC and its end, a datagram, a serial line's silence)
// rather than by an MBAP length, as on tcp and tcp+tls. A PDU whose length
// disagrees with its function code is then one malformed request inside a
// frame whose end is known: it is answered with Illegal Data Value and the
// next frame is read, the connection kept. On tcp and tcp+tls it means the
// stream is out of step, and the connection is closed after the answer.
func (ms *Server) framesDelimited() bool {
	return ms.transportType != modbusTCP && ms.transportType != modbusTCPOverTLS
}

// exceptionResponse is the exception response with code to req.
func exceptionResponse(req *adu.Request, txnID uint16, code ExceptionCode) *adu.Response {
	return &adu.Response{
		UnitID:        req.UnitID,
		FunctionCode:  req.FunctionCode | 0x80,
		Payload:       []byte{byte(code)},
		TransactionID: txnID,
	}
}

// serveLengthError answers a request whose MBAP length the transport rejected
// for its fixed-size function code (inttrans.RequestLengthError) before
// reading its PDU, and is followed by closing the connection. The handler is
// not called. The answer is the one the full request would have had first:
// Illegal Function when the server does not serve the function code, else
// Illegal Data Value. ServerMetrics sees the request and an error.
func (ms *Server) serveLengthError(req *adu.Request, txnID uint16, id ConnectionID, clientAddr, clientRole string, lengthErr *inttrans.RequestLengthError) *adu.Response {
	var reqStart time.Time
	if ms.metrics != nil {
		ms.reportMetrics(metricsOnRequest, req, clientAddr, 0, nil)
		reqStart = time.Now()
	}
	var err error = errPDUTrailing
	if lengthErr.Have < lengthErr.Want {
		err = errPDUTruncated
	}
	code := exIllegalDataValue
	if !ms.servesFixedLength(FunctionCode(req.FunctionCode)) {
		err, code = ErrIllegalFunction, exIllegalFunction
	}
	ms.logger.Warningf("protocol error, closing link (client address: '%s'): FC 0x%02x: %v: answering with exception %d",
		clientAddr, req.FunctionCode, lengthErr, code)
	if ms.metrics != nil {
		ms.reportMetrics(metricsOnError, req, clientAddr, time.Since(reqStart), err)
	}
	if ms.violationMetrics != nil {
		ms.reportViolation(ProtocolViolation{
			ConnectionID: id, RequestSeq: req.Seq,
			ClientAddr: clientAddr, ClientRole: clientRole,
			TransactionID: txnID, Length: adu.Uint16(lengthErr.Have + 1), UnitID: req.UnitID,
			FunctionCode: FunctionCode(req.FunctionCode), HasFunctionCode: true,
			Err: err, Exception: code, Closed: true,
		})
	}
	return exceptionResponse(req, txnID, code)
}

// metricsHook names one method of ServerMetrics.
type metricsHook uint8

const (
	metricsOnRequest metricsHook = iota
	metricsOnResponse
	metricsOnError
)

func (h metricsHook) String() string {
	switch h {
	case metricsOnRequest:
		return "OnRequest"
	case metricsOnResponse:
		return "OnResponse"
	default:
		return "OnError"
	}
}

// reportMetrics calls one ServerMetrics hook for req. It is the only place the
// server calls them. The hooks are application code running on the connection's
// goroutine, with the unit ID and function code as the client sent them: like
// safeDispatch for a handler, it calls the hook through call, which logs a
// hook that does not return normally with the stack, and the request is then
// served as if the hook had returned. ms.metrics must not be nil.
func (ms *Server) reportMetrics(hook metricsHook, req *adu.Request, clientAddr string, d time.Duration, err error) {
	fc := FunctionCode(req.FunctionCode)
	_ = ms.call("ServerMetrics."+hook.String(), func() string {
		// The message of v1.15.3, kept for log filters that match it.
		return fmt.Sprintf("panic in ServerMetrics.%s for FC 0x%02x from %s", hook, req.FunctionCode, clientAddr)
	}, func() error {
		switch hook {
		case metricsOnRequest:
			ms.metrics.OnRequest(req.UnitID, fc)
		case metricsOnResponse:
			ms.metrics.OnResponse(req.UnitID, fc, d)
		case metricsOnError:
			ms.metrics.OnError(req.UnitID, fc, d, err)
		}
		return nil
	})
}

// safeDispatch runs dispatchRequest, and with it the handler method, through
// call: a handler that does not return normally is logged with the stack, and
// the request is answered with ServerDeviceFailure.
func (ms *Server) safeDispatch(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (res *adu.Response, err error) {
	if ms.call("RequestHandler", func() string {
		// The message of v1.15.3, kept for log filters that match it.
		return fmt.Sprintf("panic in handler for FC 0x%02x from %s", req.FunctionCode, clientAddr)
	}, func() error {
		res, err = ms.dispatchRequest(ctx, req, txnID, clientAddr, clientRole)
		return nil
	}) != nil {
		return nil, ErrServerDeviceFailure
	}
	return res, err
}

// answerFor returns how the server answers a request that failed with err:
// silent when err is ErrNoResponse (nothing is sent), else with the exception
// code of err. err is usually the handler's, and errors.Is calls its methods
// (Is, Unwrap), which are the application's code: they run through call, and
// an error whose methods do not return normally is answered with
// ServerDeviceFailure.
func (ms *Server) answerFor(req *adu.Request, clientAddr string, err error) (silent bool, code ExceptionCode) {
	if ms.call("handler error", func() string {
		return fmt.Sprintf("the error of the handler for FC 0x%02x from %s did not return normally", req.FunctionCode, clientAddr)
	}, func() error {
		silent = errors.Is(err, ErrNoResponse)
		if !silent {
			code = mapErrorToExceptionCode(err)
		}
		return nil
	}) != nil {
		return false, exServerDeviceFailure
	}
	return silent, code
}

// dispatchRequest routes the request to the appropriate FC handler.
func (ms *Server) dispatchRequest(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (*adu.Response, error) {
	switch FunctionCode(req.FunctionCode) {
	case FCReadCoils, FCReadDiscreteInputs:
		return ms.handleReadBools(ctx, req, txnID, clientAddr, clientRole)
	case FCWriteSingleCoil:
		return ms.handleWriteSingleCoil(ctx, req, txnID, clientAddr, clientRole)
	case FCWriteMultipleCoils:
		return ms.handleWriteMultipleCoils(ctx, req, txnID, clientAddr, clientRole)
	case FCReadHoldingRegisters, FCReadInputRegisters:
		return ms.handleReadRegisters(ctx, req, txnID, clientAddr, clientRole)
	case FCWriteSingleRegister:
		return ms.handleWriteSingleRegister(ctx, req, txnID, clientAddr, clientRole)
	case FCWriteMultipleRegisters:
		return ms.handleWriteMultipleRegisters(ctx, req, txnID, clientAddr, clientRole)
	case FCMaskWriteRegister:
		return ms.handleMaskWriteRegister(ctx, req, txnID, clientAddr, clientRole)
	case FCReadWriteMultipleRegs:
		return ms.handleReadWriteMultipleRegisters(ctx, req, txnID, clientAddr, clientRole)
	case FCReadExceptionStatus:
		return ms.handleExceptionStatus(ctx, req, txnID, clientAddr, clientRole)
	case FCGetCommEventCounters:
		return ms.handleCommEventCounter(ctx, req, txnID, clientAddr, clientRole)
	case FCGetCommEventLog:
		return ms.handleCommEventLog(ctx, req, txnID, clientAddr, clientRole)
	case FCEncapsulatedInterface:
		return ms.handleReadDeviceIdentification(ctx, req, txnID, clientAddr, clientRole)
	case FCDiagnostics:
		return ms.handleDiagnostics(ctx, req, txnID, clientAddr, clientRole)
	case FCReportServerID:
		return ms.handleReportServerID(ctx, req, txnID, clientAddr, clientRole)
	case FCReadFileRecord:
		return ms.handleReadFileRecords(ctx, req, txnID, clientAddr, clientRole)
	case FCWriteFileRecord:
		return ms.handleWriteFileRecords(ctx, req, txnID, clientAddr, clientRole)
	case FCReadFIFOQueue:
		return ms.handleReadFIFOQueue(ctx, req, txnID, clientAddr, clientRole)
	default:
		if req.FunctionCode&0x80 != 0 {
			// An exception function code in a request: not answered (see
			// errExceptionFCRequest).
			return nil, errExceptionFCRequest
		}
		// Any other function code, vendor and user-defined ones included, is not
		// supported: it is reported like an optional handler that is not
		// implemented. The client gets an Illegal Function exception,
		// ServerMetrics an OnError.
		return nil, ErrIllegalFunction
	}
}

// startTLS performs a TLS handshake with client authentication. roleErr is
// the error of a Modbus Role extension that could not be used (clientRole is
// then empty). tlsSock is nil when the handshake could not be started.
//
// The handshake's context, which its callbacks receive
// (tls.ClientHelloInfo.Context), is ctx, the connection's, bounded by
// TLSHandshakeTimeout: it ends when the server stops, when the connection is
// closed to make room for a newer one, or by CloseConnection, and at the
// timeout.
// tlsHandshakeGrace is how long past ServerConfig.TLSHandshakeTimeout a
// handshake still runs before it is counted in TLSHandshakesPastDeadline: the
// time it takes to return once its socket is closed at the deadline.
const tlsHandshakeGrace = 100 * time.Millisecond

func (ms *Server) startTLS(ctx context.Context, tcpSock net.Conn) (
	tlsSock *tls.Conn, clientRole string, roleErr error, err error) {

	if ctx.Err() != nil {
		// Closed before the handshake began: no callback runs for it.
		err = context.Cause(ctx)
		return
	}
	deadline := time.Now().Add(ms.conf.TLSHandshakeTimeout)
	err = tcpSock.SetDeadline(deadline)
	if err != nil {
		return
	}
	hsCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	tlsSock = tls.Server(tcpSock, ms.tlsConfig)

	// At the deadline the socket is closed, so only the application's code
	// (a verification callback, the signer) keeps the handshake running past
	// it: such a handshake is counted while it runs (see
	// TLSHandshakesPastDeadline).
	var (
		pastMu         sync.Mutex
		returned, past bool
	)
	timer := time.AfterFunc(ms.conf.TLSHandshakeTimeout+tlsHandshakeGrace, func() {
		pastMu.Lock()
		if !returned {
			past = true
			ms.tlsPastDeadline.Add(1)
			ms.tlsPastDeadlineTotal.Add(1)
		}
		pastMu.Unlock()
	})
	// Deferred, so that it also runs when a callback ends the goroutine.
	defer func() {
		timer.Stop()
		pastMu.Lock()
		returned = true
		if past {
			ms.tlsPastDeadline.Add(-1)
		}
		pastMu.Unlock()
	}()

	// The handshake signs with the private key of TLSServerCert, which may be
	// the application's own crypto.Signer, and runs the callbacks
	// ServerConfig.ConfigureTLS installed.
	err = ms.call("TLS handshake", func() string {
		return fmt.Sprintf("TLS handshake with %s did not return normally", tcpSock.RemoteAddr())
	}, func() error { return tlsSock.HandshakeContext(hsCtx) })
	if err != nil {
		if hsCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			// The timeout: reported as the socket deadline reports it.
			err = fmt.Errorf("TLS handshake not completed within %v: %w", ms.conf.TLSHandshakeTimeout, os.ErrDeadlineExceeded)
		}
		return
	}

	connState := tlsSock.ConnectionState()
	if len(connState.PeerCertificates) == 0 {
		err = errors.New("no client certificate received")
		return
	}
	clientRole, roleErr = ms.extractRole(connState.PeerCertificates[0])

	// The handshake deadline must not outlive the handshake.
	err = tlsSock.SetDeadline(time.Time{})

	return
}

// extractRole looks for Modbus Role extensions in a certificate. A
// certificate with more than one, or with one that is not a DER UTF8String,
// has no role: roleErr, which wraps ErrInvalidRole, says why.
func (ms *Server) extractRole(cert *x509.Certificate) (role string, roleErr error) {
	found := false
	for _, ext := range cert.Extensions {
		if !ext.Id.Equal(modbusRoleOID) {
			continue
		}
		if found {
			ms.logger.Warning("client certificate contains more than one role OIDs")
			return "", fmt.Errorf("%w: more than one in the certificate", ErrInvalidRole)
		}
		found = true

		if len(ext.Value) < 2 || ext.Value[0] != 0x0c {
			return "", fmt.Errorf("%w: not a UTF8String", ErrInvalidRole)
		}
		rest, err := asn1.Unmarshal(ext.Value, &role)
		if err != nil {
			ms.logger.Warningf("failed to decode Modbus Role extension: %v", err)
			return "", fmt.Errorf("%w: %w", ErrInvalidRole, err)
		}
		if len(rest) > 0 {
			// The extension value is the DER encoding of one value (RFC 5280
			// section 4.1): bytes after the UTF8String make it invalid.
			ms.logger.Warningf("Modbus Role extension has %d bytes after its UTF8String", len(rest))
			return "", fmt.Errorf("%w: %d bytes after the UTF8String", ErrInvalidRole, len(rest))
		}
	}
	return role, nil
}

// Server-side response helpers.

// decodeAddrQuantity extracts address and quantity from a 4-byte payload.
func decodeAddrQuantity(payload []byte) (addr, quantity uint16, err error) {
	if err := checkPDULength(payload, 4); err != nil {
		return 0, 0, err
	}
	return bytesToUint16(BigEndian, payload[0:2]), bytesToUint16(BigEndian, payload[2:4]), nil
}

// newSuccessResponse creates a response echoing the request's unit ID and FC.
func newSuccessResponse(req *adu.Request, txnID uint16, payload []byte) *adu.Response {
	return &adu.Response{
		UnitID:        req.UnitID,
		FunctionCode:  req.FunctionCode,
		Payload:       payload,
		TransactionID: txnID,
	}
}

// newEchoAddrQuantityResponse creates a response echoing addr and quantity.
func newEchoAddrQuantityResponse(req *adu.Request, txnID uint16, addr, quantity uint16) *adu.Response {
	payload := uint16ToBytes(BigEndian, addr)
	payload = append(payload, uint16ToBytes(BigEndian, quantity)...)
	return newSuccessResponse(req, txnID, payload)
}

// handleExceptionStatus dispatches FC07 to ExceptionStatusHandler if implemented.
func (ms *Server) handleExceptionStatus(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (*adu.Response, error) {
	h, ok := ms.handler.(ExceptionStatusHandler)
	if !ok {
		return nil, ErrIllegalFunction
	}
	if err := checkPDULength(req.Payload, 0); err != nil {
		return nil, err
	}
	if ms.conf.Authorizer != nil {
		ar := newAuthorization(req, clientAddr, clientRole, AccessDiagnostic)
		if err := ms.authorize(ctx, req, ar); err != nil {
			return nil, err
		}
	}
	status, err := h.HandleExceptionStatus(ctx, &ExceptionStatusRequest{
		ClientAddr:   clientAddr,
		ClientRole:   clientRole,
		ConnectionID: connFrom(ctx).id,
		RequestSeq:   req.Seq,
		UnitID:       req.UnitID,
		FunctionCode: FunctionCode(req.FunctionCode),
	})
	if err != nil {
		return nil, err
	}
	return newSuccessResponse(req, txnID, []byte{status}), nil
}

// handleCommEventCounter dispatches FC0B to CommEventCounterHandler if implemented.
func (ms *Server) handleCommEventCounter(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (*adu.Response, error) {
	h, ok := ms.handler.(CommEventCounterHandler)
	if !ok {
		return nil, ErrIllegalFunction
	}
	if err := checkPDULength(req.Payload, 0); err != nil {
		return nil, err
	}
	if ms.conf.Authorizer != nil {
		ar := newAuthorization(req, clientAddr, clientRole, AccessDiagnostic)
		if err := ms.authorize(ctx, req, ar); err != nil {
			return nil, err
		}
	}
	cr, err := h.HandleCommEventCounter(ctx, &CommEventCounterRequest{
		ClientAddr:   clientAddr,
		ClientRole:   clientRole,
		ConnectionID: connFrom(ctx).id,
		RequestSeq:   req.Seq,
		UnitID:       req.UnitID,
		FunctionCode: FunctionCode(req.FunctionCode),
	})
	if err != nil {
		return nil, err
	}
	if cr == nil {
		ms.logger.Errorf("comm event counter handler returned nil response")
		return nil, ErrServerDeviceFailure
	}
	payload := uint16ToBytes(BigEndian, cr.Status)
	payload = append(payload, uint16ToBytes(BigEndian, cr.EventCount)...)
	return newSuccessResponse(req, txnID, payload), nil
}

// handleCommEventLog dispatches FC0C to CommEventLogHandler if implemented.
func (ms *Server) handleCommEventLog(ctx context.Context, req *adu.Request, txnID uint16, clientAddr, clientRole string) (*adu.Response, error) {
	h, ok := ms.handler.(CommEventLogHandler)
	if !ok {
		return nil, ErrIllegalFunction
	}
	if err := checkPDULength(req.Payload, 0); err != nil {
		return nil, err
	}
	if ms.conf.Authorizer != nil {
		ar := newAuthorization(req, clientAddr, clientRole, AccessDiagnostic)
		if err := ms.authorize(ctx, req, ar); err != nil {
			return nil, err
		}
	}
	cl, err := h.HandleCommEventLog(ctx, &CommEventLogRequest{
		ClientAddr:   clientAddr,
		ClientRole:   clientRole,
		ConnectionID: connFrom(ctx).id,
		RequestSeq:   req.Seq,
		UnitID:       req.UnitID,
		FunctionCode: FunctionCode(req.FunctionCode),
	})
	if err != nil {
		return nil, err
	}
	if cl == nil {
		ms.logger.Errorf("comm event log handler returned nil response")
		return nil, ErrServerDeviceFailure
	}
	// The event field holds 0-64 bytes (V1.1b3 section 6.10). A handler that
	// returns more breaks its contract: Server Device Failure, rather than a
	// log the client would read as truncated history.
	n := len(cl.Events)
	if n > maxCommEvents {
		ms.logger.Errorf("comm event log handler returned %d event bytes, at most %d fit: answering with Server Device Failure",
			n, maxCommEvents)
		return nil, ErrServerDeviceFailure
	}
	payload := []byte{byte(6 + n)}
	payload = append(payload, uint16ToBytes(BigEndian, cl.Status)...)
	payload = append(payload, uint16ToBytes(BigEndian, cl.EventCount)...)
	payload = append(payload, uint16ToBytes(BigEndian, cl.MessageCount)...)
	payload = append(payload, cl.Events...)
	return newSuccessResponse(req, txnID, payload), nil
}

// readLogDropped counts the log entries of a connection's reader dropped
// because the connection's goroutine had not written the ones before (see
// serveConn), and logs their number on that goroutine.
func (ms *Server) readLogDropped(n int) {
	ms.readerLogDropped.Add(uint64(n))
	ms.logger.Warningf("%d log entries of the connection's reader were dropped: the connection's goroutine was still in a callback", n)
}
