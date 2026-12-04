// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The decision points and facts of the server under the properties of
// otfabric/engineering policy 1.7 (SEC-R02, OBS-R02): a callback that calls
// runtime.Goexit, a decision that allows after the server stopped or the
// application closed the connection, Server.CloseConnection, what the server
// says it found on ServerConfig.Metrics, and the TLS configuration hook.

// surfaceMetrics records what the server reports about connections,
// decisions and request outcomes. Each hook may be replaced to act inside it.
type surfaceMetrics struct {
	mu        sync.Mutex
	errs      []error
	closes    []closeRecord
	conn      []ServerConnectionEvent
	decisions []AuthorizationDecisionEvent
	rejected  []RejectReason
	handshake []TLSHandshakeInfo
	opened    int
	closed    int

	onOpened  func()
	onRequest func()
}

type closeRecord struct {
	reason CloseReason
	err    error
}

func (m *surfaceMetrics) OnRequest(uint8, FunctionCode) {
	if m.onRequest != nil {
		m.onRequest()
	}
}
func (m *surfaceMetrics) OnResponse(uint8, FunctionCode, time.Duration) {}
func (m *surfaceMetrics) OnError(_ uint8, _ FunctionCode, _ time.Duration, err error) {
	m.mu.Lock()
	m.errs = append(m.errs, err)
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnConnectionRejected(_ string, r RejectReason) {
	m.mu.Lock()
	m.rejected = append(m.rejected, r)
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnConnectionOpened(string, string) {
	m.mu.Lock()
	m.opened++
	fn := m.onOpened
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}
func (m *surfaceMetrics) OnConnectionClosed(string) {
	m.mu.Lock()
	m.closed++
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnConnectionCloseReason(_ string, r CloseReason, err error) {
	m.mu.Lock()
	m.closes = append(m.closes, closeRecord{r, err})
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnServerConnection(ev ServerConnectionEvent) {
	m.mu.Lock()
	m.conn = append(m.conn, ev)
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnAuthorizationDecision(ev AuthorizationDecisionEvent) {
	m.mu.Lock()
	m.decisions = append(m.decisions, ev)
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnTLSHandshake(info TLSHandshakeInfo) {
	m.mu.Lock()
	m.handshake = append(m.handshake, info)
	m.mu.Unlock()
}
func (m *surfaceMetrics) OnAcceptError(error, time.Duration)    {}
func (m *surfaceMetrics) OnProtocolViolation(ProtocolViolation) {}

func (m *surfaceMetrics) errsSnap() []error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]error(nil), m.errs...)
}

func (m *surfaceMetrics) closesSnap() []closeRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]closeRecord(nil), m.closes...)
}

func (m *surfaceMetrics) connSnap() []ServerConnectionEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]ServerConnectionEvent(nil), m.conn...)
}

func (m *surfaceMetrics) decisionsSnap() []AuthorizationDecisionEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]AuthorizationDecisionEvent(nil), m.decisions...)
}

func (m *surfaceMetrics) rejectedSnap() []RejectReason {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]RejectReason(nil), m.rejected...)
}

func (m *surfaceMetrics) counts() (opened, closed int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opened, m.closed
}

// Every extension of ServerMetrics, so that MetricsExtensions reports all.
var (
	_ ConnectionMetrics            = (*surfaceMetrics)(nil)
	_ ConnectionLifecycleMetrics   = (*surfaceMetrics)(nil)
	_ ConnectionCloseMetrics       = (*surfaceMetrics)(nil)
	_ TLSHandshakeMetrics          = (*surfaceMetrics)(nil)
	_ AcceptErrorMetrics           = (*surfaceMetrics)(nil)
	_ ProtocolViolationMetrics     = (*surfaceMetrics)(nil)
	_ ServerConnectionMetrics      = (*surfaceMetrics)(nil)
	_ AuthorizationDecisionMetrics = (*surfaceMetrics)(nil)
)

