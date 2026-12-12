// SPDX-License-Identifier: MIT

package transport

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// asciiAssembler assembles Modbus ASCII request frames from the bytes a
// server receives (MODBUS over Serial Line V1.02, 2.5.2.1): a frame starts at
// ':' and ends at LF; bytes outside a frame are ignored; a ':' inside a frame
// discards the frame in progress and starts a new one. A frame that grows
// past MaxASCIIFrameLength characters without its LF is discarded, and so is
// what follows it up to the next ':'. It holds at most one frame.
type asciiAssembler struct {
	buf []byte
	in  bool
}

// errASCIIRestarted, errASCIITooLong and errASCIICutShort are the reasons a
// frame in progress is discarded before its end.
var (
	errASCIIRestarted = fmt.Errorf("%w: a ':' started a new frame inside a frame", protocol.ErrProtocolError)
	errASCIITooLong   = fmt.Errorf("%w: a frame longer than %d characters", protocol.ErrProtocolError, adu.MaxASCIIFrameLength)
	errASCIICutShort  = fmt.Errorf("%w: a frame not complete within the inter-character timeout", protocol.ErrProtocolError)
)

// add takes the next byte b. It returns a complete frame (':' through LF,
// valid until the next call) when b ends one, and the reason a frame in
// progress was discarded when b discards one.
func (a *asciiAssembler) add(b byte) (frame []byte, dropped error) {
	if b == adu.ASCIIFrameStart {
		if a.in {
			dropped = errASCIIRestarted
		}
		a.buf = append(a.buf[:0], b)
		a.in = true
		return nil, dropped
	}
	if !a.in {
		return nil, nil
	}
	a.buf = append(a.buf, b)
	if b == adu.ASCIIFrameLF {
		a.in = false
		return a.buf, nil
	}
	if len(a.buf) >= adu.MaxASCIIFrameLength {
		a.in = false
		a.buf = a.buf[:0]
		return nil, errASCIITooLong
	}
	return nil, nil
}

// reset discards the frame in progress, and reports whether there was one.
func (a *asciiAssembler) reset() bool {
	in := a.in
	a.in = false
	a.buf = a.buf[:0]
	return in
}

