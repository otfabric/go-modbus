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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-serial"

	"github.com/otfabric/go-modbus/internal/adu"
)

// pipePort is one end of an in-memory serial line: a read waits at most 10 ms,
// as a port opened with that timeout does.
type pipePort struct{ net.Conn }

func (p pipePort) Read(b []byte) (int, error) {
	_ = p.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
	n, err := p.Conn.Read(b)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return n, serial.ErrTimeout
	}
	return n, err
}

// Write gives up after a second, as a port's write does when nothing drains
// the line: a net.Pipe write waits for the other end to read.
func (p pipePort) Write(b []byte) (int, error) {
	_ = p.SetWriteDeadline(time.Now().Add(time.Second))
	return p.Conn.Write(b)
}

// rtuLine replaces openSerialPort: "/dev/server" and "/dev/client" are the
// two ends of one line.
func rtuLine(t *testing.T) (client net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	prev := openSerialPort
	openSerialPort = func(cfg *serial.Config) (serial.Port, error) {
		if cfg.Address == "/dev/server" {
			return pipePort{b}, nil
		}
		return pipePort{a}, nil
	}
	t.Cleanup(func() { openSerialPort = prev; _ = a.Close(); _ = b.Close() })
	return a
}

// unitOneRegisters serves unit 1's holding registers and stays silent for any
// other unit, as one slave on a line does.
type unitOneRegisters struct {
	mu   sync.Mutex
	regs [16]uint16
	seen []uint8
}

func (h *unitOneRegisters) HandleCoils(context.Context, *CoilsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}
func (h *unitOneRegisters) HandleDiscreteInputs(context.Context, *DiscreteInputsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}
func (h *unitOneRegisters) HandleInputRegisters(context.Context, *InputRegistersRequest) ([]uint16, error) {
	return nil, ErrIllegalFunction
}
func (h *unitOneRegisters) HandleHoldingRegisters(_ context.Context, req *HoldingRegistersRequest) ([]uint16, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = append(h.seen, req.UnitID)
	if req.UnitID != 1 && req.UnitID != 0 {
		return nil, ErrNoResponse
	}
	if req.IsWrite {
		copy(h.regs[req.Addr:], req.Args)
		return nil, nil
	}
	return append([]uint16(nil), h.regs[req.Addr:req.Addr+req.Quantity]...), nil
}