// wantOneClose waits for the single close of m and checks its reason and
// error (unless err is nil), in both ConnectionCloseMetrics and
// ServerConnectionMetrics.
func wantOneClose(t *testing.T, m *surfaceMetrics, reason CloseReason, err error) {
	t.Helper()
	e2eEventually(t, "the close reported", func() bool {
		return len(m.closesSnap()) == 1 && len(closedEvents(m.connSnap())) == 1
	})
	got := m.closesSnap()[0]
	if got.reason != reason || (err != nil && !errors.Is(got.err, err)) {
		t.Errorf("OnConnectionCloseReason(%v, %v), want %v and an error matching %v", got.reason, got.err, reason, err)
	}
	ev := closedEvents(m.connSnap())[0]
	if ev.CloseReason != reason || (err != nil && !errors.Is(ev.Err, err)) {
		t.Errorf("ServerConnectionClosed with %v, %v; want %v and an error matching %v", ev.CloseReason, ev.Err, reason, err)
	}
	if opened, closed := m.counts(); opened != 1 || closed != 1 {
		t.Errorf("opened %d, closed %d; want one of each", opened, closed)
	}
}

func closedEvents(evs []ServerConnectionEvent) []ServerConnectionEvent {
	var out []ServerConnectionEvent
	for _, ev := range evs {
		if ev.Kind == ServerConnectionClosed {
			out = append(out, ev)
		}
	}
	return out
}

func openedID(t *testing.T, m *surfaceMetrics) ConnectionID {
	t.Helper()
	var id ConnectionID
	e2eEventually(t, "the connection opened", func() bool {
		for _, ev := range m.connSnap() {
			if ev.Kind == ServerConnectionOpened {
				id = ev.ConnectionID
				return true
			}
		}
		return false
	})
	return id
}

// readFull reads n bytes from conn within e2eWait.
func readFull(t *testing.T, conn net.Conn, n int) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(e2eWait))
	buf := make([]byte, n)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	return buf
}

// wantServedAt sends a read of one holding register on a new connection to addr
// and checks that it is answered.
func wantServedAt(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	sendReadRequest(t, conn)
	if res := readFull(t, conn, 11); res[7] != byte(FCReadHoldingRegisters) {
		t.Fatalf("response % X, want a read of one register", res)
	}
}

