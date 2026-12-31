// SPDX-License-Identifier: MIT

package modbus

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/otfabric/go-serial"

	"github.com/otfabric/go-modbus/internal/adu"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// Tests of the server framings beside tcp and tcp+tls that look at the wire:
// configuration, malformed and broadcast frames, the datagram queue, callbacks
// that exit, and the lifecycle.

// transportRecorder records what a server reports: request outcomes, the
// close reasons of connections and protocol violations.
type transportRecorder struct {
	mu         sync.Mutex
	errs       []error
	responses  int
	closes     []CloseReason
	violations []ProtocolViolation
}

func (r *transportRecorder) OnRequest(uint8, FunctionCode) {}
func (r *transportRecorder) OnResponse(uint8, FunctionCode, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responses++
}
func (r *transportRecorder) OnError(_ uint8, _ FunctionCode, _ time.Duration, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, err)
}
func (r *transportRecorder) OnConnectionCloseReason(_ string, reason CloseReason, _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closes = append(r.closes, reason)
}
func (r *transportRecorder) OnProtocolViolation(v ProtocolViolation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.violations = append(r.violations, v)
}

func (r *transportRecorder) snapshot() (errs []error, responses int, closes []CloseReason, violations []ProtocolViolation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.errs...), r.responses, append([]CloseReason(nil), r.closes...),
		append([]ProtocolViolation(nil), r.violations...)
}

func TestServerTransportsConfiguration(t *testing.T) {
	h := &unitOneRegisters{}
	tlsHook := TLSConfigurerFunc(func(*tls.Config) error { return nil })
	connAuth := ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error { return nil })
	allow := ClientFilterFunc(func(net.Addr) bool { return true })
	groups := map[fieldGroup]map[string]ServerConfig{
		connectionFields: {
			"MaxClients":          {MaxClients: 1},
			"MaxClientsPerHost":   {MaxClientsPerHost: 1},
			"MaxPendingPerHost":   {MaxPendingPerHost: 1},
			"AllowClient":         {AllowClient: allow},
			"AllowClientTimeout":  {AllowClientTimeout: time.Second},
			"FirstRequestTimeout": {FirstRequestTimeout: time.Second},
			"FrameTimeout":        {FrameTimeout: time.Second},
		},
		tlsFields: {
			"TLSServerCert":               {TLSServerCert: &tls.Certificate{}},
			"TLSClientCAs":                {TLSClientCAs: e2ePKI(t).ca.pool},
			"TLSHandshakeTimeout":         {TLSHandshakeTimeout: time.Second},
			"ConnectionAuthorizerTimeout": {ConnectionAuthorizerTimeout: time.Second},
			"ConfigureTLS":                {ConfigureTLS: tlsHook},
			"ConnectionAuthorizer":        {ConnectionAuthorizer: connAuth},
		},
		serialFields: {
			"Speed":                {Speed: 9600},
			"DataBits":             {DataBits: 8},
			"Parity":               {Parity: ParityEven},
			"StopBits":             {StopBits: 1},
			"SerialFlowControl":    {SerialFlowControl: serial.FlowRTSCTS},
			"SerialRS485":          {SerialRS485: serial.RS485Config{RxDuringTx: true}},
			"SerialVerifySettings": {SerialVerifySettings: true},
		},
	}
	// The schemes new in v1.35.0 refuse every field that does not apply to
	// them; rtu (and tcp) ignore them, as in v1.34.x, apart from the TLS
	// hooks.
	refused := map[string][]fieldGroup{
		"udp":          {connectionFields, tlsFields, serialFields},
		"rtuoverudp":   {connectionFields, tlsFields, serialFields},
		"rtuovertcp":   {tlsFields, serialFields},
		"asciiovertcp": {tlsFields, serialFields},
		"ascii":        {connectionFields, tlsFields},
		"rtu":          nil,
	}
	for scheme, refusedGroups := range refused {
		for g, fields := range groups {
			for field, conf := range fields {
				conf.URL = scheme + "://127.0.0.1:0"
				if e2eSerialLine(scheme) {
					conf.URL = scheme + ":///dev/x"
					conf.UnitIDs = MustUnitIDSet(1)
				}
				want := slices.Contains(refusedGroups, g) ||
					(scheme == "rtu" && (field == "ConfigureTLS" || field == "ConnectionAuthorizer"))
				_, err := NewServer(&conf, h)
				var ce *ConfigurationError
				if got := errors.As(err, &ce) && ce.Field == field; got != want {
					t.Errorf("%s with %s: %v, refused %v", scheme, field, err, want)
				}
			}
		}
	}
	for _, scheme := range []string{"udp", "rtuoverudp"} {
		srv, err := NewServer(&ServerConfig{URL: scheme + "://127.0.0.1:0"}, h)
		if err != nil || srv.conf.Timeout != time.Second || srv.Addr() != nil {
			t.Errorf("%s defaults: %+v %v", scheme, srv, err)
		}
	}
	for _, scheme := range []string{"rtuovertcp", "asciiovertcp"} {
		srv, err := NewServer(&ServerConfig{URL: scheme + "://127.0.0.1:0"}, h)
		if err != nil || srv.conf.Timeout != 120*time.Second || srv.conf.MaxClients != 10 {
			t.Errorf("%s defaults: %+v %v", scheme, srv, err)
		}
	}
	// rtu: 2 stop bits without parity (MODBUS over Serial Line V1.02,
	// 2.5.1), 1 with; an explicit StopBits is kept (v1.34.x left the port's
	// default, 1).
	for _, c := range []struct {
		conf ServerConfig
		want uint
	}{
		{ServerConfig{URL: "rtu:///dev/x"}, 2},
		{ServerConfig{URL: "rtu:///dev/x", Parity: ParityEven}, 1},
		{ServerConfig{URL: "rtu:///dev/x", StopBits: 1}, 1},
	} {
		srv, err := NewServer(&c.conf, h)
		if err != nil || srv.conf.StopBits != c.want || srv.conf.DataBits != 0 {
			t.Errorf("rtu %+v: stop bits %d, want %d: %v", c.conf, srv.conf.StopBits, c.want, err)
		}
	}
	// ascii: the client's defaults, 7 data bits and 2 stop bits without
	// parity, 1 with.
	units := MustUnitIDSet(1)
	srv, err := NewServer(&ServerConfig{URL: "ascii:///dev/x", UnitIDs: units}, h)
	if err != nil || srv.conf.Speed != 19200 || srv.conf.DataBits != 7 || srv.conf.StopBits != 2 || srv.conf.Timeout != time.Second {
		t.Fatalf("ascii defaults: %+v %v", srv.conf, err)
	}
	srv, err = NewServer(&ServerConfig{URL: "ascii:///dev/x", Parity: ParityEven, UnitIDs: units}, h)
	if err != nil || srv.conf.StopBits != 1 {
		t.Fatalf("ascii with even parity: %+v %v", srv.conf, err)
	}
	if _, err := NewServer(&ServerConfig{URL: "ascii:///dev/x", SerialFlowControl: serial.FlowRTSCTS,
		SerialRS485: serial.RS485Config{Enabled: true}, UnitIDs: units}, h); !errors.Is(err, ErrConfigurationError) {
		t.Fatalf("ascii with RS-485 and RTS/CTS: %v", err)
	}
	// Start fails when the port, the socket or the listener cannot be had.
	prev := openSerialPort
	openSerialPort = func(*serial.Config) (serial.Port, error) { return nil, errors.New("no such port") }
	defer func() { openSerialPort = prev }()
	if srv, _ := NewServer(&ServerConfig{URL: "ascii:///dev/x", UnitIDs: units}, h); srv.Start() == nil {
		t.Fatal("an ascii port that does not open started")
	}
	for _, url := range []string{"udp://256.0.0.1:0", "rtuoverudp://nohost.invalid:x", "rtuovertcp://256.0.0.1:0"} {
		srv, err := NewServer(&ServerConfig{URL: url}, h)
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.Start(); err == nil {
			_ = srv.Stop()
			t.Errorf("%s started", url)
		}
	}
}