// parseASCIIRequest decodes frame, a complete ASCII frame. A frame whose LRC
// does not match fails with ErrBadLRC, one that is malformed (odd or too few
// hex characters, no CR before the LF, a character that is not hex) with
// ErrProtocolError.
func parseASCIIRequest(frame []byte) (*adu.Request, error) {
	unitID, fc, payload, err := adu.ParseASCIIFrame(frame)
	switch {
	case errors.Is(err, adu.ErrASCIIFrameLRC):
		return nil, protocol.ErrBadLRC
	case err != nil:
		return nil, fmt.Errorf("%w: a malformed ASCII frame", protocol.ErrProtocolError)
	}
	return &adu.Request{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
}

// DroppedFunc is told of a request frame a server's reader dropped without
// serving it, and why: its CRC or LRC did not match (ErrBadCRC, ErrBadLRC),
// or it was malformed, too long or cut short (ErrProtocolError, ErrShortFrame).
type DroppedFunc func(err error)

// ASCIIStream reads ASCII request frames from a stream connection and writes
// ASCII response frames to it: the server of asciiovertcp. No specification
// defines ASCII framing over TCP; it follows the framing of this library's
// asciiovertcp client, which writes each request as one ASCII frame. The
// frames delimit themselves (':' ... CR LF), so a frame that is dropped (its
// LRC does not match, it is malformed or too long) leaves the stream in step:
// ReadFrame reports it to OnDropped and reads the next one, as a device on a
// serial line discards a frame with a communication error and answers
// nothing (Modbus Application Protocol V1.1b3, 7).
type ASCIIStream struct {
	streamConn
	// OnDropped, when set, is told of each frame ReadFrame dropped.
	OnDropped DroppedFunc
	r         *bufio.Reader
	asm       asciiAssembler
}

// NewASCIIStream returns an ASCIIStream on socket whose writes are bounded by
// timeout.
func NewASCIIStream(socket net.Conn, timeout time.Duration, log logging.Logger) *ASCIIStream {
	return &ASCIIStream{
		streamConn: streamConn{Logger: log, Socket: socket, Timeout: timeout},
		r:          bufio.NewReaderSize(socket, adu.MaxASCIIFrameLength),
	}
}

// BadFrame reports no frame: a frame ASCIIStream cannot use is dropped, not
// the end of the stream.
func (as *ASCIIStream) BadFrame() (BadFrame, bool) { return BadFrame{}, false }

// ReadFrame reads the next request. The transaction ID is always 0. The
// function set by SetOnFrameStart is called at each ':', the start of a frame.
func (as *ASCIIStream) ReadFrame() (*adu.Request, uint16, error) {
	l := as.readLog()
	for {
		b, err := as.r.ReadByte()
		if err != nil {
			if as.asm.reset() {
				// The client left, or the read ended, inside a frame.
				err = midStreamErr(err)
			}
			return nil, 0, err
		}
		if b == adu.ASCIIFrameStart {
			// Each ':' starts a frame (MODBUS over Serial Line V1.02,
			// 2.5.2.1): the time a request takes to arrive runs from there,
			// not from noise or a frame dropped before it.
			as.frameStarted()
		}
		frame, dropped := as.asm.add(b)
		if dropped != nil {
			as.drop(l, dropped)
		}
		if frame == nil {
			continue
		}
		req, err := parseASCIIRequest(frame)
		if err != nil {
			as.drop(l, err)
			continue
		}
		l.Debugf("RX: unit=0x%02x fc=0x%02x payload=% X", req.UnitID, req.FunctionCode, req.Payload)
		return req, 0, nil
	}
}

// drop reports a frame dropped for err.
func (as *ASCIIStream) drop(l logging.Logger, err error) {
	l.Warnf("request frame dropped: %v", err)
	if as.OnDropped != nil {
		as.OnDropped(err)
	}
}

// WriteFrame writes res as an ASCII frame, with a write deadline of Timeout.
// txnID is not used: ASCII frames carry none.
func (as *ASCIIStream) WriteFrame(_ uint16, res *adu.Response) error {
	frame := adu.AssembleASCIIFrame(res.UnitID, res.FunctionCode, res.Payload)
	as.Logger.Debugf("TX: % X", frame)
	return as.write(frame)
}

// midStreamErr maps the end of a stream inside a frame to
// io.ErrUnexpectedEOF; other errors pass through.
func midStreamErr(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ASCIILine reads ASCII request frames from a serial line and writes ASCII
// response frames to it: the server of ascii://. A frame starts at ':', and
// up to Timeout may pass between two of its characters (the inter-character
// timeout of MODBUS over Serial Line V1.02, 2.5.2.1, one second by default):
// a frame not complete then is dropped. A frame whose LRC does not match, or
// that is malformed or too long, is dropped too (OnDropped), and the next one
// is read.
type ASCIILine struct {
	Logger  logging.Logger
	Link    RTULink
	Timeout time.Duration
	// OnDropped, when set, is told of each frame ReadRequest dropped.
	OnDropped DroppedFunc
	asm       asciiAssembler
	// chunk is the buffer of the link's reads; pending is what of it has not
	// been assembled yet (a request the master sent right after another).
	chunk   []byte
	pending []byte
	// last is when the frame in progress last received a character.
	last time.Time
}

// NewASCIILine returns an ASCIILine on link. Like NewRTU, it discards what
// the link received before.
func NewASCIILine(link RTULink, timeout time.Duration, log logging.Logger) *ASCIILine {
	discardLink(link, asciiDrainWindow)
	return &ASCIILine{Logger: log, Link: link, Timeout: timeout, chunk: make([]byte, adu.MaxASCIIFrameLength)}
}

// Close closes the link.
func (al *ASCIILine) Close() error { return al.Link.Close() }

// ReadRequest reads the next request on the line. The transaction ID is
// always 0. It waits for a frame's first character as long as the link lets
// it; a link that fails ends it with ErrLinkClosed wrapping the error.
func (al *ASCIILine) ReadRequest() (*adu.Request, uint16, error) {
	for {
		for len(al.pending) > 0 {
			b := al.pending[0]
			al.pending = al.pending[1:]
			frame, dropped := al.asm.add(b)
			if dropped != nil {
				al.drop(dropped)
			}
			if al.asm.in {
				al.last = time.Now()
			}
			if frame == nil {
				continue
			}
			req, err := parseASCIIRequest(frame)
			if err != nil {
				al.drop(err)
				continue
			}
			al.Logger.Debugf("RX: unit=0x%02x fc=0x%02x payload=% X", req.UnitID, req.FunctionCode, req.Payload)
			return req, 0, nil
		}
		var deadline time.Time
		if al.asm.in {
			deadline = al.last.Add(al.Timeout)
		}
		if err := al.Link.SetDeadline(deadline); err != nil {
			return nil, 0, fmt.Errorf("%w: %w", ErrLinkClosed, err)
		}
		n, err := al.Link.Read(al.chunk)
		al.pending = al.chunk[:n]
		if err == nil || n > 0 {
			// Serial links return (0, nil) on their short poll timeout; the
			// bytes of a read that also failed are assembled first.
			continue
		}
		if al.asm.in && isTimeout(err) {
			al.asm.reset()
			al.drop(errASCIICutShort)
			continue
		}
		return nil, 0, fmt.Errorf("%w: %w", ErrLinkClosed, err)
	}
}

// drop reports a frame dropped for err.
func (al *ASCIILine) drop(err error) {
	al.Logger.Warnf("request frame dropped: %v", err)
	if al.OnDropped != nil {
		al.OnDropped(err)
	}
}

// WriteResponse writes res as an ASCII frame.
func (al *ASCIILine) WriteResponse(res *adu.Response) error {
	frame := adu.AssembleASCIIFrame(res.UnitID, res.FunctionCode, res.Payload)
	al.Logger.Debugf("TX: % X", frame)
	return writeFull(al.Link, frame)
}

// isTimeout reports whether err is a read deadline that passed: the serial
// port's (ErrRequestTimedOut) or a connection's.
func isTimeout(err error) bool {
	return errors.Is(err, protocol.ErrRequestTimedOut) || errors.Is(err, os.ErrDeadlineExceeded)
}