// dialTLSClient opens a verified tcp+tls connection to addr with the e2e
// client certificate.
func dialTLSClient(t *testing.T, addr string) *tls.Conn {
	t.Helper()
	pki := e2ePKI(t)
	conn, err := tls.Dial("tcp", addr, &tls.Config{
		Certificates: []tls.Certificate{pki.clientCert},
		RootCAs:      pki.ca.pool,
		ServerName:   "localhost",
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatalf("tls dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// --- runtime.Goexit ----------------------------------------------------------

// A handler that calls runtime.Goexit ends its connection: the request is not
// answered, the connection is reported closed with CloseCallbackExited and the
// request as an error, and its slot is given back: with MaxClients 1 the next
// client is served, and Stop returns.
func TestServerGoexit_Handler(t *testing.T) {
	dev := e2eNewDevice()
	var exit atomic.Bool
	exit.Store(true)
	dev.setHook(func(context.Context, e2eCall) error {
		if exit.Load() {
			runtime.Goexit()
		}
		return nil
	})
	m := &surfaceMetrics{}
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.MaxClients = 1
	})
	sendReadRequest(t, conn)
	wantClosedUnanswered(t, conn)
	wantOneClose(t, m, CloseCallbackExited, ErrCallbackExited)
	if errs := m.errsSnap(); len(errs) != 1 || !errors.Is(errs[0], ErrCallbackExited) {
		t.Errorf("OnError %v, want one error matching ErrCallbackExited", errs)
	}
	e2eEventually(t, "the slot given back", func() bool { return e2eServerConns(ms) == 0 })
	exit.Store(false)
	wantServedAt(t, ms.Addr().String())
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// A RequestAuthorizer that calls runtime.Goexit refuses: the handler is not
// called, the decision is reported as failed with ErrCallbackExited and no
// exception (nothing is answered), and the connection is closed with
// CloseCallbackExited.
func TestServerGoexit_RequestAuthorizer(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.MaxClients = 1
		c.Authorizer = RequestAuthorizerFunc(func(context.Context, *AuthorizationRequest) error {
			runtime.Goexit()
			return nil
		})
	})
	sendReadRequest(t, conn)
	wantClosedUnanswered(t, conn)
	wantOneClose(t, m, CloseCallbackExited, ErrCallbackExited)
	d := m.decisionsSnap()
	if len(d) != 1 || d[0].Allowed || !d[0].Failed || !errors.Is(d[0].Err, ErrCallbackExited) || d[0].Exception != 0 {
		t.Errorf("decisions %+v, want one that failed with ErrCallbackExited and no exception", d)
	}
	if dev.callCount() != 0 {
		t.Error("the handler was called")
	}
	e2eEventually(t, "the slot given back", func() bool { return e2eServerConns(ms) == 0 })
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// A ServerMetrics.OnRequest that calls runtime.Goexit: the request's outcome
// is still reported, as an error, and the connection is closed.
func TestServerGoexit_OnRequest(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{onRequest: func() { runtime.Goexit() }}
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) { c.Metrics = m })
	sendReadRequest(t, conn)
	wantClosedUnanswered(t, conn)
	wantOneClose(t, m, CloseCallbackExited, ErrCallbackExited)
	if errs := m.errsSnap(); len(errs) != 1 || !errors.Is(errs[0], ErrCallbackExited) {
		t.Errorf("OnError %v, want one error matching ErrCallbackExited", errs)
	}
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// A ConnectionLifecycleMetrics.OnConnectionOpened that calls runtime.Goexit:
// the connection is closed, and reported closed to the interfaces that were
// told it opened.
func TestServerGoexit_OnConnectionOpened(t *testing.T) {
	dev := e2eNewDevice()
	var exit atomic.Bool
	exit.Store(true)
	m := &surfaceMetrics{onOpened: func() {
		if exit.Swap(false) {
			runtime.Goexit()
		}
	}}
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.MaxClients = 1
	})
	wantClosedUnanswered(t, conn)
	e2eEventually(t, "the close reported", func() bool { return len(m.closesSnap()) == 1 })
	if got := m.closesSnap()[0]; got.reason != CloseCallbackExited {
		t.Errorf("close reason %v, want CloseCallbackExited", got.reason)
	}
	if opened, closed := m.counts(); opened != 1 || closed != 1 {
		t.Errorf("opened %d, closed %d", opened, closed)
	}
	// It exited before ServerConnectionOpened: no ServerConnectionClosed.
	if evs := m.connSnap(); len(evs) != 0 {
		t.Errorf("ServerConnectionMetrics told %+v", evs)
	}
	e2eEventually(t, "the slot given back", func() bool { return e2eServerConns(ms) == 0 })
	wantServedAt(t, ms.Addr().String())
}

// ServerConfig.AllowClient that calls runtime.Goexit refuses the connection,
// reported as RejectNotAllowed, and the server goes on accepting.
func TestServerGoexit_AllowClient(t *testing.T) {
	var exit atomic.Bool
	exit.Store(true)
	m := &surfaceMetrics{}
	ms, conn := startCallbackServer(t, e2eNewDevice(), func(c *ServerConfig) {
		c.Metrics = m
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
			if exit.Swap(false) {
				runtime.Goexit()
			}
			return true
		})
	})
	wantClosedUnanswered(t, conn)
	e2eEventually(t, "the refusal reported", func() bool { return len(m.rejectedSnap()) == 1 })
	if got := m.rejectedSnap(); got[0] != RejectNotAllowed {
		t.Errorf("rejected %v, want RejectNotAllowed", got)
	}
	wantServedAt(t, ms.Addr().String())
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