// udpExchange sends req to addr from conn and returns the answer, or nil when
// none arrives within wait.
func udpExchange(t *testing.T, conn net.Conn, req []byte, wait time.Duration) []byte {
	t.Helper()
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	n, err := conn.Read(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

func dialUDP(t *testing.T, srv *Server) net.Conn {
	t.Helper()
	conn, err := net.Dial("udp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// A datagram that is not one well-formed request is dropped, counted and not
// answered; the next one is served.
func TestUDPServerDropsMalformedDatagrams(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	rec := &transportRecorder{}
	srv, _ := startScheme(t, "udp", h, func(c *ServerConfig) { c.Metrics = rec })
	conn := dialUDP(t, srv)
	good := rawRequestFrame(7, 1, 0x03, u16(2, 1))
	other := append([]byte(nil), good...)
	other[2] = 1
	for name, d := range map[string][]byte{
		"too large":      append(rawRequestFrame(1, 1, 0x10, nil), make([]byte, 300)...),
		"short":          good[:7],
		"protocol id":    other,
		"trailing bytes": append(append([]byte(nil), good...), 0),
		"cut short":      good[:len(good)-1],
	} {
		if res := udpExchange(t, conn, d, 100*time.Millisecond); res != nil {
			t.Errorf("%s: answered % X", name, res)
		}
	}
	if res := udpExchange(t, conn, good, time.Second); !bytes.Equal(res, rawRequestFrame(7, 1, 0x03, []byte{2, 0xBE, 0xEF})) {
		t.Fatalf("the next request: % X", res)
	}
	if n := srv.FramesDropped(); n != 5 {
		t.Fatalf("FramesDropped %d, want 5", n)
	}
	// A request of the wrong PDU length is framed, and answered as on tcp.
	res := udpExchange(t, conn, rawRequestFrame(8, 1, 0x03, u16(2, 1, 9)), time.Second)
	if !bytes.Equal(res, rawRequestFrame(8, 1, 0x83, []byte{3})) {
		t.Fatalf("a PDU too long: % X", res)
	}
	if errs, responses, _, _ := rec.snapshot(); responses != 1 || len(errs) != 1 || !errors.Is(errs[0], ErrIllegalDataValue) {
		t.Fatalf("metrics %v %d", errs, responses)
	}
}

func TestRTUOverUDPServerFrames(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	srv, _ := startScheme(t, "rtuoverudp", h, nil)
	conn := dialUDP(t, srv)
	bad := adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1})
	bad[len(bad)-1] ^= 0xFF
	for name, d := range map[string][]byte{
		"bad CRC":   bad,
		"short":     {1, 3, 0},
		"too large": make([]byte, 300),
		"long":      make([]byte, 257),
		"broadcast": adu.AssembleRTUFrame(0, 0x06, []byte{0, 3, 0, 9}),
		"silent":    adu.AssembleRTUFrame(5, 0x03, []byte{0, 2, 0, 1}),
	} {
		if res := udpExchange(t, conn, d, 100*time.Millisecond); res != nil {
			t.Errorf("%s: answered % X", name, res)
		}
	}
	want := adu.AssembleRTUFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
	if res := udpExchange(t, conn, adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1}), time.Second); !bytes.Equal(res, want) {
		t.Fatalf("answer % X, want % X", res, want)
	}
	if n := srv.FramesDropped(); n != 4 {
		t.Fatalf("FramesDropped %d, want 4", n)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.regs[3] != 9 {
		t.Fatalf("the broadcast's write was not served: %v", h.regs)
	}
}

// blockingRegisters blocks every request in its handler until release is
// closed, and counts the calls.
type blockingRegisters struct {
	unitOneRegisters
	release chan struct{}
	calls   atomic.Int32
}

func (h *blockingRegisters) HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) ([]uint16, error) {
	h.calls.Add(1)
	<-h.release
	return h.unitOneRegisters.HandleHoldingRegisters(ctx, req)
}

