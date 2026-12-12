// SPDX-License-Identifier: MIT

package modbus

import (
	"bytes"
	"errors"
	"io"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
)

func TestUnitIDSet(t *testing.T) {
	s, err := NewUnitIDSet(247, 1, 64, 128)
	if err != nil || !reflect.DeepEqual(s.IDs(), []uint8{1, 64, 128, 247}) || s.IsEmpty() {
		t.Fatalf("%v %v", s.IDs(), err)
	}
	if s.Contains(0) || s.Contains(2) || !s.Contains(64) || s != MustUnitIDSet(1, 64, 128, 247) {
		t.Fatal("Contains or ==")
	}
	if !(UnitIDSet{}).IsEmpty() || (UnitIDSet{}).IDs() != nil {
		t.Fatal("the zero value is not empty")
	}
	for _, ids := range [][]uint8{{0}, {248}, {255}, {3, 4, 3}} {
		var ce *ConfigurationError
		if _, err := NewUnitIDSet(ids...); !errors.As(err, &ce) || ce.Field != "UnitIDs" {
			t.Errorf("%v: %v", ids, err)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("MustUnitIDSet(0) did not panic")
		}
	}()
	MustUnitIDSet(0)
}

func TestServerUnitIDsConfiguration(t *testing.T) {
	h := &unitOneRegisters{}
	units := MustUnitIDSet(1)
	for _, url := range []string{"tcp://127.0.0.1:0", "tcp+tls://127.0.0.1:0", "udp://127.0.0.1:0"} {
		conf := ServerConfig{URL: url, UnitIDs: units}
		if url == "tcp+tls://127.0.0.1:0" {
			conf = e2eServerConfig(t, "tcp+tls", "127.0.0.1:0")
			conf.UnitIDs = units
		}
		var ce *ConfigurationError
		if _, err := NewServer(&conf, h); !errors.As(err, &ce) || ce.Field != "UnitIDs" {
			t.Errorf("%s with UnitIDs: %v", url, err)
		}
	}
	var ce *ConfigurationError
	if _, err := NewServer(&ServerConfig{URL: "ascii:///dev/x"}, h); !errors.As(err, &ce) || ce.Field != "UnitIDs" {
		t.Errorf("ascii without UnitIDs: %v", err)
	}
	for _, url := range []string{"rtu:///dev/x", "ascii:///dev/x", "rtuovertcp://127.0.0.1:0", "asciiovertcp://127.0.0.1:0", "rtuoverudp://127.0.0.1:0"} {
		srv, err := NewServer(&ServerConfig{URL: url, UnitIDs: units}, h)
		if err != nil || !srv.filterUnits || srv.otherUnit(1) || srv.otherUnit(0) || !srv.otherUnit(5) {
			t.Errorf("%s: %v", url, err)
		}
	}
	for _, url := range []string{"rtu:///dev/x", "rtuovertcp://127.0.0.1:0"} {
		srv, err := NewServer(&ServerConfig{URL: url}, h)
		if err != nil || srv.otherUnit(5) {
			t.Errorf("%s without UnitIDs serves every unit: %v", url, err)
		}
	}
}

// unitProbes are the frames of the review of #109, for unit 5, on a line
// whose server is unit 1: another slave's FC03 answer, and a request to it
// with a function the handler does not serve.
func unitProbes(scheme string) map[string][]byte {
	frame := adu.AssembleRTUFrame
	if scheme == "ascii" || scheme == "asciiovertcp" {
		frame = adu.AssembleASCIIFrame
	}
	return map[string][]byte{
		"another slave's answer": frame(5, 0x03, []byte{0x04, 0x00, 0x0A, 0x00, 0x0B}),
		"another slave's FC07":   frame(5, 0x07, nil),
	}
}

// wantSilence fails when conn answers within wait.
func wantSilence(t *testing.T, conn net.Conn, what string, wait time.Duration) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("%s: answered % X (%v)", what, buf[:n], err)
	}
}