func TestRTUServerServesItsUnitOnTheLine(t *testing.T) {
	rtuLine(t)
	h := &unitOneRegisters{}
	h.regs[3] = 0x1234
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/server", Speed: 115200}, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Stop() }()
	cl, err := New(Config{URL: "rtu:///dev/client", Speed: 115200, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Open(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cl.Close() }()
	ctx := context.Background()

	if v, err := cl.ReadRegisters(ctx, 1, 3, 1, HoldingRegister); err != nil || v[0] != 0x1234 {
		t.Fatalf("read: %v %v", v, err)
	}
	if err := cl.WriteRegisters(ctx, 1, 5, []uint16{7, 8}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := cl.ReadRegisters(ctx, 2, 3, 1, HoldingRegister); !errors.Is(err, ErrRequestTimedOut) {
		t.Fatalf("another slave's unit: %v, want silence (a timeout)", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.regs[5] != 7 || h.regs[6] != 8 {
		t.Fatalf("registers %v", h.regs)
	}
}

// A broadcast (unit 0) is served and not answered; a frame with a bad CRC is
// dropped and the next one is served.
func TestRTUServerBroadcastAndBadFrames(t *testing.T) {
	line := rtuLine(t)
	h := &unitOneRegisters{}
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/server", Speed: 115200, Timeout: 100 * time.Millisecond}, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Stop() }()
	time.Sleep(50 * time.Millisecond) // the server drops what the line holds when it starts
	send := func(frame []byte) {
		t.Helper()
		_ = line.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := line.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	answer := func() []byte {
		buf := make([]byte, 64)
		_ = line.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, _ := line.Read(buf)
		return buf[:n]
	}
	send(adu.AssembleRTUFrame(0, 0x06, []byte{0, 9, 0, 42}))
	if got := answer(); len(got) != 0 {
		t.Fatalf("a broadcast was answered: % X", got)
	}
	bad := adu.AssembleRTUFrame(1, 0x03, []byte{0, 9, 0, 1})
	bad[len(bad)-1] ^= 0xFF
	send(bad)
	time.Sleep(20 * time.Millisecond)
	send(adu.AssembleRTUFrame(1, 0x03, []byte{0, 9, 0, 1}))
	if got := answer(); len(got) != 7 || got[2] != 2 || got[4] != 42 {
		h.mu.Lock()
		defer h.mu.Unlock()
		t.Fatalf("after a bad frame, the next read: % X (units seen %v)", got, h.seen)
	}
	if err := srv.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestRTUServerConfiguration(t *testing.T) {
	h := &unitOneRegisters{}
	for name, conf := range map[string]ServerConfig{
		"rs485 with rts-cts": {URL: "rtu:///dev/x", SerialFlowControl: serial.FlowRTSCTS, SerialRS485: serial.RS485Config{Enabled: true}},
		"tls on a line":      {URL: "rtu:///dev/x", ConfigureTLS: TLSConfigurerFunc(func(*tls.Config) error { return nil })},
		"connection authorizer": {URL: "rtu:///dev/x", ConnectionAuthorizer: ConnectionAuthorizerFunc(func(context.Context, TLSHandshakeInfo) error {
			return nil
		})},
	} {
		if _, err := NewServer(&conf, h); !errors.Is(err, ErrConfigurationError) {
			t.Errorf("%s: %v", name, err)
		}
	}
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/x"}, h)
	if err != nil || srv.conf.Speed != 19200 || srv.conf.Timeout != time.Second {
		t.Fatalf("defaults: %+v %v", srv, err)
	}
	prev := openSerialPort
	openSerialPort = func(*serial.Config) (serial.Port, error) { return nil, errors.New("no such port") }
	defer func() { openSerialPort = prev }()
	if err := srv.Start(); err == nil {
		t.Fatal("a port that does not open started")
	}
}

// fifoRegisters also answers Read FIFO Queue (24): a queue of three values at address 4.
type fifoRegisters struct{ unitOneRegisters }

func (*fifoRegisters) HandleReadFIFOQueue(_ context.Context, req *FIFOQueueRequest) ([]uint16, error) {
	if req.UnitID != 1 {
		return nil, ErrNoResponse
	}
	return []uint16{7, 8, 9}, nil
}

// A function whose answer carries a two-byte count (Read FIFO Queue) crosses the line both ways.
func TestRTUServerAnswersReadFIFOQueue(t *testing.T) {
	rtuLine(t)
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/server", Speed: 115200}, &fifoRegisters{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Stop() }()
	cl, err := New(Config{URL: "rtu:///dev/client", Speed: 115200, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Open(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cl.Close() }()
	if v, err := cl.ReadFIFOQueue(context.Background(), 1, 4); err != nil || len(v) != 3 || v[2] != 9 {
		t.Fatalf("%v %v", v, err)
	}
}

// exitOnce ends its goroutine (runtime.Goexit) on the first request for
// register 9, and serves unit 1's registers otherwise.
type exitOnce struct {
	unitOneRegisters
	exited atomic.Bool
}

func (h *exitOnce) HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) ([]uint16, error) {
	if req.Addr == 9 && h.exited.CompareAndSwap(false, true) {
		runtime.Goexit()
	}
	return h.unitOneRegisters.HandleHoldingRegisters(ctx, req)
}

// exitedMetrics records the errors ServerMetrics.OnError reports.
type exitedMetrics struct {
	mu   sync.Mutex
	errs []error
}

func (*exitedMetrics) OnRequest(uint8, FunctionCode)                 {}
func (*exitedMetrics) OnResponse(uint8, FunctionCode, time.Duration) {}
func (m *exitedMetrics) OnError(_ uint8, _ FunctionCode, _ time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.errs = append(m.errs, err)
}

// A handler that calls runtime.Goexit leaves its request unanswered, which is
// reported to OnError as ErrCallbackExited, and the server goes on serving the
// line; Stop still ends it.
func TestRTUServerGoesOnAfterACallbackExited(t *testing.T) {
	rtuLine(t)
	h := &exitOnce{}
	h.regs[3] = 0x4321
	m := &exitedMetrics{}
	srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/server", Speed: 115200, Metrics: m}, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	cl, err := New(Config{URL: "rtu:///dev/client", Speed: 115200, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Open(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cl.Close() }()
	ctx := context.Background()

	if _, err := cl.ReadRegisters(ctx, 1, 9, 1, HoldingRegister); !errors.Is(err, ErrRequestTimedOut) {
		t.Fatalf("the request whose handler exited: %v, want no answer (a timeout)", err)
	}
	// The client may give up before the handler runs: wait for it.
	for deadline := time.Now().Add(5 * time.Second); !h.exited.Load(); {
		if time.Now().After(deadline) {
			t.Fatal("the handler did not run")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for range 2 {
		if v, err := cl.ReadRegisters(ctx, 1, 3, 1, HoldingRegister); err != nil || v[0] != 0x4321 {
			t.Fatalf("after the handler exited: %v %v, want the line served", v, err)
		}
	}
	if err := srv.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.errs) != 1 || !errors.Is(m.errs[0], ErrCallbackExited) {
		t.Fatalf("OnError saw %v, want one ErrCallbackExited", m.errs)
	}
}

// A request sent as soon as Start returned is served: what the port received
// before Start is discarded in Start, not later by the goroutine that serves
// the line.
func TestRTUServerServesARequestSentRightAfterStart(t *testing.T) {
	for range 20 {
		line := rtuLine(t)
		h := &unitOneRegisters{}
		h.regs[2] = 0xBEEF
		srv, err := NewServer(&ServerConfig{URL: "rtu:///dev/server", Speed: 115200}, h)
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		req := adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1})
		_ = line.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := line.Write(req); err != nil {
			t.Fatalf("write: %v", err)
		}
		res := make([]byte, 7)
		if _, err := io.ReadFull(line, res); err != nil {
			t.Fatalf("no answer to a request sent right after Start: %v", err)
		}
		if want := adu.AssembleRTUFrame(1, 0x03, []byte{2, 0xBE, 0xEF}); !bytes.Equal(res, want) {
			t.Fatalf("answer % X, want % X", res, want)
		}
		if err := srv.Stop(); err != nil {
			t.Fatal(err)
		}
	}
}