// At most datagramWorkers requests are served at once and datagramQueue
// wait; a request beyond them is dropped and counted.
func TestUDPServerBoundsItsWork(t *testing.T) {
	h := &blockingRegisters{release: make(chan struct{})}
	srv, _ := startScheme(t, "udp", h, nil)
	conn := dialUDP(t, srv)
	sent := datagramWorkers + datagramQueue + 8
	for i := range sent {
		if _, err := conn.Write(rawRequestFrame(uint16(i), 1, 0x03, u16(0, 1))); err != nil {
			t.Fatal(err)
		}
		if i < datagramWorkers {
			// Each worker takes its request before the queue fills.
			e2eEventually(t, "a worker to take the request", func() bool { return int(h.calls.Load()) == i+1 })
		}
	}
	e2eEventually(t, "the requests beyond the queue to be dropped", func() bool {
		return srv.FramesDropped() == uint64(sent-datagramWorkers-datagramQueue)
	})
	if n := h.calls.Load(); n != datagramWorkers {
		t.Fatalf("%d handlers ran, want %d", n, datagramWorkers)
	}
	close(h.release)
	answers := 0
	buf := make([]byte, 64)
	for answers < datagramWorkers+datagramQueue {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Read(buf); err != nil {
			t.Fatalf("%d answers, want %d: %v", answers, datagramWorkers+datagramQueue, err)
		}
		answers++
	}
}

// fnStopHandler calls fn from every holding-register request.
type fnStopHandler struct {
	unitOneRegisters
	fn func(ctx context.Context) error
}

func (h *fnStopHandler) HandleHoldingRegisters(ctx context.Context, _ *HoldingRegistersRequest) ([]uint16, error) {
	return []uint16{1}, h.fn(ctx)
}

// A callback that exits (runtime.Goexit) leaves its request unanswered,
// reported to OnError, and the server goes on; one that panics is answered
// with Server Device Failure.
func TestDatagramServersGoOnAfterACallbackExits(t *testing.T) {
	for _, scheme := range []string{"udp", "rtuoverudp"} {
		t.Run(scheme, func(t *testing.T) {
			var n atomic.Int32
			h := &fnStopHandler{fn: func(context.Context) error {
				switch n.Add(1) {
				case 1:
					runtime.Goexit()
				case 2:
					panic("boom")
				}
				return nil
			}}
			rec := &transportRecorder{}
			_, cconf := startScheme(t, scheme, h, func(c *ServerConfig) { c.Metrics = rec })
			cconf.Timeout = 300 * time.Millisecond
			c := openClient(t, cconf)
			ctx := context.Background()
			if _, err := c.ReadRegisters(ctx, 1, 0, 1, HoldingRegister); !errors.Is(err, ErrRequestTimedOut) {
				t.Fatalf("the request whose handler exited: %v", err)
			}
			if _, err := c.ReadRegisters(ctx, 1, 0, 1, HoldingRegister); !errors.Is(err, ErrServerDeviceFailure) {
				t.Fatalf("the request whose handler panicked: %v", err)
			}
			for range datagramWorkers + 1 {
				if _, err := c.ReadRegisters(ctx, 1, 0, 1, HoldingRegister); err != nil {
					t.Fatalf("after: %v", err)
				}
			}
			errs, _, _, _ := rec.snapshot()
			if len(errs) != 2 || !errors.Is(errs[0], ErrCallbackExited) {
				t.Fatalf("OnError saw %v", errs)
			}
		})
	}
}