// A ConnectionAuthorizer that calls runtime.Goexit refuses the connection
// (RejectNotAuthorized, with an error matching ErrNotAuthorized and
// ErrCallbackExited) and gives its slot back.
func TestServerGoexit_ConnectionAuthorizer(t *testing.T) {
	var exit atomic.Bool
	exit.Store(true)
	m := &surfaceMetrics{}
	p := e2eStart(t, "tcp+tls", e2eNewDevice(), e2eOpts{noOpen: true, server: func(c *ServerConfig) {
		c.Metrics = m
		c.MaxClients = 1
		c.ConnectionAuthorizer = ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error {
			if exit.Swap(false) {
				runtime.Goexit()
			}
			return nil
		})
	}})
	conn := dialTLSClient(t, p.hostPort)
	_ = conn.SetReadDeadline(time.Now().Add(e2eWait))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("read %d bytes, %v; want the connection closed", n, err)
	}
	// ConnectionMetrics is told first, then ServerConnectionMetrics, on the
	// connection's goroutine: wait for both.
	e2eEventually(t, "the refusal reported", func() bool {
		return len(m.rejectedSnap()) == 1 && len(m.connSnap()) == 1
	})
	if got := m.rejectedSnap(); got[0] != RejectNotAuthorized {
		t.Errorf("rejected %v, want RejectNotAuthorized", got)
	}
	evs := m.connSnap()
	if len(evs) != 1 || evs[0].Kind != ServerConnectionRejected ||
		!errors.Is(evs[0].Err, ErrNotAuthorized) || !errors.Is(evs[0].Err, ErrCallbackExited) {
		t.Errorf("ServerConnectionMetrics told %+v", evs)
	}
	e2eEventually(t, "the slot given back", func() bool { return p.conns() == 0 })
	if err := p.client.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := p.client.ReadHoldingRegister(t.Context(), e2eUnit, 1); err != nil {
		t.Fatalf("read after the refusal: %v", err)
	}
}

// --- decisions that end ------------------------------------------------------

// A RequestAuthorizer that allows once the server has stopped has refused:
// the handler is not called, and the decision is reported as refused with
// ErrDecisionEnded.
func TestServerLateDecision_RequestAuthorizer(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	asked := make(chan struct{})
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.Authorizer = RequestAuthorizerFunc(func(ctx context.Context, _ *AuthorizationRequest) error {
			close(asked)
			<-ctx.Done()
			return nil
		})
	})
	if _, err := conn.Write(rawRequestFrame(1, e2eUnit, byte(FCWriteSingleRegister), u16(7, 0xBEEF))); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-asked
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if dev.callCount() != 0 {
		t.Fatal("the write reached the handler after Stop")
	}
	d := m.decisionsSnap()
	if len(d) != 1 || d[0].Allowed || d[0].Failed || !errors.Is(d[0].Err, ErrDecisionEnded) {
		t.Errorf("decisions %+v, want one refused with ErrDecisionEnded", d)
	}
}

// A ConnectionAuthorizer that allows once the server has stopped has refused:
// the connection is not served, and a write the client sent meanwhile is not
// executed.
func TestServerLateDecision_ConnectionAuthorizer(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	asked := make(chan struct{})
	p := e2eStart(t, "tcp+tls", dev, e2eOpts{noOpen: true, server: func(c *ServerConfig) {
		c.Metrics = m
		c.ConnectionAuthorizer = ConnectionAuthorizerFunc(func(ctx context.Context, _ TLSHandshakeInfo) error {
			close(asked)
			<-ctx.Done()
			return nil
		})
	}})
	conn := dialTLSClient(t, p.hostPort)
	if _, err := conn.Write(rawRequestFrame(1, e2eUnit, byte(FCWriteSingleRegister), u16(7, 0xBEEF))); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-asked
	if err := mustReturn(t, "Stop", p.server.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if dev.callCount() != 0 {
		t.Fatal("the write was executed on a connection allowed after Stop")
	}
	evs := m.connSnap()
	if len(evs) != 1 || evs[0].Kind != ServerConnectionRejected || evs[0].RejectReason != RejectNotAuthorized ||
		!errors.Is(evs[0].Err, ErrDecisionEnded) || !errors.Is(evs[0].Err, ErrNotAuthorized) {
		t.Errorf("ServerConnectionMetrics told %+v, want one rejection matching ErrDecisionEnded", evs)
	}
	if opened, _ := m.counts(); opened != 0 {
		t.Errorf("the connection was reported opened")
	}
}

// Requests a client sent ahead are not dispatched once the server has
// stopped: the handler in progress ends, the write queued behind it is not
// executed. The first request is left unanswered (ErrNoResponse), so that no
// failed write ends the loop first.
func TestServerStop_QueuedRequestsNotDispatched(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	started := make(chan struct{})
	var once sync.Once
	dev.setHook(func(ctx context.Context, c e2eCall) error {
		if c.FC == FCReadHoldingRegisters {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return ErrNoResponse
		}
		return nil
	})
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) { c.Metrics = m })
	sendReadRequest(t, conn)
	if _, err := conn.Write(rawRequestFrame(2, e2eUnit, byte(FCWriteSingleRegister), u16(7, 0xBEEF))); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-started
	// Let the reader queue the write.
	time.Sleep(50 * time.Millisecond)
	if err := mustReturn(t, "Stop", ms.Stop); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if n := dev.callCount(); n != 1 {
		t.Fatalf("%d handler calls, want only the read in progress", n)
	}
	wantOneClose(t, m, CloseServerStopped, nil)
}

