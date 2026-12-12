// SPDX-License-Identifier: MIT

package transport

import (
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// RTUStream reads RTU request frames (unit id, PDU, CRC; no MBAP header) from
// a stream connection and writes RTU response frames to it: the server of
// rtuovertcp. No specification defines RTU framing over TCP; it follows the
// framing of this library's rtuovertcp client, which writes each request as
// one RTU frame.
//
// A stream keeps no silence between frames, which delimits RTU frames on a
// serial line (MODBUS over Serial Line V1.02, 2.5.1.1). A request is read by
// the length its frame says (protocol.RTURequestLength): its function code
// and byte count. A request whose length the frame does not say (Diagnostics
// Return Query Data, sub-function 00 00, whose data is any N x 2 bytes,
// Modbus Application Protocol V1.1b3 6.8.1; a function code this library does
// not serve; an encapsulated interface other than Read Device
// Identification) ends at the first length at which its CRC matches: every
// even data length for Return Query Data, every length from 4 bytes for the
// others, up to MaxRTUFrameLength. No byte beyond the end of a well-formed
// frame is read. A CRC that matches the bytes read so far by chance (one in
// 65536 per length tried) ends such a frame early: its rest is then read as
// the next frame, whose CRC fails.
//
// A frame whose CRC does not match, or that would be longer than
// MaxRTUFrameLength, leaves the stream without a point at which the next
// frame is known to start: ReadFrame then fails (ErrBadCRC,
// ErrProtocolError), reads nothing more, and the server closes the
// connection. A TCP stream delivers the bytes it carries intact and in order,
// so such a frame is not line noise but a peer out of step.
type RTUStream struct {
	streamConn
	bad    BadFrame
	hasBad bool
}

// NewRTUStream returns an RTUStream on socket whose writes are bounded by
// timeout.
func NewRTUStream(socket net.Conn, timeout time.Duration, log logging.Logger) *RTUStream {
	return &RTUStream{streamConn: streamConn{Logger: log, Socket: socket, Timeout: timeout}}
}

// BadFrame returns the frame ReadFrame could not frame, and whether there was
// one.
func (rs *RTUStream) BadFrame() (BadFrame, bool) { return rs.bad, rs.hasBad }

// ReadFrame reads the next request. The transaction ID is always 0.
func (rs *RTUStream) ReadFrame() (*adu.Request, uint16, error) {
	l := rs.readLog()
	buf := make([]byte, adu.MaxRTUFrameLength)
	if _, err := io.ReadFull(rs.Socket, buf[:1]); err != nil {
		return nil, 0, err
	}
	rs.frameStarted()
	n, err := ReadRTUStreamRequest(rs.Socket, buf)
	if err != nil {
		if errors.Is(err, protocol.ErrBadCRC) || errors.Is(err, protocol.ErrProtocolError) {
			rs.bad = BadFrame{UnitID: buf[0], Length: adu.Uint16(n)}
			if n >= 2 {
				rs.bad.FunctionCode, rs.bad.HasFunctionCode = buf[1], true
			}
			rs.hasBad = true
			l.Warnf("request frame not framed, the stream is out of step: %v (% X)", err, buf[:n])
		}
		return nil, 0, err
	}
	unitID, fc, payload := adu.ParseRTUFrame(buf[:n])
	l.Debugf("RX: % X", buf[:n])
	return &adu.Request{UnitID: unitID, FunctionCode: fc, Payload: payload}, 0, nil
}

// WriteFrame writes res as an RTU frame, with a write deadline of Timeout.
// txnID is not used: RTU frames carry none.
func (rs *RTUStream) WriteFrame(_ uint16, res *adu.Response) error {
	frame := adu.AssembleRTUFrame(res.UnitID, res.FunctionCode, res.Payload)
	rs.Logger.Debugf("TX: % X", frame)
	return rs.write(frame)
}

// ReadRTUStreamRequest reads the rest of an RTU request frame whose first
// byte is in buf[0] from r, a stream, into buf (of MaxRTUFrameLength bytes),
// and returns its length (see RTUStream). On an error it returns the number
// of bytes read. A stream that ends inside the frame fails with
// io.ErrUnexpectedEOF; a CRC that does not match with ErrBadCRC; a frame
// longer than buf with ErrProtocolError (fixed length) or ErrBadCRC (no
// length tried matched).
func ReadRTUStreamRequest(r io.Reader, buf []byte) (int, error) {
	have := 1
	for {
		total, need := protocol.RTURequestLength(buf[:have])
		switch {
		case total == protocol.RTURequestLengthVariable:
			// The data of Return Query Data is N x 2 bytes, from 6 bytes
			// (unit, function code, sub-function, CRC); a reserved or vendor
			// Diagnostics sub-function is tried at every length from 6
			// bytes, the frames of other functions from 4.
			start, step := 4, 1
			if protocol.FunctionCode(buf[1]) == protocol.FCDiagnostics {
				start = 6
				if buf[2] == 0 && buf[3] == 0 {
					step = 2
				}
			}
			return scanRTUCRC(r, buf, have, start, step)
		case total == 0:
			if err := readStream(r, buf[have:need]); err != nil {
				return have, err
			}
			have = need
		case total > len(buf):
			return have, fmt.Errorf("%w: a %d-byte frame, longer than %d bytes", protocol.ErrProtocolError, total, len(buf))
		default:
			if err := readStream(r, buf[have:total]); err != nil {
				return have, err
			}
			if !adu.ValidateRTUCRC(buf[:total]) {
				return total, protocol.ErrBadCRC
			}
			return total, nil
		}
	}
}

// scanRTUCRC reads a frame whose length its first have bytes do not say: it
// ends at the first length, from start bytes and then every step bytes, at
// which its CRC matches.
func scanRTUCRC(r io.Reader, buf []byte, have, start, step int) (int, error) {
	end := start
	for {
		if end > len(buf) {
			return have, fmt.Errorf("%w: no CRC matched within %d bytes", protocol.ErrBadCRC, len(buf))
		}
		if end > have {
			if err := readStream(r, buf[have:end]); err != nil {
				return have, err
			}
			have = end
		}
		if adu.ValidateRTUCRC(buf[:end]) {
			return end, nil
		}
		end += step
	}
}

// readStream fills b from r, inside a frame: a stream that ends there fails
// with io.ErrUnexpectedEOF.
func readStream(r io.Reader, b []byte) error {
	if _, err := io.ReadFull(r, b); err != nil {
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}