// A Stop called from a handler returns at once, on every scheme without
// connections (up to v1.34.x, on rtu://, it waited for StopTimeout), and
// leaves the handler's goroutine counted in AbandonedCallbacks until it
// returns.
func TestServerTransportsStopFromAHandler(t *testing.T) {
	for _, scheme := range []string{"udp", "rtuoverudp", "rtu", "ascii", "rtuovertcp", "asciiovertcp"} {
		t.Run(scheme, func(t *testing.T) {
			took := make(chan time.Duration, 1)
			var running atomic.Pointer[Server]
			h := &fnStopHandler{fn: func(context.Context) error {
				start := time.Now()
				err := running.Load().Stop()
				took <- time.Since(start)
				return err
			}}
			srv, cconf := startScheme(t, scheme, h, func(c *ServerConfig) { c.StopTimeout = 5 * time.Second })
			running.Store(srv)
			cconf.Timeout = 300 * time.Millisecond
			c := openClient(t, cconf)
			_, _ = c.ReadRegisters(context.Background(), 1, 0, 1, HoldingRegister)
			select {
			case d := <-took:
				if d > 2*time.Second {
					t.Fatalf("Stop from a handler took %v", d)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("Stop from a handler did not return")
			}
			e2eEventually(t, "the handler to return", func() bool { return srv.AbandonedCallbacks() == 0 })
			if srv.AbandonedCallbacksTotal() != 1 {
				t.Fatalf("AbandonedCallbacksTotal %d, want 1", srv.AbandonedCallbacksTotal())
			}
		})
	}
}

// Stop releases the socket: the same port can be bound again, by the same
// server started again or by another one. Concurrent Stops, also during
// requests, return, and leave no goroutine of the server behind.
func TestServerTransportsLifecycle(t *testing.T) {
	for _, scheme := range []string{"udp", "rtuoverudp", "rtuovertcp", "asciiovertcp"} {
		t.Run(scheme, func(t *testing.T) {
			before := chaosGoroutines()
			h := &unitOneRegisters{}
			srv, err := NewServer(&ServerConfig{URL: scheme + "://127.0.0.1:0"}, h)
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.Start(); err != nil {
				t.Fatal(err)
			}
			if err := srv.Start(); err != nil {
				t.Fatalf("a second Start: %v", err)
			}
			addr := srv.Addr().String()
			for cycle := range 3 {
				c, err := New(Config{URL: scheme + "://" + addr, Timeout: time.Second})
				if err != nil {
					t.Fatal(err)
				}
				if err := c.Open(); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						for range 5 {
							_, _ = c.ReadRegisters(context.Background(), 1, 0, 1, HoldingRegister)
						}
					})
				}
				if _, err := c.ReadRegisters(context.Background(), 1, 0, 1, HoldingRegister); err != nil {
					t.Fatalf("cycle %d: %v", cycle, err)
				}
				var stops sync.WaitGroup
				for range 3 {
					stops.Go(func() { _ = srv.Stop() })
				}
				stops.Wait()
				wg.Wait()
				_ = c.Close()
				if srv.Addr().String() != addr {
					t.Fatalf("Addr after Stop: %v", srv.Addr())
				}
				// The port is free.
				network := "udp"
				if scheme == "rtuovertcp" || scheme == "asciiovertcp" {
					network = "tcp"
				}
				if network == "udp" {
					pc, err := net.ListenPacket(network, addr)
					if err != nil {
						t.Fatalf("cycle %d: the port is held after Stop: %v", cycle, err)
					}
					_ = pc.Close()
				} else {
					ln, err := net.Listen(network, addr)
					if err != nil {
						t.Fatalf("cycle %d: the port is held after Stop: %v", cycle, err)
					}
					_ = ln.Close()
				}
				srv.conf.URL = addr
				if err := srv.Start(); err != nil {
					t.Fatalf("cycle %d: Start again: %v", cycle, err)
				}
			}
			if err := srv.Stop(); err != nil {
				t.Fatal(err)
			}
			e2eEventually(t, "the server's goroutines to end", func() bool { return len(newGoroutines(before)) == 0 })
		})
	}
}