// --- Server.CloseConnection --------------------------------------------------

// CloseConnection ends a connection the server serves: the client sees it
// closed, the close is reported with CloseByApplication and
// ErrConnectionClosed, and the ID is gone afterwards.
func TestServerCloseConnection(t *testing.T) {
	m := &surfaceMetrics{}
	ms, conn := startCallbackServer(t, e2eNewDevice(), func(c *ServerConfig) { c.Metrics = m })
	sendReadRequest(t, conn)
	readFull(t, conn, 11)
	id := openedID(t, m)
	if ms.CloseConnection(id + 1000) {
		t.Error("CloseConnection of an unknown ID reported true")
	}
	if !ms.CloseConnection(id) {
		t.Fatal("CloseConnection reported false for a connection being served")
	}
	wantClosedUnanswered(t, conn)
	wantOneClose(t, m, CloseByApplication, ErrConnectionClosed)
	e2eEventually(t, "the entry removed", func() bool { return !ms.CloseConnection(id) })
	wantServedAt(t, ms.Addr().String())
}

// A RequestAuthorizer that closes its request's connection and allows has
// refused: the handler is not called.
func TestServerCloseConnection_FromAuthorizer(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	var ms *Server
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.Authorizer = RequestAuthorizerFunc(func(_ context.Context, r *AuthorizationRequest) error {
			if !ms.CloseConnection(r.ConnectionID) {
				t.Error("CloseConnection reported false from the authorizer")
			}
			return nil
		})
	})
	if _, err := conn.Write(rawRequestFrame(1, e2eUnit, byte(FCWriteSingleRegister), u16(7, 0xBEEF))); err != nil {
		t.Fatalf("write: %v", err)
	}
	wantClosedUnanswered(t, conn)
	wantOneClose(t, m, CloseByApplication, ErrConnectionClosed)
	if dev.callCount() != 0 {
		t.Fatal("the handler was called for a request whose connection the authorizer closed")
	}
	d := m.decisionsSnap()
	if len(d) != 1 || d[0].Allowed || !errors.Is(d[0].Err, ErrDecisionEnded) {
		t.Errorf("decisions %+v, want one refused with ErrDecisionEnded", d)
	}
}

// CloseConnection while a handler runs: the handler's context is cancelled,
// and a write the client sent ahead is not dispatched.
func TestServerCloseConnection_QueuedNotDispatched(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	started := make(chan struct{})
	cancelled := make(chan struct{})
	var once sync.Once
	dev.setHook(func(ctx context.Context, c e2eCall) error {
		if c.FC == FCReadHoldingRegisters {
			once.Do(func() { close(started) })
			select {
			case <-ctx.Done():
				close(cancelled)
			case <-time.After(e2eWait):
			}
			// Unanswered: no failed write ends the loop first.
			return ErrNoResponse
		}
		return nil
	})
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) { c.Metrics = m })
	sendReadRequest(t, conn)
	if _, err := conn.Write(rawRequestFrame(2, e2eUnit, byte(FCWriteSingleRegister), u16(7, 0xBEEF))); err != nil {
		t.Fatalf("write: %v", err)
	}
	<-started
	time.Sleep(50 * time.Millisecond)
	if !ms.CloseConnection(openedID(t, m)) {
		t.Fatal("CloseConnection reported false")
	}
	select {
	case <-cancelled:
	case <-time.After(e2eWait):
		t.Fatal("the handler's context was not cancelled")
	}
	wantOneClose(t, m, CloseByApplication, ErrConnectionClosed)
	if n := dev.callCount(); n != 1 {
		t.Fatalf("%d handler calls, want only the read in progress", n)
	}
}