// A serial server with UnitIDs is silent to the frames of other slaves: the
// handler does not see them, and the next request to it is answered.
func TestSerialServerUnitIDsIgnoreOtherSlaves(t *testing.T) {
	for _, scheme := range []string{"rtu", "ascii", "rtuovertcp", "asciiovertcp"} {
		t.Run(scheme, func(t *testing.T) {
			h := &unitOneRegisters{}
			h.regs[2] = 0xBEEF
			rec := &transportRecorder{}
			srv, _, line := startSchemeLine(t, scheme, h, func(c *ServerConfig) {
				c.UnitIDs = MustUnitIDSet(1)
				c.Metrics = rec
			})
			if line == nil {
				var err error
				if line, err = net.Dial("tcp", srv.Addr().String()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = line.Close() })
			} else {
				time.Sleep(50 * time.Millisecond) // the server drops what the line holds when it starts
			}
			probes := unitProbes(scheme)
			names := []string{"another slave's answer", "another slave's FC07"}
			if scheme == "rtuovertcp" {
				// Read as a request, an answer fails its CRC, which ends an
				// rtuovertcp connection: a tunnel carries no other slave's
				// answers.
				names = names[1:]
			}
			for _, name := range names {
				_ = line.SetWriteDeadline(time.Now().Add(2 * time.Second))
				if _, err := line.Write(probes[name]); err != nil {
					t.Fatal(err)
				}
				wantSilence(t, line, name, 200*time.Millisecond)
			}
			good, want := adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1}), adu.AssembleRTUFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
			if scheme == "ascii" || scheme == "asciiovertcp" {
				good, want = adu.AssembleASCIIFrame(1, 0x03, []byte{0, 2, 0, 1}), adu.AssembleASCIIFrame(1, 0x03, []byte{2, 0xBE, 0xEF})
			}
			_ = line.SetDeadline(time.Now().Add(3 * time.Second))
			if _, err := line.Write(good); err != nil {
				t.Fatal(err)
			}
			res := make([]byte, len(want))
			if _, err := io.ReadFull(line, res); err != nil || !bytes.Equal(res, want) {
				t.Fatalf("answer % X %v, want % X", res, err, want)
			}
			h.mu.Lock()
			seen := append([]uint8(nil), h.seen...)
			h.mu.Unlock()
			if !reflect.DeepEqual(seen, []uint8{1}) {
				t.Fatalf("the handler saw units %v, want [1]", seen)
			}
			if errs, responses, _, _ := rec.snapshot(); len(errs) != 0 || responses != 1 {
				t.Fatalf("ServerMetrics saw %v and %d responses: another slave's frame was served", errs, responses)
			}
			// Each probe is dropped: by its unit, or (the answer read as an
			// RTU request) by its CRC.
			if n := srv.FramesDropped(); n < uint64(len(names)) {
				t.Fatalf("FramesDropped %d, want at least %d", n, len(names))
			}
		})
	}
}

// rtu without UnitIDs serves every unit, as up to v1.34.x: the request to
// another slave with a function the handler lacks is answered.
func TestRTUServerWithoutUnitIDsServesEveryUnit(t *testing.T) {
	_, _, line := startSchemeLine(t, "rtu", &unitOneRegisters{}, nil)
	time.Sleep(50 * time.Millisecond)
	_ = line.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := line.Write(unitProbes("rtu")["another slave's FC07"]); err != nil {
		t.Fatal(err)
	}
	want := []byte{0x05, 0x87, 0x01, 0xC3, 0xF1}
	res := make([]byte, len(want))
	if _, err := io.ReadFull(line, res); err != nil || !bytes.Equal(res, want) {
		t.Fatalf("answer % X %v, want % X", res, err, want)
	}
}

// rtuoverudp with UnitIDs answers no other unit.
func TestRTUOverUDPServerUnitIDs(t *testing.T) {
	h := &unitOneRegisters{}
	srv, _ := startScheme(t, "rtuoverudp", h, func(c *ServerConfig) { c.UnitIDs = MustUnitIDSet(1) })
	conn := dialUDP(t, srv)
	for name, d := range unitProbes("rtuoverudp") {
		if res := udpExchange(t, conn, d, 150*time.Millisecond); res != nil {
			t.Errorf("%s: answered % X", name, res)
		}
	}
	if res := udpExchange(t, conn, adu.AssembleRTUFrame(1, 0x03, []byte{0, 2, 0, 1}), 2*time.Second); res == nil {
		t.Fatal("unit 1 not answered")
	}
	if n := srv.FramesDropped(); n != 2 {
		t.Fatalf("FramesDropped %d, want 2", n)
	}
}