// rtuovertcp: a frame the server cannot frame ends the connection, reported
// as a malformed frame and a protocol violation; requests pipelined behind
// one another, the variable-length Return Query Data among them, are each
// answered; a broadcast is not.
func TestRTUOverTCPServerFrames(t *testing.T) {
	h := e2eNewDevice()
	rec := &transportRecorder{}
	srv, _ := startScheme(t, "rtuovertcp", h, func(c *ServerConfig) { c.Metrics = rec })
	dial := func() net.Conn {
		conn, err := net.Dial("tcp", srv.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		return conn
	}
	conn := dial()
	query := adu.AssembleRTUFrame(1, 0x08, []byte{0, 0, 0xCA, 0xFE, 1, 2})
	write := adu.AssembleRTUFrame(1, 0x06, []byte{0, 9, 0, 42})
	broadcast := adu.AssembleRTUFrame(0, 0x06, []byte{0, 10, 0, 43})
	if _, err := conn.Write(bytes.Join([][]byte{query, broadcast, write}, nil)); err != nil {
		t.Fatal(err)
	}
	res := make([]byte, len(query)+len(write))
	if _, err := io.ReadFull(conn, res); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(res, append(append([]byte(nil), query...), write...)) {
		t.Fatalf("answers % X", res)
	}
	e2eEventually(t, "the broadcast's write", func() bool { return h.holdingAt(10, 1)[0] == 0 })

	bad := adu.AssembleRTUFrame(3, 0x03, []byte{0, 2, 0, 1})
	bad[len(bad)-1] ^= 0xFF
	for i, frame := range [][]byte{bad, {1, 0x10, 0, 0, 0, 0x7B, 0xFF}} {
		conn := dial()
		if _, err := conn.Write(frame); err != nil {
			t.Fatal(err)
		}
		if n, err := conn.Read(make([]byte, 16)); err != io.EOF {
			t.Fatalf("frame %d: read %d, %v, want the connection closed", i, n, err)
		}
	}
	e2eEventually(t, "the reports", func() bool {
		_, _, closes, violations := rec.snapshot()
		return len(closes) == 2 && len(violations) == 2
	})
	_, _, closes, violations := rec.snapshot()
	if closes[0] != CloseMalformedFrame || closes[1] != CloseMalformedFrame {
		t.Fatalf("close reasons %v", closes)
	}
	v := violations[0]
	if !errors.Is(v.Err, ErrBadCRC) || v.UnitID != 3 || !v.HasFunctionCode || v.FunctionCode != 3 || v.Length != 8 || !v.Closed {
		t.Fatalf("violation %+v", v)
	}
	if !errors.Is(violations[1].Err, ErrProtocolError) || violations[1].FunctionCode != 0x10 {
		t.Fatalf("violation %+v", violations[1])
	}
	if srv.FramesDropped() != 0 {
		t.Fatalf("FramesDropped %d: a frame that ends the connection is not counted", srv.FramesDropped())
	}
}

// asciiovertcp: a frame with a bad LRC is dropped, counted, and the
// connection kept; the connection limits of tcp apply.
func TestASCIIOverTCPServerFrames(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	var refused atomic.Int32
	srv, cconf := startScheme(t, "asciiovertcp", h, func(c *ServerConfig) {
		c.MaxClients = 1
		c.AllowClient = ClientFilterFunc(func(net.Addr) bool { return refused.Load() == 0 })
	})
	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	bad := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
	bad[len(bad)-3] ^= 1
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
	if _, err := conn.Write(bytes.Join([][]byte{bad, adu.AssembleASCIIFrame(0, 0x06, []byte{0, 3, 0, 1}), good}, nil)); err != nil {
		t.Fatal(err)
	}
	want := adu.AssembleASCIIFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
	res := make([]byte, len(want))
	if _, err := io.ReadFull(conn, res); err != nil || !bytes.Equal(res, want) {
		t.Fatalf("answer %q %v, want %q", res, err, want)
	}
	if srv.FramesDropped() != 1 {
		t.Fatalf("FramesDropped %d, want 1", srv.FramesDropped())
	}
	// MaxClients 1: a second client is refused while the first is
	// connected.
	cconf.Timeout = 300 * time.Millisecond
	c := openClient(t, cconf)
	if _, err := c.ReadRegisters(context.Background(), 1, 2, 1, HoldingRegister); err == nil {
		t.Fatal("a second connection was served beside MaxClients 1")
	}
	_ = conn.Close()
	refused.Store(1)
	_ = c.Close()
	c = openClient(t, cconf)
	if _, err := c.ReadRegisters(context.Background(), 1, 2, 1, HoldingRegister); err == nil {
		t.Fatal("a connection AllowClient refused was served")
	}
}

// ascii:// and rtu://: frames that cannot be used are dropped and counted;
// the line goes on.
func TestSerialServersCountDroppedFrames(t *testing.T) {
	for _, scheme := range []string{"rtu", "ascii"} {
		t.Run(scheme, func(t *testing.T) {
			h := &unitOneRegisters{}
			h.regs[2] = 0xBEEF
			srv, _, line := startSchemeLine(t, scheme, h, func(c *ServerConfig) { c.Timeout = 50 * time.Millisecond })
			var bad, good, want []byte
			if scheme == "rtu" {
				bad = adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1})
				bad[len(bad)-1] ^= 0xFF
				good = adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1})
				want = adu.AssembleRTUFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
			} else {
				bad = adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
				bad[len(bad)-3] ^= 1
				good = adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
				want = adu.AssembleASCIIFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
			}
			time.Sleep(50 * time.Millisecond) // the server drops what the line holds when it starts
			_ = line.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := line.Write(bad); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			if _, err := line.Write(good); err != nil {
				t.Fatal(err)
			}
			res := make([]byte, len(want))
			if _, err := io.ReadFull(line, res); err != nil || !bytes.Equal(res, want) {
				t.Fatalf("answer % X %v, want % X", res, err, want)
			}
			if srv.FramesDropped() != 1 {
				t.Fatalf("FramesDropped %d, want 1", srv.FramesDropped())
			}
		})
	}
}

// faultyPacketConn is a PacketConn whose first readErrs reads fail, and whose
// writes fail with writeErr, or whose write deadline fails with dlErr.
type faultyPacketConn struct {
	net.PacketConn
	readErrs atomic.Int32
	writeErr error
	dlErr    error
	// tooLarge: the next datagrams read fail as Windows fails a datagram
	// larger than the buffer (all of it filled, WSAEMSGSIZE); with msgErr,
	// a few bytes and that error instead.
	tooLarge atomic.Int32
	msgErr   error
}

func (c *faultyPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	if c.readErrs.Add(-1) >= 0 {
		return 0, nil, errors.New("transient")
	}
	if c.tooLarge.Add(-1) >= 0 {
		_, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil {
			return 0, addr, err
		}
		if c.msgErr != nil {
			return 3, addr, c.msgErr
		}
		return len(p), addr, errors.New("wsarecvfrom: A message sent on a datagram socket was larger than the internal message buffer")
	}
	return c.PacketConn.ReadFrom(p)
}

func (c *faultyPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.PacketConn.WriteTo(p, addr)
}