// CloseConnection while the ConnectionAuthorizer decides: the connection is
// refused whatever the authorizer returns, and never served.
func TestServerCloseConnection_DuringConnectionAuthorizer(t *testing.T) {
	m := &surfaceMetrics{}
	ids := make(chan ConnectionID, 1)
	release := make(chan struct{})
	p := e2eStart(t, "tcp+tls", e2eNewDevice(), e2eOpts{noOpen: true, server: func(c *ServerConfig) {
		c.Metrics = m
		c.ConnectionAuthorizer = ConnectionAuthorizerFunc(func(_ context.Context, info TLSHandshakeInfo) error {
			ids <- info.ConnectionID
			<-release
			return nil
		})
	}})
	conn := dialTLSClient(t, p.hostPort)
	id := <-ids
	if !p.server.CloseConnection(id) {
		t.Fatal("CloseConnection reported false during the authorizer")
	}
	close(release)
	_ = conn.SetReadDeadline(time.Now().Add(e2eWait))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("read %d bytes, %v; want the connection closed", n, err)
	}
	e2eEventually(t, "the refusal reported", func() bool { return len(m.connSnap()) == 1 })
	evs := m.connSnap()
	if evs[0].Kind != ServerConnectionRejected || evs[0].RejectReason != RejectNotAuthorized || !errors.Is(evs[0].Err, ErrDecisionEnded) {
		t.Errorf("ServerConnectionMetrics told %+v", evs)
	}
	if opened, _ := m.counts(); opened != 0 {
		t.Error("the connection was reported opened")
	}
}

// --- bounds of a decision ----------------------------------------------------

// A ConnectionAuthorizer that blocks holds the connection's MaxClients slot
// and its per-host count, and the connection is not evicted for a newer one:
// what ServerConfig.ConnectionAuthorizer documents.
func TestServerConnectionAuthorizer_BlockingHoldsSlot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mut    func(*ServerConfig)
		reason RejectReason
	}{
		{"MaxClients", func(c *ServerConfig) { c.MaxClients = 1 }, RejectMaxClients},
		{"MaxClientsPerHost", func(c *ServerConfig) { c.MaxClientsPerHost = 1 }, RejectPerHostLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &surfaceMetrics{}
			asked := make(chan struct{}, 4)
			release := make(chan struct{})
			p := e2eStart(t, "tcp+tls", e2eNewDevice(), e2eOpts{noOpen: true, server: func(c *ServerConfig) {
				c.Metrics = m
				tc.mut(c)
				c.ConnectionAuthorizer = ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error {
					asked <- struct{}{}
					<-release
					return nil
				})
			}})
			first := dialTLSClient(t, p.hostPort)
			<-asked
			second, err := net.Dial("tcp", p.hostPort)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer func() { _ = second.Close() }()
			e2eEventually(t, "the second connection refused", func() bool { return len(m.rejectedSnap()) == 1 })
			if got := m.rejectedSnap()[0]; got != tc.reason {
				t.Errorf("second connection %v, want %v", got, tc.reason)
			}
			close(release)
			if _, err := first.Write(rawRequestFrame(1, e2eUnit, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatalf("write: %v", err)
			}
			if res := readFull(t, first, 11); res[7] != byte(FCReadHoldingRegisters) {
				t.Fatalf("response % X", res)
			}
		})
	}
}

// ServerConfig.AllowClient that allows a connection once the server has
// stopped: the connection is not served.
func TestServerAllowClient_AfterStopNotServed(t *testing.T) {
	dev := e2eNewDevice()
	m := &surfaceMetrics{}
	asked := make(chan struct{})
	release := make(chan struct{})
	ms, conn := startCallbackServer(t, dev, func(c *ServerConfig) {
		c.Metrics = m
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
			close(asked)
			<-release
			return true
		})
	})
	sendReadRequest(t, conn)
	<-asked
	stopped := make(chan error, 1)
	go func() { stopped <- ms.Stop() }()
	e2eEventually(t, "the server stopped", func() bool {
		ms.lock.Lock()
		defer ms.lock.Unlock()
		return !ms.started
	})
	close(release)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(e2eWait):
		t.Fatal("Stop did not return")
	}
	wantClosedUnanswered(t, conn)
	if dev.callCount() != 0 {
		t.Error("the request was served")
	}
	if opened, _ := m.counts(); opened != 0 {
		t.Error("the connection was reported opened")
	}
}

