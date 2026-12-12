// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// End-to-end tests of the server framings beside tcp and tcp+tls: this
// library's client against its server, over loopback sockets (udp,
// rtuovertcp, rtuoverudp, asciiovertcp) and over an in-memory serial line
// (rtu, ascii).

// e2eServerSchemes are the schemes the server serves beside tcp and tcp+tls.
var e2eServerSchemes = []string{"udp", "rtuovertcp", "rtuoverudp", "asciiovertcp", "rtu", "ascii"}

// e2eSerialLine reports whether scheme is served on a serial line.
func e2eSerialLine(scheme string) bool { return scheme == "rtu" || scheme == "ascii" }

// startScheme starts a server for scheme with handler h (mut changes its
// configuration) and returns it with a client configuration that reaches it.
// A serial line is an in-memory one (rtuLine). Both end with the test.
func startScheme(t *testing.T, scheme string, h RequestHandler, mut func(*ServerConfig)) (*Server, Config) {
	t.Helper()
	srv, cconf, _ := startSchemeLine(t, scheme, h, mut)
	return srv, cconf
}

// startSchemeLine is startScheme that also returns the client's end of the
// in-memory serial line of rtu and ascii (nil for the other schemes).
func startSchemeLine(t *testing.T, scheme string, h RequestHandler, mut func(*ServerConfig)) (*Server, Config, net.Conn) {
	t.Helper()
	conf := ServerConfig{URL: scheme + "://127.0.0.1:0"}
	var line net.Conn
	if e2eSerialLine(scheme) {
		line = rtuLine(t)
		conf = ServerConfig{URL: scheme + ":///dev/server", Speed: 115200}
		if scheme == "ascii" {
			// ascii requires the slave's addresses.
			conf.UnitIDs = MustUnitIDSet(e2eUnit)
		}
	}
	if mut != nil {
		mut(&conf)
	}
	srv, err := NewServer(&conf, h)
	if err != nil {
		t.Fatalf("NewServer(%s): %v", conf.URL, err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start(%s): %v", conf.URL, err)
	}
	t.Cleanup(func() { _ = srv.Stop() })
	cconf := Config{Timeout: 2 * time.Second}
	if e2eSerialLine(scheme) {
		cconf.URL, cconf.Speed, cconf.Timeout = scheme+":///dev/client", 115200, 500*time.Millisecond
	} else {
		cconf.URL = scheme + "://" + srv.Addr().String()
	}
	return srv, cconf, line
}

// openClient opens a client for conf, closed with the test.
func openClient(t *testing.T, conf Config) *Client {
	t.Helper()
	c, err := New(conf)
	if err != nil {
		t.Fatalf("New(%s): %v", conf.URL, err)
	}
	if err := c.Open(); err != nil {
		t.Fatalf("Open(%s): %v", conf.URL, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// Every request method of the client is served on every scheme, by the
// handler for its function code: coils, discrete inputs, holding and input
// registers, mask write, read/write multiple, FIFO, file records,
// diagnostics, exception status, comm event counter and log, report server
// ID and device identification.
func TestE2E_ServerTransports_EveryClientFunction(t *testing.T) {
	for _, scheme := range e2eServerSchemes {
		t.Run(scheme, func(t *testing.T) {
			dev := e2eNewDevice()
			_, cconf := startScheme(t, scheme, dev, nil)
			c := openClient(t, cconf)
			ctx := context.Background()
			fcs := map[FunctionCode]bool{}
			for _, op := range e2eAllOps() {
				if err := op.call(ctx, c); err != nil {
					t.Errorf("%s (FC 0x%02X): %v", op.name, uint8(op.fc), err)
					continue
				}
				calls := dev.takeCalls()
				if len(calls) == 0 || calls[0].FC != op.fc {
					t.Errorf("%s: handler calls %+v, want the first for FC 0x%02X", op.name, calls, uint8(op.fc))
				}
				fcs[op.fc] = true
			}
			if len(fcs) != 19 {
				t.Errorf("%d function codes served, want 19", len(fcs))
			}
			// The values travel both ways.
			if err := c.WriteRegisters(ctx, e2eUnit, 100, []uint16{0xCAFE, 0xBEEF}); err != nil {
				t.Fatal(err)
			}
			if v, err := c.ReadRegisters(ctx, e2eUnit, 100, 2, HoldingRegister); err != nil || !reflect.DeepEqual(v, []uint16{0xCAFE, 0xBEEF}) {
				t.Fatalf("read back %v %v", v, err)
			}
			// The largest Return Query Data: its request ends at the
			// silence of a serial line, at its CRC on rtuovertcp.
			big := make([]byte, 250)
			for i := range big {
				big[i] = byte(i * 7)
			}
			if dr, err := c.Diagnostics(ctx, e2eUnit, DiagReturnQueryData, big); err != nil || !reflect.DeepEqual(dr.Data, big) {
				t.Fatalf("250-byte Return Query Data: %v", err)
			}
		})
	}
}

// The handler and the server's reports see the request as on tcp: the
// client's address, the request's identity, and ServerMetrics and PDUTap.
func TestE2E_ServerTransports_Observability(t *testing.T) {
	for _, scheme := range e2eServerSchemes {
		t.Run(scheme, func(t *testing.T) {
			dev := e2eNewDevice()
			m := &exitedMetrics{}
			var mu sync.Mutex
			var taps []ServerPDUExchange
			srv, cconf := startScheme(t, scheme, dev, func(c *ServerConfig) {
				if scheme == "ascii" {
					// The handler answers for the other unit.
					c.UnitIDs = MustUnitIDSet(e2eUnit, e2eUnit+1)
				}
				c.Metrics = m
				c.PDUTap = ServerPDUTapFunc(func(_ context.Context, ex ServerPDUExchange) {
					mu.Lock()
					defer mu.Unlock()
					taps = append(taps, ex)
				})
			})
			c := openClient(t, cconf)
			ctx := context.Background()
			for range 2 {
				if _, err := c.ReadRegisters(ctx, e2eUnit, 1, 2, HoldingRegister); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := c.ReadRegisters(ctx, e2eUnit+1, 1, 2, HoldingRegister); !errors.Is(err, ErrGWPathUnavailable) {
				t.Fatalf("another unit: %v", err)
			}
			calls := dev.takeCalls()
			if len(calls) != 3 {
				t.Fatalf("handler calls %+v", calls)
			}
			if e2eSerialLine(scheme) {
				if calls[0].ClientAddr != "/dev/server" {
					t.Errorf("ClientAddr %q, want the serial port", calls[0].ClientAddr)
				}
			} else if !strings.HasPrefix(calls[0].ClientAddr, "127.0.0.1:") {
				t.Errorf("ClientAddr %q, want the client's address", calls[0].ClientAddr)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(taps) != 3 {
				t.Fatalf("PDUTap saw %d exchanges, want 3", len(taps))
			}
			if taps[0].ConnectionID == 0 || taps[1].ConnectionID != taps[0].ConnectionID ||
				taps[1].RequestSeq != taps[0].RequestSeq+1 || taps[2].Response[0] != 0x83 {
				t.Errorf("exchanges %+v", taps)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(m.errs) != 1 || !errors.Is(m.errs[0], ErrGWPathUnavailable) {
				t.Errorf("OnError saw %v", m.errs)
			}
			if srv.FramesDropped() != 0 {
				t.Errorf("FramesDropped %d", srv.FramesDropped())
			}
		})
	}
}

// A broadcast (unit id 0) on a serial framing is served and not answered:
// the client times out. On udp, a Modbus/TCP framing, unit 0 is answered as
// on tcp.
func TestE2E_ServerTransports_Broadcast(t *testing.T) {
	for _, scheme := range e2eServerSchemes {
		t.Run(scheme, func(t *testing.T) {
			dev := e2eNewDevice()
			dev.setUnit(0)
			_, cconf := startScheme(t, scheme, dev, nil)
			cconf.Timeout = 200 * time.Millisecond
			c := openClient(t, cconf)
			err := c.WriteRegister(context.Background(), 0, 7, 0x1234)
			if scheme == "udp" {
				if err != nil {
					t.Fatalf("unit 0 on udp: %v", err)
				}
			} else if !errors.Is(err, ErrRequestTimedOut) {
				t.Fatalf("a broadcast: %v, want no answer", err)
			}
			e2eEventually(t, "the write", func() bool { return dev.holdingAt(7, 1)[0] == 0x1234 })
		})
	}
}