func (c *faultyPacketConn) SetWriteDeadline(t time.Time) error {
	if c.dlErr != nil {
		return c.dlErr
	}
	return c.PacketConn.SetWriteDeadline(t)
}

// startFaultyUDP starts a udp server on a faultyPacketConn set up by mut.
func startFaultyUDP(t *testing.T, h RequestHandler, l Logger, mut func(*faultyPacketConn)) *Server {
	t.Helper()
	srv, err := NewServer(&ServerConfig{URL: "udp://127.0.0.1:0", Logger: l}, h)
	if err != nil {
		t.Fatal(err)
	}
	srv.listenPacket = func(network, address string) (net.PacketConn, error) {
		pc, err := net.ListenPacket(network, address)
		if err != nil {
			return nil, err
		}
		f := &faultyPacketConn{PacketConn: pc}
		mut(f)
		return f, nil
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	return srv
}

// A read of the socket that fails is logged and tried again after a pause;
// an answer that cannot be sent is logged, and the server goes on.
func TestUDPServerSocketFaults(t *testing.T) {
	h := &unitOneRegisters{}
	l := &e2eLogger{}
	srv := startFaultyUDP(t, h, l, func(c *faultyPacketConn) { c.readErrs.Store(2) })
	conn := dialUDP(t, srv)
	if res := udpExchange(t, conn, rawRequestFrame(1, 1, 0x03, u16(0, 1)), 2*time.Second); res == nil {
		t.Fatal("no answer after reads that failed")
	}
	if !l.has("failed to read a datagram", "transient") {
		t.Fatalf("log:\n%s", l.dump())
	}
	for name, mut := range map[string]func(*faultyPacketConn){
		"write":          func(c *faultyPacketConn) { c.writeErr = errors.New("unreachable") },
		"write deadline": func(c *faultyPacketConn) { c.dlErr = errors.New("unreachable") },
	} {
		l := &e2eLogger{}
		srv := startFaultyUDP(t, h, l, mut)
		conn := dialUDP(t, srv)
		if res := udpExchange(t, conn, rawRequestFrame(1, 1, 0x03, u16(0, 1)), 100*time.Millisecond); res != nil {
			t.Fatalf("%s: answered % X", name, res)
		}
		e2eEventually(t, "the warning", func() bool { return l.has("answer to", "not sent", "unreachable") })
	}
	// A stop during the pause after a failed read ends it.
	srv = startFaultyUDP(t, h, nil, func(c *faultyPacketConn) { c.readErrs.Store(1 << 30) })
	time.Sleep(20 * time.Millisecond)
	if err := srv.Stop(); err != nil {
		t.Fatal(err)
	}
}

// A datagram larger than the read buffer, which Windows fails with
// WSAEMSGSIZE and the buffer filled, is dropped and counted, without the pause
// of a failing socket; so is a read that fails with EMSGSIZE.
func TestUDPServerOversizedDatagramReadErrors(t *testing.T) {
	for name, msgErr := range map[string]error{"buffer filled": nil, "EMSGSIZE": syscall.EMSGSIZE} {
		t.Run(name, func(t *testing.T) {
			l := &e2eLogger{}
			srv := startFaultyUDP(t, &unitOneRegisters{}, l, func(c *faultyPacketConn) {
				c.tooLarge.Store(1)
				c.msgErr = msgErr
			})
			conn := dialUDP(t, srv)
			if res := udpExchange(t, conn, rawRequestFrame(1, 1, 0x03, u16(0, 1)), 100*time.Millisecond); res != nil {
				t.Fatalf("answered % X", res)
			}
			if res := udpExchange(t, conn, rawRequestFrame(2, 1, 0x03, u16(0, 1)), 2*time.Second); res == nil {
				t.Fatal("the next request was not answered")
			}
			if srv.FramesDropped() != 1 || l.has("failed to read a datagram") || !l.has("dropped", "larger than the largest request") {
				t.Fatalf("FramesDropped %d, log:\n%s", srv.FramesDropped(), l.dump())
			}
		})
	}
}

// Requests still queued when the server stops are not dispatched.
func TestUDPServerStopDropsQueuedRequests(t *testing.T) {
	h := &blockingRegisters{release: make(chan struct{})}
	srv, _ := startScheme(t, "udp", h, nil)
	conn := dialUDP(t, srv)
	for i := range datagramWorkers + 4 {
		if _, err := conn.Write(rawRequestFrame(uint16(i), 1, 0x03, u16(0, 1))); err != nil {
			t.Fatal(err)
		}
	}
	e2eEventually(t, "the workers to be busy", func() bool { return h.calls.Load() == datagramWorkers })
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Stop() }()
	e2eEventually(t, "the stop", func() bool {
		srv.lock.Lock()
		defer srv.lock.Unlock()
		return !srv.started
	})
	close(h.release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if n := h.calls.Load(); n != datagramWorkers {
		t.Fatalf("%d handlers ran, want %d: requests queued before the stop were dispatched", n, datagramWorkers)
	}
}

// fakeLine is a lineTransport that returns reqs, then err; its writes fail
// with writeErr.
type fakeLine struct {
	reqs     []*adu.Request
	err      error
	writeErr error
}

func (f *fakeLine) ReadRequest() (*adu.Request, uint16, error) {
	if len(f.reqs) == 0 {
		return nil, 0, f.err
	}
	r := f.reqs[0]
	f.reqs = f.reqs[1:]
	return r, 0, nil
}

func (f *fakeLine) WriteResponse(*adu.Response) error { return f.writeErr }

// A line whose answer cannot be written, or that fails otherwise than by
// being closed, is logged.
func TestSerialServerLineFaults(t *testing.T) {
	l := &e2eLogger{}
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/x", Logger: l}, &unitOneRegisters{})
	if err != nil {
		t.Fatal(err)
	}
	run := &serverRun{wg: &runGroup{}, failed: make(chan struct{})}
	run.ctx, run.cancel = context.WithCancelCause(context.Background())
	defer run.cancel(nil)
	line := &fakeLine{
		reqs:     []*adu.Request{{UnitID: 1, FunctionCode: 3, Payload: []byte{0, 0, 0, 1}}},
		err:      errors.New("framing broke"),
		writeErr: errors.New("line busy"),
	}
	run.wg.Add(1)
	srv.serveLine(run, line, 1, new(uint64))
	run.wg.Wait()
	if !l.has("answer not written", "line busy") || !l.has("serial line", "framing broke") {
		t.Fatalf("log:\n%s", l.dump())
	}
}

// countingLine is a fakeLine that counts the answers written.
type countingLine struct {
	fakeLine
	writes int
}

func (c *countingLine) WriteResponse(*adu.Response) error {
	c.writes++
	return nil
}

// A request read from the line after Stop began, or after a Shutdown from a
// callback released the line's share, is neither dispatched nor answered:
// the share makes no callback the stop did not wait for.
func TestSerialServerLineReadAfterStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(run *serverRun, share *runShare)
	}{
		{"run stopped", func(run *serverRun, _ *runShare) { run.cancel(ErrServerStopped) }},
		{"share released", func(_ *serverRun, share *runShare) { share.released.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &unitOneRegisters{}
			srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/x"}, h)
			if err != nil {
				t.Fatal(err)
			}
			run := &serverRun{wg: &runGroup{}, failed: make(chan struct{})}
			run.ctx, run.cancel = context.WithCancelCause(context.Background())
			defer run.cancel(nil)
			share := run.wg.newShare()
			defer run.wg.doneShare(share)
			line := &countingLine{fakeLine: fakeLine{
				reqs: []*adu.Request{{UnitID: 1, FunctionCode: 3, Payload: []byte{0, 0, 0, 1}}},
				err:  inttrans.ErrLinkClosed,
			}}
			tc.stop(run, share)
			seq := new(uint64)
			srv.serveLineRequests(run, share, line, 1, seq)
			h.mu.Lock()
			seen := len(h.seen)
			h.mu.Unlock()
			if seen != 0 || line.writes != 0 || *seq != 0 {
				t.Fatalf("handler calls %d, answers %d, seq %d: want none", seen, line.writes, *seq)
			}
			if len(line.reqs) != 0 {
				t.Fatalf("the request was not read")
			}
		})
	}
}