// --- what the server found ----------------------------------------------------

// wrappedServerMetrics wraps a ServerMetrics and forwards only its three
// methods: the extensions of the value it wraps are hidden.
type wrappedServerMetrics struct{ ServerMetrics }

func TestServerMetricsExtensions(t *testing.T) {
	all := ServerMetricsExtensions{true, true, true, true, true, true, true, true}
	for _, tc := range []struct {
		name    string
		metrics ServerMetrics
		want    ServerMetricsExtensions
	}{
		{"none", nil, ServerMetricsExtensions{}},
		{"all", &surfaceMetrics{}, all},
		{"wrapped", wrappedServerMetrics{&surfaceMetrics{}}, ServerMetricsExtensions{}},
		{"lifecycle", &lifecycleMetrics{}, ServerMetricsExtensions{ConnectionMetrics: true, ConnectionLifecycleMetrics: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", Metrics: tc.metrics}, e2eNewDevice())
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			if got := ms.MetricsExtensions(); got != tc.want {
				t.Errorf("MetricsExtensions() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// clientSurfaceMetrics implements ClientMetrics and every extension.
type clientSurfaceMetrics struct{ countingServerMetricsClient }

func (clientSurfaceMetrics) OnAttempt(uint8, FunctionCode, int, time.Duration, error) {}
func (clientSurfaceMetrics) OnRetryDial(int, time.Duration, error)                    {}
func (clientSurfaceMetrics) OnClientConnection(ClientConnectionEvent)                 {}
func (clientSurfaceMetrics) OnTLSHandshake(TLSHandshakeInfo)                          {}
func (clientSurfaceMetrics) OnResponseAnomaly(ResponseAnomaly)                        {}

var (
	_ AttemptMetrics          = clientSurfaceMetrics{}
	_ ClientConnectionMetrics = clientSurfaceMetrics{}
	_ TLSHandshakeMetrics     = clientSurfaceMetrics{}
	_ ResponseAnomalyMetrics  = clientSurfaceMetrics{}
)

type wrappedClientMetrics struct{ ClientMetrics }

func TestClientInfo_MetricsExtensions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		metrics ClientMetrics
		want    ClientMetricsExtensions
	}{
		{"none", nil, ClientMetricsExtensions{}},
		{"all", clientSurfaceMetrics{}, ClientMetricsExtensions{true, true, true, true}},
		{"wrapped", wrappedClientMetrics{clientSurfaceMetrics{}}, ClientMetricsExtensions{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(Config{URL: "tcp://127.0.0.1:502", Metrics: tc.metrics})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if got := c.Info().MetricsExtensions; got != tc.want {
				t.Errorf("Info().MetricsExtensions = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// --- AllowClient that ends its goroutine --------------------------------------

// shutdownOnReject is surfaceMetrics whose OnConnectionRejected calls
// Shutdown on the server it is given.
type shutdownOnReject struct {
	*surfaceMetrics
	srv      atomic.Pointer[Server]
	shutdown chan error
}

func (m *shutdownOnReject) OnConnectionRejected(addr string, r RejectReason) {
	m.surfaceMetrics.OnConnectionRejected(addr, r)
	m.shutdown <- m.srv.Load().Shutdown(context.Background())
}

// An AllowClient that calls Shutdown and then runtime.Goexit stops the
// server: the connection it was asked about is closed and nothing is
// reported for it.
func TestServerGoexit_AllowClientAfterShutdown(t *testing.T) {
	var srv atomic.Pointer[Server]
	ready := make(chan struct{})
	shutdown := make(chan error, 1)
	m := &surfaceMetrics{}
	ms, conn := startCallbackServer(t, e2eNewDevice(), func(c *ServerConfig) {
		c.Metrics = m
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
			<-ready
			shutdown <- srv.Load().Shutdown(context.Background())
			runtime.Goexit()
			return true
		})
	})
	srv.Store(ms)
	close(ready)
	if err := <-shutdown; err != nil {
		t.Fatalf("Shutdown from AllowClient: %v", err)
	}
	wantClosedUnanswered(t, conn)
	if got := m.rejectedSnap(); len(got) != 0 {
		t.Errorf("rejected %v, want nothing after the shutdown", got)
	}
	if _, err := net.DialTimeout("tcp", ms.Addr().String(), time.Second); err == nil {
		t.Error("the server accepts after the shutdown")
	}
}

// The goroutine of a connection whose AllowClient called runtime.Goexit
// reports the refusal as it ends; a Shutdown from that report stops the
// server.
func TestServerGoexit_AllowClientShutdownOnReport(t *testing.T) {
	m := &shutdownOnReject{surfaceMetrics: &surfaceMetrics{}, shutdown: make(chan error, 1)}
	ready := make(chan struct{})
	ms, conn := startCallbackServer(t, e2eNewDevice(), func(c *ServerConfig) {
		c.Metrics = m
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
			<-ready
			runtime.Goexit()
			return true
		})
	})
	m.srv.Store(ms)
	close(ready)
	select {
	case err := <-m.shutdown:
		if err != nil {
			t.Fatalf("Shutdown from OnConnectionRejected: %v", err)
		}
	case <-time.After(e2eWait):
		t.Fatal("the refusal was not reported")
	}
	wantClosedUnanswered(t, conn)
	if got := m.rejectedSnap(); len(got) != 1 || got[0] != RejectNotAllowed {
		t.Errorf("rejected %v, want RejectNotAllowed once", got)
	}
}

// A Stop that began while AllowClient was running is not undone by a Goexit
// in it: Stop returns.
func TestServerGoexit_AllowClientDuringStop(t *testing.T) {
	entered := make(chan struct{})
	exit := make(chan struct{})
	ms, conn := startCallbackServer(t, e2eNewDevice(), func(c *ServerConfig) {
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool {
			close(entered)
			<-exit
			runtime.Goexit()
			return true
		})
	})
	<-entered
	stopped := make(chan error, 1)
	go func() { stopped <- ms.Stop() }()
	e2eEventually(t, "Stop begun", func() bool {
		ms.lock.Lock()
		defer ms.lock.Unlock()
		return !ms.started
	})
	close(exit)
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(e2eWait):
		t.Fatal("Stop did not return")
	}
	wantClosedUnanswered(t, conn)
}

// A connection that Server.CloseConnection closed after its handshake and
// before it was served (here from TLSHandshakeMetrics.OnTLSHandshake, with no
// ConnectionAuthorizer) is not served: no request reaches a handler.
func TestServerCloseConnection_BeforeServed(t *testing.T) {
	dev := e2eNewDevice()
	m := &closeOnHandshake{surfaceMetrics: &surfaceMetrics{}, closed: make(chan bool, 1)}
	p := e2eStart(t, "tcp+tls", dev, e2eOpts{noOpen: true, server: func(c *ServerConfig) {
		c.Metrics = m
	}})
	m.srv.Store(p.server)
	conn := dialTLSClient(t, p.hostPort)
	select {
	case ok := <-m.closed:
		if !ok {
			t.Fatal("CloseConnection: false for the connection in its handshake report")
		}
	case <-time.After(e2eWait):
		t.Fatal("the handshake was not reported")
	}
	_, _ = conn.Write(rawRequestFrame(1, e2eUnit, byte(FCReadHoldingRegisters), u16(0, 1)))
	_ = conn.SetReadDeadline(time.Now().Add(e2eWait))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("read %d bytes, %v; want the connection closed", n, err)
	}
	e2eEventually(t, "the slot given back", func() bool { return p.conns() == 0 })
	if n := dev.callCount(); n != 0 {
		t.Errorf("%d requests reached a handler", n)
	}
	if opened, _ := m.counts(); opened != 0 {
		t.Errorf("opened %d, want 0", opened)
	}
}

// closeOnHandshake is surfaceMetrics whose OnTLSHandshake closes the
// connection it reports.
type closeOnHandshake struct {
	*surfaceMetrics
	srv    atomic.Pointer[Server]
	closed chan bool
}

func (m *closeOnHandshake) OnTLSHandshake(info TLSHandshakeInfo) {
	m.surfaceMetrics.OnTLSHandshake(info)
	m.closed <- m.srv.Load().CloseConnection(info.ConnectionID)
}
