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

	"github.com/otfabric/go-modbus/internal/adu"
)

// This file covers what a handler learns about its request and its context
// since v1.25.0: the ConnectionID and RequestSeq of every request struct, the
// cause of a cancelled handler context, and DecisionEnded.

// requestKey is the ConnectionID and RequestSeq a handler method saw.
type requestKey struct {
	id  ConnectionID
	seq uint64
}

// keyHandler records the identity of every request it is called with, for
// each handler method, and refuses each with Illegal Data Address: the
// identity is in the request whatever the handler answers.
type keyHandler struct {
	mu   sync.Mutex
	seen map[FunctionCode]requestKey
}

func (h *keyHandler) see(fc FunctionCode, id ConnectionID, seq uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = make(map[FunctionCode]requestKey)
	}
	h.seen[fc] = requestKey{id, seq}
	return ErrIllegalDataAddress
}

func (h *keyHandler) HandleCoils(_ context.Context, r *CoilsRequest) ([]bool, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleDiscreteInputs(_ context.Context, r *DiscreteInputsRequest) ([]bool, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleHoldingRegisters(_ context.Context, r *HoldingRegistersRequest) ([]uint16, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleInputRegisters(_ context.Context, r *InputRegistersRequest) ([]uint16, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleMaskWrite(_ context.Context, r *MaskWriteRequest) error {
	return h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleReadWriteRegisters(_ context.Context, r *ReadWriteRegistersRequest) ([]uint16, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleExceptionStatus(_ context.Context, r *ExceptionStatusRequest) (uint8, error) {
	return 0, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleCommEventCounter(_ context.Context, r *CommEventCounterRequest) (*CommEventCounterResponse, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleCommEventLog(_ context.Context, r *CommEventLogRequest) (*CommEventLogResponse, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleDeviceIdentification(_ context.Context, r *DeviceIdentificationRequest) (*DeviceIdentificationResponse, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleDiagnostics(_ context.Context, r *DiagnosticsRequest) ([]byte, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleReportServerID(_ context.Context, r *ReportServerIDRequest) ([]byte, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleReadFileRecords(_ context.Context, r *ReadFileRecordsRequest) ([][]uint16, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleWriteFileRecords(_ context.Context, r *WriteFileRecordsRequest) error {
	return h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

func (h *keyHandler) HandleReadFIFOQueue(_ context.Context, r *FIFOQueueRequest) ([]uint16, error) {
	return nil, h.see(r.FunctionCode, r.ConnectionID, r.RequestSeq)
}

// keyRequests is one valid request of every function code a handler method
// serves, each of the request structs at least once.
var keyRequests = []struct {
	fc      FunctionCode
	payload []byte
}{
	{FCReadCoils, u16(0, 1)},
	{FCReadDiscreteInputs, u16(0, 1)},
	{FCReadHoldingRegisters, u16(0, 1)},
	{FCReadInputRegisters, u16(0, 1)},
	{FCWriteSingleCoil, u16(0, 0xFF00)},
	{FCWriteSingleRegister, u16(0, 1)},
	{FCWriteMultipleCoils, append(u16(0, 1), 1, 1)},
	{FCWriteMultipleRegisters, append(append(u16(0, 1), 2), u16(5)...)},
	{FCMaskWriteRegister, u16(0, 0xFFFF, 0)},
	{FCReadWriteMultipleRegs, append(append(u16(0, 1, 0, 1), 2), u16(7)...)},
	{FCReadExceptionStatus, nil},
	{FCGetCommEventCounters, nil},
	{FCGetCommEventLog, nil},
	{FCEncapsulatedInterface, []byte{byte(MEIReadDeviceIdentification), byte(DeviceIDBasic), 0x00}},
	{FCDiagnostics, u16(0x0000, 0x1234)},
	{FCReportServerID, nil},
	{FCReadFileRecord, append([]byte{7, 6}, u16(1, 0, 1)...)},
	{FCWriteFileRecord, append([]byte{9, 6}, u16(1, 0, 1, 5)...)},
	{FCReadFIFOQueue, u16(0)},
}

// Every request struct carries the ConnectionID of the connection's context
// and the RequestSeq the serving loop gave the request.
func TestHandlerRequestIdentity_EveryRequestStruct(t *testing.T) {
	h := &keyHandler{}
	ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", Logger: NopLogger()}, h)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withConn(context.Background(), connState{id: 42})
	for i, r := range keyRequests {
		seq := uint64(100 + i)
		req := &adu.Request{UnitID: 1, FunctionCode: byte(r.fc), Payload: r.payload, Seq: seq}
		res, _ := ms.serveRequest(ctx, req, 1, "192.0.2.1:502", "")
		if res == nil || res.FunctionCode != byte(r.fc)|0x80 || res.Payload[0] != byte(exIllegalDataAddress) {
			t.Errorf("%v: response %+v, want the handler's Illegal Data Address", r.fc, res)
		}
		if got, want := h.seen[r.fc], (requestKey{42, seq}); got != want {
			t.Errorf("%v: handler saw %+v, want %+v", r.fc, got, want)
		}
	}
	if len(h.seen) != len(keyRequests) {
		t.Errorf("%d function codes reached a handler, want %d", len(h.seen), len(keyRequests))
	}
}

// Over tcp and tcp+tls, the identity a handler sees is the one the server's
// own reports give the same request: the decision of the Authorizer and the
// PDU exchange, and the connection of ServerConnectionMetrics.
func TestHandlerRequestIdentity_JoinsServerReports(t *testing.T) {
	for _, kind := range []string{"tcp", "tcp+tls"} {
		t.Run(kind, func(t *testing.T) {
			var mu sync.Mutex
			var handled []requestKey
			h := &fnHandler{holding: func(r *HoldingRegistersRequest) ([]uint16, error) {
				mu.Lock()
				handled = append(handled, requestKey{r.ConnectionID, r.RequestSeq})
				mu.Unlock()
				return make([]uint16, r.Quantity), nil
			}}
			r := &decisionRecorder{}
			p := e2eStart(t, kind, h, e2eOpts{server: func(c *ServerConfig) {
				c.Metrics = r
				c.PDUTap = r
				c.Authorizer = RequestAuthorizerFunc(func(context.Context, *AuthorizationRequest) error { return nil })
			}})
			for range 3 {
				if _, err := p.client.ReadHoldingRegisters(t.Context(), e2eUnit, 0, 2); err != nil {
					t.Fatalf("read: %v", err)
				}
			}
			e2eEventually(t, "three exchanges", func() bool { _, _, _, ex := r.snapshot(); return len(ex) == 3 })
			_, ds, _, ex := r.snapshot()
			mu.Lock()
			defer mu.Unlock()
			if len(handled) != 3 || len(ds) != 3 {
				t.Fatalf("handled %v, decisions %d: want 3 each", handled, len(ds))
			}
			for i, k := range handled {
				if k.id == 0 || k.seq != uint64(i+1) {
					t.Errorf("request %d: handler saw %+v, want a connection and sequence %d", i, k, i+1)
				}
				if d := ds[i].Request; d.ConnectionID != k.id || d.RequestSeq != k.seq {
					t.Errorf("request %d: decision %v/%v, handler %+v", i, d.ConnectionID, d.RequestSeq, k)
				}
				if ex[i].ConnectionID != k.id || ex[i].RequestSeq != k.seq {
					t.Errorf("request %d: exchange %v/%v, handler %+v", i, ex[i].ConnectionID, ex[i].RequestSeq, k)
				}
			}
		})
	}
}

// ctxRecord is what a handler saw of its context once it was cancelled.
type ctxRecord struct {
	err, cause, ended error
}

// causeHandler answers FC03 after its context is cancelled, and reports
// the request (entered) and what it saw of the context (done). With
// waitEnded it waits, after the cancellation, for DecisionEnded to report an
// event, as a handler waits for a decision that comes back late.
type causeHandler struct {
	entered   chan *HoldingRegistersRequest
	cancelled chan struct{}
	done      chan ctxRecord
	waitEnded bool
}

func newCauseHandler() *causeHandler {
	return &causeHandler{
		entered:   make(chan *HoldingRegistersRequest, 1),
		cancelled: make(chan struct{}, 1),
		done:      make(chan ctxRecord, 1),
	}
}

func (h *causeHandler) HandleCoils(context.Context, *CoilsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}

func (h *causeHandler) HandleDiscreteInputs(context.Context, *DiscreteInputsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}

func (h *causeHandler) HandleInputRegisters(context.Context, *InputRegistersRequest) ([]uint16, error) {
	return nil, ErrIllegalFunction
}

func (h *causeHandler) HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) ([]uint16, error) {
	h.entered <- req
	<-ctx.Done()
	h.cancelled <- struct{}{}
	if h.waitEnded {
		deadline := time.Now().Add(e2eWait)
		for DecisionEnded(ctx) == nil && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	h.done <- ctxRecord{err: ctx.Err(), cause: context.Cause(ctx), ended: DecisionEnded(ctx)}
	return make([]uint16, req.Quantity), nil
}

// dialKind opens a raw connection of kind to the server, verified on tcp+tls.
func dialKind(t *testing.T, kind string, ms *Server) net.Conn {
	t.Helper()
	if kind == "tcp+tls" {
		return dialTLSClient(t, ms.tcpListener.Addr().String())
	}
	return dialRaw(t, ms)
}

func waitRecord(t *testing.T, h *causeHandler) ctxRecord {
	t.Helper()
	select {
	case rec := <-h.done:
		return rec
	case <-time.After(e2eWait):
		t.Fatal("the handler's context was not cancelled")
		return ctxRecord{}
	}
}

func waitEntered(t *testing.T, h *causeHandler) *HoldingRegistersRequest {
	t.Helper()
	select {
	case req := <-h.entered:
		return req
	case <-time.After(e2eWait):
		t.Fatal("the handler was not called")
		return nil
	}
}

// The cause of a cancelled handler context names the event that cancelled
// it first, and DecisionEnded the events that end a decision, over tcp and
// tcp+tls: a stop, a CloseConnection, a client that left, and a client that
// left before the server stopped.
func TestHandlerContextCause(t *testing.T) {
	for _, kind := range []string{"tcp", "tcp+tls"} {
		t.Run(kind+"/stop", func(t *testing.T) {
			h := newCauseHandler()
			p := e2eStart(t, kind, h, e2eOpts{noOpen: true})
			conn := dialKind(t, kind, p.server)
			if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatal(err)
			}
			waitEntered(t, h)
			go func() { _ = p.server.Stop() }()
			rec := waitRecord(t, h)
			if !errors.Is(rec.err, context.Canceled) || rec.cause != ErrServerStopped || rec.ended != ErrServerStopped {
				t.Errorf("got %+v, want context.Canceled, cause and DecisionEnded ErrServerStopped", rec)
			}
		})
		t.Run(kind+"/CloseConnection", func(t *testing.T) {
			h := newCauseHandler()
			p := e2eStart(t, kind, h, e2eOpts{noOpen: true})
			conn := dialKind(t, kind, p.server)
			if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatal(err)
			}
			req := waitEntered(t, h)
			if req.ConnectionID == 0 || req.RequestSeq != 1 {
				t.Fatalf("request %+v: want its connection and sequence 1", req)
			}
			if !p.server.CloseConnection(req.ConnectionID) {
				t.Fatal("CloseConnection: no such connection")
			}
			rec := waitRecord(t, h)
			if !errors.Is(rec.err, context.Canceled) || rec.cause != ErrConnectionClosed || rec.ended != ErrConnectionClosed {
				t.Errorf("got %+v, want context.Canceled, cause and DecisionEnded ErrConnectionClosed", rec)
			}
		})
		t.Run(kind+"/client left", func(t *testing.T) {
			h := newCauseHandler()
			p := e2eStart(t, kind, h, e2eOpts{noOpen: true})
			conn := dialKind(t, kind, p.server)
			if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatal(err)
			}
			waitEntered(t, h)
			_ = conn.Close()
			rec := waitRecord(t, h)
			if !errors.Is(rec.err, context.Canceled) || !errors.Is(rec.cause, ErrConnectionEnded) || rec.ended != nil {
				t.Errorf("got %+v, want context.Canceled, a cause matching ErrConnectionEnded, DecisionEnded nil", rec)
			}
			if errors.Is(rec.cause, ErrServerStopped) || errors.Is(rec.cause, ErrConnectionClosed) {
				t.Errorf("cause %v matches a stop or a close", rec.cause)
			}
			if kind == "tcp" && !errors.Is(rec.cause, io.EOF) {
				t.Errorf("cause %v, want it to wrap io.EOF, the read's error", rec.cause)
			}
		})
		t.Run(kind+"/client left, then stop", func(t *testing.T) {
			h := newCauseHandler()
			h.waitEnded = true
			p := e2eStart(t, kind, h, e2eOpts{noOpen: true})
			conn := dialKind(t, kind, p.server)
			if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatal(err)
			}
			waitEntered(t, h)
			_ = conn.Close()
			// The client's leaving cancels the handler's context; then the
			// server stops while the handler still runs.
			select {
			case <-h.cancelled:
			case <-time.After(e2eWait):
				t.Fatal("the client's leaving did not cancel the context")
			}
			go func() { _ = p.server.Stop() }()
			rec := waitRecord(t, h)
			if !errors.Is(rec.cause, ErrConnectionEnded) || rec.ended != ErrServerStopped {
				t.Errorf("got %+v, want the first cause (ErrConnectionEnded) and DecisionEnded ErrServerStopped", rec)
			}
		})
	}
}

// The decision points receive the same context, with the same causes:
// ServerConfig.Authorizer on a stop, ServerConfig.ConnectionAuthorizer on a
// CloseConnection, and a connection the ConnectionAuthorizer refused ends
// with ErrConnectionEnded.
func TestDecisionPointContextCause(t *testing.T) {
	t.Run("Authorizer, stop", func(t *testing.T) {
		causes := make(chan error, 1)
		entered := make(chan struct{})
		a := RequestAuthorizerFunc(func(ctx context.Context, _ *AuthorizationRequest) error {
			close(entered)
			<-ctx.Done()
			causes <- context.Cause(ctx)
			return nil
		})
		p := e2eStart(t, "tcp", holdingOne(), e2eOpts{noOpen: true, server: func(c *ServerConfig) { c.Authorizer = a }})
		conn := dialRaw(t, p.server)
		if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
			t.Fatal(err)
		}
		<-entered
		go func() { _ = p.server.Stop() }()
		if c := <-causes; c != ErrServerStopped {
			t.Errorf("cause %v, want ErrServerStopped", c)
		}
	})
	t.Run("ConnectionAuthorizer, CloseConnection", func(t *testing.T) {
		causes := make(chan error, 1)
		var srv *Server
		a := ConnectionAuthorizerFunc(func(ctx context.Context, info TLSHandshakeInfo) error {
			srv.CloseConnection(info.ConnectionID)
			<-ctx.Done()
			causes <- context.Cause(ctx)
			return nil
		})
		p := e2eStart(t, "tcp+tls", holdingOne(), e2eOpts{noOpen: true, server: func(c *ServerConfig) { c.ConnectionAuthorizer = a }})
		srv = p.server
		_ = dialKind(t, "tcp+tls", p.server)
		select {
		case c := <-causes:
			if c != ErrConnectionClosed {
				t.Errorf("cause %v, want ErrConnectionClosed", c)
			}
		case <-time.After(e2eWait):
			t.Fatal("the authorizer was not asked")
		}
	})
	t.Run("ConnectionAuthorizer refuses", func(t *testing.T) {
		ctxs := make(chan context.Context, 1)
		a := ConnectionAuthorizerFunc(func(ctx context.Context, _ TLSHandshakeInfo) error {
			ctxs <- ctx
			return errors.New("not this one")
		})
		p := e2eStart(t, "tcp+tls", holdingOne(), e2eOpts{noOpen: true, server: func(c *ServerConfig) { c.ConnectionAuthorizer = a }})
		_ = dialKind(t, "tcp+tls", p.server)
		var ctx context.Context
		select {
		case ctx = <-ctxs:
		case <-time.After(e2eWait):
			t.Fatal("the authorizer was not asked")
		}
		e2eEventually(t, "the refused connection's context to end", func() bool { return ctx.Err() != nil })
		if c := context.Cause(ctx); c != ErrConnectionEnded {
			t.Errorf("cause %v, want ErrConnectionEnded", c)
		}
	})
}

// A connection the server closes itself ends its handlers' context with
// ErrConnectionEnded and the reason: after ErrProtocolError, and after a
// handler that called runtime.Goexit.
func TestHandlerContextCause_ServerEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func()
		want error
	}{
		{"protocol error", func() {}, ErrProtocolError},
		{"Goexit", runtime.Goexit, ErrCallbackExited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctxs := make(chan context.Context, 1)
			h := &ctxHandler{fn: func(ctx context.Context) error {
				ctxs <- ctx
				tc.end()
				return ErrProtocolError
			}}
			p := e2eStart(t, "tcp", h, e2eOpts{noOpen: true})
			conn := dialRaw(t, p.server)
			if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
				t.Fatal(err)
			}
			ctx := <-ctxs
			e2eEventually(t, "the context to end", func() bool { return ctx.Err() != nil })
			if c := context.Cause(ctx); !errors.Is(c, ErrConnectionEnded) || !errors.Is(c, tc.want) {
				t.Errorf("cause %v, want ErrConnectionEnded and %v", c, tc.want)
			}
			if DecisionEnded(ctx) != nil {
				t.Errorf("DecisionEnded %v, want nil", DecisionEnded(ctx))
			}
		})
	}
}

// A response that cannot be written ends the context with the reason the
// write failed for: here the handler closed its own connection, so the
// cause stays ErrConnectionClosed.
func TestHandlerContextCause_WriteAfterClose(t *testing.T) {
	ctxs := make(chan context.Context, 1)
	var srv *Server
	h := &fnHandler{holding: func(r *HoldingRegistersRequest) ([]uint16, error) {
		srv.CloseConnection(r.ConnectionID)
		return make([]uint16, r.Quantity), nil
	}}
	tap := ServerPDUTapFunc(func(ctx context.Context, _ ServerPDUExchange) { ctxs <- ctx })
	p := e2eStart(t, "tcp", h, e2eOpts{noOpen: true, server: func(c *ServerConfig) { c.PDUTap = tap }})
	srv = p.server
	conn := dialRaw(t, p.server)
	if _, err := conn.Write(rawRequestFrame(1, 1, byte(FCReadHoldingRegisters), u16(0, 1))); err != nil {
		t.Fatal(err)
	}
	ctx := <-ctxs
	e2eEventually(t, "the context to end", func() bool { return ctx.Err() != nil })
	if c := context.Cause(ctx); c != ErrConnectionClosed {
		t.Errorf("cause %v, want ErrConnectionClosed", c)
	}
}

// ctxHandler serves FC03 with fn, which receives the handler's context.
type ctxHandler struct {
	fn func(context.Context) error
}

func (h *ctxHandler) HandleCoils(context.Context, *CoilsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}

func (h *ctxHandler) HandleDiscreteInputs(context.Context, *DiscreteInputsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}

func (h *ctxHandler) HandleInputRegisters(context.Context, *InputRegistersRequest) ([]uint16, error) {
	return nil, ErrIllegalFunction
}

func (h *ctxHandler) HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) ([]uint16, error) {
	if err := h.fn(ctx); err != nil {
		return nil, err
	}
	return make([]uint16, req.Quantity), nil
}

// A connection that CloseConnection closed before its goroutine made its
// context starts with that context cancelled, with ErrConnectionClosed: the
// TLS handshake of a tcp+tls connection runs with it (since v1.26.0), so it
// does not begin, no TLS callback runs, the handshake is reported failed with
// that cause, and the ConnectionAuthorizer is not asked.
func TestHandlerContextCause_ClosedBeforeContext(t *testing.T) {
	pki := e2ePKI(t)
	var called atomic.Bool
	rec := &secRecorder{}
	ms, err := NewServer(&ServerConfig{
		URL: "tcp+tls://127.0.0.1:0", TLSServerCert: &pki.serverCert, TLSClientCAs: pki.ca.pool, Logger: NopLogger(),
		Metrics: rec,
		ConfigureTLS: TLSConfigurerFunc(func(c *tls.Config) error {
			cert := c.Certificates[0]
			c.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				called.Store(true)
				return &cert, nil
			}
			return nil
		}),
		ConnectionAuthorizer: ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error {
			called.Store(true)
			return nil
		}),
	}, holdingOne())
	if err != nil {
		t.Fatal(err)
	}
	run := &serverRun{wg: &sync.WaitGroup{}}
	run.ctx, run.cancel = context.WithCancelCause(context.Background())
	defer run.cancel(nil)
	c1, c2 := net.Pipe()
	defer func() { _ = c2.Close() }()
	sc := &serverConn{conn: c1}
	sc.closed.Store(true)
	ms.tcpClients, ms.tlsPending = []net.Conn{c1}, []net.Conn{c1}
	ms.conns = map[ConnectionID]*serverConn{7: sc}
	run.wg.Add(1)
	ms.handleTCPClient(run, c1, 7, sc)
	if called.Load() {
		t.Error("a TLS callback or the authorizer ran for a closed connection")
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.handshakes) != 1 || rec.handshakes[0].Err != ErrConnectionClosed {
		t.Fatalf("handshakes reported = %+v, want one failed with ErrConnectionClosed", rec.handshakes)
	}
}

// handlerCause maps each close reason to the cause of the context, and
// DecisionEnded is nil for a context the server did not make.
func TestHandlerCause(t *testing.T) {
	errRead := errors.New("read failed")
	for _, tc := range []struct {
		reason CloseReason
		err    error
		is     []error
		exact  error
	}{
		{CloseServerStopped, net.ErrClosed, nil, ErrServerStopped},
		{CloseByApplication, ErrConnectionClosed, nil, ErrConnectionClosed},
		{CloseClientClosed, io.EOF, []error{ErrConnectionEnded, io.EOF}, nil},
		{CloseReadFailed, errRead, []error{ErrConnectionEnded, errRead}, nil},
		{CloseCallbackExited, ErrCallbackExited, []error{ErrConnectionEnded, ErrCallbackExited}, nil},
		{0, nil, nil, ErrConnectionEnded},
		{CloseProtocolError, ErrConnectionEnded, nil, ErrConnectionEnded},
	} {
		got := handlerCause(tc.reason, tc.err)
		if tc.exact != nil && got != tc.exact {
			t.Errorf("%v, %v: %v, want %v", tc.reason, tc.err, got, tc.exact)
		}
		for _, want := range tc.is {
			if !errors.Is(got, want) {
				t.Errorf("%v, %v: %v does not match %v", tc.reason, tc.err, got, want)
			}
		}
	}
	if err := DecisionEnded(context.Background()); err != nil {
		t.Errorf("DecisionEnded of a foreign context: %v, want nil", err)
	}
}