// dialServer opens a raw TCP connection to srv, closed with the test.
func dialServer(t *testing.T, srv *Server) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	return conn
}

// wantClosedFor waits for the one close reported to rec and checks it.
func wantClosedFor(t *testing.T, rec *transportRecorder, want CloseReason) {
	t.Helper()
	e2eEventually(t, "the close", func() bool {
		_, _, closes, _ := rec.snapshot()
		return len(closes) > 0
	})
	if _, _, closes, _ := rec.snapshot(); len(closes) != 1 || closes[0] != want {
		t.Fatalf("closes %v, want [%v]", closes, want)
	}
}

// The timeouts of a connection apply to rtuovertcp and asciiovertcp as to
// tcp: FirstRequestTimeout, the idle Timeout after an answer, and FrameTimeout
// once a frame has started.
func TestTunnelServersConnectionTimeouts(t *testing.T) {
	for _, scheme := range []string{"rtuovertcp", "asciiovertcp"} {
		frame, partial := adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1}), []byte{1, 0x03, 0}
		if scheme == "asciiovertcp" {
			frame, partial = adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1}), []byte(":0103")
		}
		for _, c := range []struct {
			name string
			mut  func(*ServerConfig)
			send func(t *testing.T, conn net.Conn)
			want CloseReason
		}{
			{"first request", func(c *ServerConfig) { c.FirstRequestTimeout = 100 * time.Millisecond },
				func(*testing.T, net.Conn) {}, CloseFirstRequestTimeout},
			{"idle", func(c *ServerConfig) { c.Timeout = 150 * time.Millisecond }, func(t *testing.T, conn net.Conn) {
				if _, err := conn.Write(frame); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Read(make([]byte, 64)); err != nil {
					t.Fatal(err)
				}
			}, CloseIdleTimeout},
			{"frame", func(c *ServerConfig) { c.FrameTimeout = 100 * time.Millisecond }, func(t *testing.T, conn net.Conn) {
				if _, err := conn.Write(partial); err != nil {
					t.Fatal(err)
				}
			}, CloseFrameTimeout},
		} {
			t.Run(scheme+"/"+c.name, func(t *testing.T) {
				rec := &transportRecorder{}
				srv, _ := startScheme(t, scheme, &unitOneRegisters{}, func(conf *ServerConfig) {
					conf.Metrics = rec
					c.mut(conf)
				})
				conn := dialServer(t, srv)
				c.send(t, conn)
				wantClosedFor(t, rec, c.want)
			})
		}
	}
}

