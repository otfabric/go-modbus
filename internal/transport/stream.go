// SPDX-License-Identifier: MIT

package transport

import (
	"net"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/logging"
)

// ServerStream is the framing of the requests a server reads from one stream
// connection: Modbus/TCP (TCP), RTU frames (RTUStream) or ASCII frames
// (ASCIIStream) on an accepted TCP connection. One goroutine reads requests
// with ReadFrame while another answers earlier ones with WriteFrame; the
// caller manages the read deadline (SetReadDeadline).
type ServerStream interface {
	// ReadFrame reads the next request and its MBAP transaction ID (zero
	// for the serial framings, which have none).
	ReadFrame() (*adu.Request, uint16, error)
	// WriteFrame writes res, the answer to the request read with txnID,
	// under a write deadline of the transport's Timeout.
	WriteFrame(txnID uint16, res *adu.Response) error
	// SetReadDeadline sets the deadline of pending and future reads.
	SetReadDeadline(t time.Time) error
	// Close closes the connection.
	Close() error
	// Conn returns the connection.
	Conn() net.Conn
	// SetOnFrameStart sets the function ReadFrame calls as soon as the first
	// byte of a request has been read, before it reads the rest.
	SetOnFrameStart(f func())
	// RecordReads makes ReadFrame log through wrap(the transport's
	// logger) instead of the logger itself.
	RecordReads(wrap func(logging.Logger) logging.Logger)
	// BadFrame returns the last frame ReadFrame could not frame, after which
	// it read nothing more, and whether there was one.
	BadFrame() (BadFrame, bool)
}

// BadFrame is what a server stream read of a frame it could not frame: an
// MBAP header (TransactionID, ProtocolID, Length and UnitID as received), or
// the start of an RTU frame whose CRC did not match or that was longer than
// the longest RTU frame (UnitID, FunctionCode when it was read, and Length,
// the number of bytes read).
type BadFrame struct {
	TransactionID   uint16
	ProtocolID      uint16
	Length          uint16
	UnitID          uint8
	FunctionCode    byte
	HasFunctionCode bool
}

// Conn returns the socket.
func (tt *TCP) Conn() net.Conn { return tt.Socket }

// SetOnFrameStart sets OnFrameStart.
func (tt *TCP) SetOnFrameStart(f func()) { tt.OnFrameStart = f }

// RecordReads sets ReadLogger to wrap(Logger).
func (tt *TCP) RecordReads(wrap func(logging.Logger) logging.Logger) { tt.ReadLogger = wrap(tt.Logger) }

// BadFrame returns the last MBAP header the transport could not frame (see
// LastBadHeader).
func (tt *TCP) BadFrame() (BadFrame, bool) {
	h := tt.badHeader
	return BadFrame{
		TransactionID: adu.BytesToUint16(adu.BigEndian, h[0:2]),
		ProtocolID:    adu.BytesToUint16(adu.BigEndian, h[2:4]),
		Length:        adu.BytesToUint16(adu.BigEndian, h[4:6]),
		UnitID:        h[6],
	}, tt.hasBadHeader
}

// streamConn is what the serial framings on a stream connection (RTUStream,
// ASCIIStream) share: the connection, the logger and the server's hooks.
type streamConn struct {
	Logger  logging.Logger
	Socket  net.Conn
	Timeout time.Duration
	// onFrameStart and readLogger: see ServerStream.
	onFrameStart func()
	readLogger   logging.Logger
}

// Conn returns the socket.
func (s *streamConn) Conn() net.Conn { return s.Socket }

// Close closes the socket.
func (s *streamConn) Close() error { return s.Socket.Close() }

// SetReadDeadline sets the deadline of pending and future reads (zero: none).
func (s *streamConn) SetReadDeadline(t time.Time) error { return s.Socket.SetReadDeadline(t) }

// SetOnFrameStart sets the function ReadFrame calls once the first byte of
// a request has been read.
func (s *streamConn) SetOnFrameStart(f func()) { s.onFrameStart = f }

// RecordReads makes ReadFrame log through wrap(Logger).
func (s *streamConn) RecordReads(wrap func(logging.Logger) logging.Logger) {
	s.readLogger = wrap(s.Logger)
}

// readLog returns the logger of ReadFrame.
func (s *streamConn) readLog() logging.Logger {
	if s.readLogger != nil {
		return s.readLogger
	}
	return s.Logger
}

// frameStarted calls onFrameStart, when it is set.
func (s *streamConn) frameStarted() {
	if s.onFrameStart != nil {
		s.onFrameStart()
	}
}

// write writes frame under a write deadline of Timeout.
func (s *streamConn) write(frame []byte) error {
	if err := s.Socket.SetWriteDeadline(time.Now().Add(s.Timeout)); err != nil {
		return err
	}
	return writeFull(s.Socket, frame)
}
