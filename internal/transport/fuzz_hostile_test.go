// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// Fuzz targets for the client-side response readers of the three framings:
// whatever bytes a hostile device sends, the reader must not panic, must
// consume no more than it was given, and a response it accepts must be one
// the framing can carry.

// hostileConn is a net.Conn whose reads come from a fixed byte string and
// whose writes are discarded.
type hostileConn struct {
	r *bytes.Reader
}

func (c *hostileConn) Read(p []byte) (int, error)       { return c.r.Read(p) }
func (c *hostileConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *hostileConn) Close() error                     { return nil }
func (c *hostileConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *hostileConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (c *hostileConn) SetDeadline(time.Time) error      { return nil }
func (c *hostileConn) SetReadDeadline(time.Time) error  { return nil }
func (c *hostileConn) SetWriteDeadline(time.Time) error { return nil }

func FuzzHostileTCPResponse(f *testing.F) {
	good := adu.AssembleMBAP(1, 0x11, 0x03, []byte{2, 0xAB, 0xCD})
	f.Add(good)
	f.Add(append(adu.AssembleMBAP(9, 0x11, 0x03, []byte{2, 0, 0}), good...))
	f.Add([]byte{0, 1, 0, 1, 0, 6, 0x11, 3, 2, 0, 0, 0, 1, 0, 0, 0, 6, 0x11, 3, 2, 0, 0})
	f.Add([]byte{0, 1, 0, 0, 0xFF, 0xFF, 0x11})
	f.Add([]byte{0, 1, 0, 0, 0, 0, 0x11})
	f.Add([]byte{0, 1, 0, 0, 0, 1, 0x11, 0x83})
	f.Fuzz(func(t *testing.T, data []byte) {
		tt := NewTCP(&hostileConn{r: bytes.NewReader(data)}, time.Second, logging.NopLogger())
		req := &adu.Request{UnitID: 0x11, FunctionCode: 0x03, Payload: []byte{0, 0, 0, 1}}
		res, err := tt.ExecuteRequest(context.Background(), req)
		if err != nil {
			return
		}
		if res.TransactionID != 1 {
			t.Fatalf("accepted transaction ID %d for request 1", res.TransactionID)
		}
		if 2+len(res.Payload) > adu.MBAPLengthMax {
			t.Fatalf("accepted a %d-byte payload", len(res.Payload))
		}
	})
}

func FuzzHostileRTUResponse(f *testing.F) {
	f.Add(adu.AssembleRTUFrame(0x11, 0x03, []byte{2, 0xAB, 0xCD}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x08, []byte{0, 0, 0x12, 0x34}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x2B, []byte{0x0E, 1, 0x81, 0, 0, 1, 0, 1, 'a'}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x2B, []byte{0x0E, 1, 0x81, 0, 0, 3, 0, 4, 'A', 'C', 'M', 'E', 1, 2, 'X', '1', 2, 0}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x2B, []byte{0x0D, 1, 2, 3, 4}))
	f.Add([]byte{0x11, 0x2B, 0x0E, 1, 0x81, 0, 0, 0xFF, 0, 0xFF})
	f.Add(adu.AssembleRTUFrame(0x11, 0x18, []byte{0, 4, 0, 1, 0, 7}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x83, []byte{2}))
	f.Add(adu.AssembleRTUFrame(0x11, 0x07, []byte{0xA5}))
	f.Add([]byte{0x11, 0x18, 0xFF, 0xFF})
	f.Add([]byte{0x11, 0x03, 0xFF})
	f.Fuzz(func(t *testing.T, data []byte) {
		link := &scriptedLink{chunks: [][]byte{append([]byte(nil), data...)}, readErr: io.EOF}
		rt := rawRTU(link)
		res, err := rt.ExecuteRequest(context.Background(), rtuReq())
		if err != nil {
			return
		}
		frame := adu.AssembleRTUFrame(res.UnitID, res.FunctionCode, res.Payload)
		if len(frame) > adu.MaxRTUFrameLength {
			t.Fatalf("accepted a %d-byte RTU frame", len(frame))
		}
		if !bytes.HasPrefix(data, frame) {
			t.Fatalf("accepted % X, which is not the start of the input % X", frame, data)
		}
	})
}

func FuzzHostileASCIIResponse(f *testing.F) {
	f.Add(adu.AssembleASCIIFrame(0x11, 0x03, []byte{2, 0xAB, 0xCD}))
	f.Add(append([]byte("noise:0:"), adu.AssembleASCIIFrame(0x11, 0x03, []byte{2, 0, 1})[1:]...))
	f.Add([]byte(":1103\r\n"))
	f.Add([]byte(":zz\r\n"))
	f.Add(bytes.Repeat([]byte{':', '0'}, 400))
	f.Fuzz(func(t *testing.T, data []byte) {
		link := &scriptedLink{chunks: [][]byte{append([]byte(nil), data...)}, readErr: io.EOF}
		at := NewASCII(link, time.Second, logging.NopLogger())
		res, err := at.ExecuteRequest(context.Background(), asciiReq())
		if err != nil {
			return
		}
		frame := adu.AssembleASCIIFrame(res.UnitID, res.FunctionCode, res.Payload)
		if len(frame) > adu.MaxASCIIFrameLength {
			t.Fatalf("accepted a %d-byte ASCII frame", len(frame))
		}
		if !bytes.Contains(bytes.ToUpper(data), frame) {
			t.Fatalf("accepted %q, which the input %q does not contain", frame, data)
		}
	})
}

// FuzzHostileRTURequest feeds a line's bytes to the server's request reader:
// it never panics, ends when the line does, and every request it returns is a
// frame of at most MaxRTUFrameLength bytes, with a matching CRC, found whole
// in the input.
func FuzzHostileRTURequest(f *testing.F) {
	f.Add(adu.AssembleRTUFrame(1, 0x03, []byte{0, 1, 0, 2}))
	f.Add(adu.AssembleRTUFrame(1, 0x10, []byte{0, 1, 0, 2, 4, 0, 7, 0, 8}))
	f.Add(adu.AssembleRTUFrame(1, 0x17, []byte{0, 1, 0, 1, 0, 2, 0, 1, 2, 0, 9}))
	f.Add(adu.AssembleRTUFrame(1, 0x08, []byte{0, 0, 1, 2, 3, 4}))
	f.Add(adu.AssembleRTUFrame(1, 0x08, []byte{0, 0x0B, 0, 0}))
	f.Add(adu.AssembleRTUFrame(1, 0x14, []byte{7, 6, 0, 1, 0, 0, 0, 1}))
	f.Add(adu.AssembleRTUFrame(1, 0x2B, []byte{0x0E, 1, 0}))
	f.Add(adu.AssembleRTUFrame(1, 0x41, []byte{1, 2, 3}))
	f.Add([]byte{1, 0x10, 0, 0, 0, 0x7B, 0xFF})
	f.Add([]byte{1, 0x03, 0, 1})
	f.Add(append([]byte{0xFF, 0x00}, adu.AssembleRTUFrame(1, 0x06, []byte{0, 1, 0, 2})...))
	f.Fuzz(func(t *testing.T, data []byte) {
		rt := rawRTU(&queueLink{data: append([]byte(nil), data...)})
		for range len(data) + 1 {
			req, _, err := rt.ReadRequest()
			if err != nil {
				if !errors.Is(err, ErrLinkClosed) {
					t.Fatalf("ended with %v, want ErrLinkClosed", err)
				}
				return
			}
			frame := adu.AssembleRTUFrame(req.UnitID, req.FunctionCode, req.Payload)
			if len(frame) > adu.MaxRTUFrameLength {
				t.Fatalf("returned a %d-byte RTU frame", len(frame))
			}
			if !bytes.Contains(data, frame) {
				t.Fatalf("returned % X, which is not in the input % X", frame, data)
			}
		}
		t.Fatalf("more requests than input bytes from % X", data)
	})
}

// FuzzHostileRTUStreamRequest feeds a stream's bytes to the request reader of
// the rtuovertcp server: it never panics, never reads more than the input,
// stops at the first frame it cannot frame (reporting it), and every request
// it returns is a frame of at most MaxRTUFrameLength bytes, with a matching
// CRC, that is the next part of the input.
func FuzzHostileRTUStreamRequest(f *testing.F) {
	f.Add(adu.AssembleRTUFrame(1, 0x03, []byte{0, 1, 0, 2}))
	f.Add(adu.AssembleRTUFrame(1, 0x10, []byte{0, 1, 0, 2, 4, 0, 7, 0, 8}))
	f.Add(append(adu.AssembleRTUFrame(1, 0x08, []byte{0, 0, 1, 2, 3, 4}), adu.AssembleRTUFrame(1, 0x06, []byte{0, 1, 0, 2})...))
	f.Add(adu.AssembleRTUFrame(1, 0x41, []byte{1, 2, 3}))
	f.Add(adu.AssembleRTUFrame(1, 0x2B, []byte{0x0D, 1}))
	f.Add([]byte{1, 0x10, 0, 0, 0, 0x7B, 0xFF})
	f.Add(append([]byte{1, 0x08, 0, 0}, bytes.Repeat([]byte{0x55}, 300)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		rs := NewRTUStream(&memConn{r: r}, time.Second, logging.NopLogger())
		offset := 0
		for range len(data) + 1 {
			req, _, err := rs.ReadFrame()
			if err != nil {
				_, bad := rs.BadFrame()
				switch {
				case err == io.EOF, err == io.ErrUnexpectedEOF:
				case bad && (errors.Is(err, protocol.ErrBadCRC) || errors.Is(err, protocol.ErrProtocolError)):
				default:
					t.Fatalf("ended with %v (bad frame %v)", err, bad)
				}
				return
			}
			frame := adu.AssembleRTUFrame(req.UnitID, req.FunctionCode, req.Payload)
			consumed := len(data) - r.Len()
			if len(frame) > adu.MaxRTUFrameLength || !bytes.Equal(data[offset:consumed], frame) {
				t.Fatalf("returned % X from % X (bytes %d..%d)", frame, data, offset, consumed)
			}
			offset = consumed
		}
		t.Fatalf("more requests than input bytes from % X", data)
	})
}

// FuzzHostileASCIIRequest feeds bytes to the request readers of the
// asciiovertcp and ascii:// servers: they never panic, end when the input
// does, and every request they return is a frame with a matching LRC whose
// characters are in the input; both return the same requests.
func FuzzHostileASCIIRequest(f *testing.F) {
	f.Add(adu.AssembleASCIIFrame(1, 0x03, []byte{0, 1, 0, 2}))
	f.Add([]byte(":0103\r\n:010300010002F9\r\n"))
	f.Add([]byte("noise:01GG\r\n:010\r\n"))
	f.Add(append([]byte{':'}, bytes.Repeat([]byte{'0'}, 600)...))
	f.Add([]byte(":010300010002f9\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		upper := bytes.ToUpper(data)
		var fromStream []*adu.Request
		as := NewASCIIStream(&memConn{r: bytes.NewReader(data)}, time.Second, logging.NopLogger())
		for range len(data) + 1 {
			req, _, err := as.ReadFrame()
			if err != nil {
				if err != io.EOF && err != io.ErrUnexpectedEOF {
					t.Fatalf("stream ended with %v", err)
				}
				break
			}
			frame := adu.AssembleASCIIFrame(req.UnitID, req.FunctionCode, req.Payload)
			if len(frame) > adu.MaxASCIIFrameLength || !bytes.Contains(upper, frame) {
				t.Fatalf("returned %q, which %q does not contain", frame, data)
			}
			fromStream = append(fromStream, req)
		}
		al := rawASCIILine(&queueLink{data: append([]byte(nil), data...)}, time.Second)
		for i := range len(data) + 1 {
			req, _, err := al.ReadRequest()
			if err != nil {
				if !errors.Is(err, ErrLinkClosed) {
					t.Fatalf("line ended with %v", err)
				}
				if i != len(fromStream) {
					t.Fatalf("line returned %d requests, stream %d", i, len(fromStream))
				}
				return
			}
			if i >= len(fromStream) || req.UnitID != fromStream[i].UnitID || req.FunctionCode != fromStream[i].FunctionCode ||
				!bytes.Equal(req.Payload, fromStream[i].Payload) {
				t.Fatalf("line request %d %+v differs from the stream's", i, req)
			}
		}
		t.Fatalf("more requests than input bytes from %q", data)
	})
}

// FuzzHostileDatagramRequest parses one datagram as the udp and rtuoverudp
// servers do: neither parser panics, and a request either parses to exactly
// the datagram it came from or is refused.
func FuzzHostileDatagramRequest(f *testing.F) {
	f.Add(adu.AssembleMBAP(1, 1, 0x03, []byte{0, 1, 0, 2}))
	f.Add(adu.AssembleRTUFrame(1, 0x03, []byte{0, 1, 0, 2}))
	f.Add([]byte{0, 1, 0, 0, 0, 0xFF, 1, 3})
	f.Add(make([]byte, 261))
	f.Fuzz(func(t *testing.T, data []byte) {
		if req, txn, err := ParseMBAPDatagram(data); err == nil {
			if !bytes.Equal(adu.AssembleMBAP(txn, req.UnitID, req.FunctionCode, req.Payload), data) {
				t.Fatalf("MBAP % X parsed to %+v", data, req)
			}
		}
		if req, err := ParseRTUDatagram(data); err == nil {
			if !bytes.Equal(adu.AssembleRTUFrame(req.UnitID, req.FunctionCode, req.Payload), data) {
				t.Fatalf("RTU % X parsed to %+v", data, req)
			}
		}
	})
}