// On asciiovertcp FrameTimeout runs from the ':' of the frame being read, not
// from a frame dropped before it.
func TestASCIIOverTCPFrameTimeoutRunsFromEachColon(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	rec := &transportRecorder{}
	srv, _ := startScheme(t, "asciiovertcp", h, func(c *ServerConfig) {
		c.Metrics = rec
		c.FrameTimeout = 400 * time.Millisecond
	})
	conn := dialServer(t, srv)
	bad := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
	bad[len(bad)-3] ^= 1
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
	if _, err := conn.Write(bad); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := conn.Write(good[:5]); err != nil {
		t.Fatal(err)
	}
	// 500 ms after the dropped frame's ':', 200 ms after this one's.
	time.Sleep(200 * time.Millisecond)
	if _, err := conn.Write(good[5:]); err != nil {
		t.Fatal(err)
	}
	want := adu.AssembleASCIIFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
	res := make([]byte, len(want))
	if _, err := io.ReadFull(conn, res); err != nil || !bytes.Equal(res, want) {
		t.Fatalf("answer %q %v, want %q", res, err, want)
	}
	if _, _, closes, _ := rec.snapshot(); len(closes) != 0 {
		t.Fatalf("closed: %v", closes)
	}
}

// On asciiovertcp a PDU whose length disagrees with its function code, in a
// frame whose LRC matches, is answered with Illegal Data Value and the next
// frame is served: the frame's end is known. A handler that returns
// ErrProtocolError still closes the connection.
func TestASCIIOverTCPMalformedPDUKeepsTheConnection(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	rec := &transportRecorder{}
	srv, _ := startScheme(t, "asciiovertcp", h, func(c *ServerConfig) { c.Metrics = rec })
	conn := dialServer(t, srv)
	malformed := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1, 0, 0})
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1})
	if _, err := conn.Write(append(append([]byte(nil), malformed...), good...)); err != nil {
		t.Fatal(err)
	}
	want := append(adu.AssembleASCIIFrame(1, 0x83, []byte{3}), adu.AssembleASCIIFrame(1, 0x03, []byte{2, 0xBE, 0xEF})...)
	res := make([]byte, len(want))
	if _, err := io.ReadFull(conn, res); err != nil || !bytes.Equal(res, want) {
		t.Fatalf("answers %q %v, want %q", res, err, want)
	}
	_, _, closes, violations := rec.snapshot()
	if len(closes) != 0 || len(violations) != 1 || violations[0].Closed || violations[0].Exception != 3 {
		t.Fatalf("closes %v, violations %+v", closes, violations)
	}

	rec = &transportRecorder{}
	srv, _ = startScheme(t, "asciiovertcp", &fnStopHandler{fn: func(context.Context) error { return ErrProtocolError }},
		func(c *ServerConfig) { c.Metrics = rec })
	conn = dialServer(t, srv)
	if _, err := conn.Write(good); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(make([]byte, 64)); err != io.EOF {
		t.Fatalf("read %d, %v, want the connection closed", n, err)
	}
	wantClosedFor(t, rec, CloseProtocolError)
}

// rtuovertcp frames a reserved or vendor Diagnostics sub-function by its CRC,
// as Return Query Data: the request reaches the server, which answers it, and
// the request after it is served.
func TestRTUOverTCPVendorDiagnostics(t *testing.T) {
	h := &unitOneRegisters{}
	h.regs[2] = 0xBEEF
	srv, _ := startScheme(t, "rtuovertcp", h, nil)
	conn := dialServer(t, srv)
	vendor := adu.AssembleRTUFrame(1, 0x08, []byte{0x10, 0x01, 1, 2, 3})
	good := adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1})
	if _, err := conn.Write(append(append([]byte(nil), vendor...), good...)); err != nil {
		t.Fatal(err)
	}
	// The handler does not serve Diagnostics: Illegal Function.
	want := append(adu.AssembleRTUFrame(1, 0x88, []byte{1}), adu.AssembleRTUFrame(1, 0x03, []byte{2, 0xBE, 0xEF})...)
	res := make([]byte, len(want))
	if _, err := io.ReadFull(conn, res); err != nil || !bytes.Equal(res, want) {
		t.Fatalf("answers % X %v, want % X", res, err, want)
	}
}

// A worker whose callback calls runtime.Goexit is replaced: after every
// worker of the server has exited once, a request is still served.
func TestDatagramServerReplacesWorkersThatExit(t *testing.T) {
	var calls atomic.Int32
	h := &fnStopHandler{fn: func(context.Context) error {
		if calls.Add(1) <= datagramWorkers {
			runtime.Goexit()
		}
		return nil
	}}
	srv, _ := startScheme(t, "udp", h, nil)
	conn := dialUDP(t, srv)
	for i := range datagramWorkers {
		if _, err := conn.Write(rawRequestFrame(uint16(i), 1, 0x03, u16(0, 1))); err != nil {
			t.Fatal(err)
		}
		e2eEventually(t, "the worker to exit", func() bool { return int(calls.Load()) == i+1 })
	}
	if res := udpExchange(t, conn, rawRequestFrame(99, 1, 0x03, u16(0, 1)), 2*time.Second); res == nil {
		t.Fatalf("no answer after %d workers exited", datagramWorkers)
	}
}
