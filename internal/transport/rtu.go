// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// RTULink is the I/O interface for RTU (e.g. serial port or UDP adapter).
type RTULink interface {
	Close() error
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	SetDeadline(time.Time) error
}

// SerialCharTime returns the duration to send one byte at the given baud rate (11 bits per byte).
// Rates above 11 Gbit/s round down to zero, as the integer division does.
func SerialCharTime(rateBps uint) time.Duration {
	rate := uint64(rateBps)
	if rate > uint64(11*time.Second) {
		return 0
	}
	return 11 * time.Second / time.Duration(rate)
}

// discardLink performs a best-effort flush of stale bytes on the link by
// issuing a single bounded read with a short deadline derived from t35.
// This is not an iterative drain — it reads up to 1 KiB and discards the
// result. For typical Modbus frames (max ~256 bytes) this is sufficient.
func discardLink(link RTULink, drainTimeout time.Duration) {
	buf := make([]byte, 1024)
	_ = link.SetDeadline(time.Now().Add(drainTimeout))
	_, _ = io.ReadFull(link, buf)
}

// drainLink discards what the link delivers until it has been quiet for quiet,
// reading for at least minWindow and at most maxWindow. It is used before the
// request that follows a failed or suspect exchange: an answer that is still
// being received is discarded as a whole, rather than cut after a fixed window
// and its tail taken for the start of the next answer (MODBUS over Serial Line
// V1.02, 2.5.1.1: frames are delimited by a silent interval of t3.5).
//
// It returns the number of bytes discarded. A context that ends stops the
// drain before its next read; the caller looks at ctx to tell a drain that was
// cut short from one that found the link quiet.
func drainLink(ctx context.Context, link RTULink, minWindow, quiet, maxWindow time.Duration) int {
	buf := make([]byte, 1024)
	total := 0
	start := time.Now()
	maxWindow = max(maxWindow, minWindow)
	end := minWindow // since start
	for {
		elapsed := time.Since(start)
		if elapsed >= end || elapsed >= maxWindow {
			return total
		}
		if err := link.SetDeadline(start.Add(min(end, maxWindow))); err != nil {
			return total
		}
		if ctxAfterDeadline(ctx) != nil {
			return total
		}
		n, err := link.Read(buf)
		if n > 0 {
			total += n
			end = max(end, time.Since(start)+quiet)
			continue
		}
		if err != nil {
			// A timeout (the window is over) or a broken link: stop either way.
			return total
		}
		// Serial links return (0, nil) on their short poll timeout.
	}
}

// RTU implements Transport over an RTU (serial) link.
// It is NOT safe for concurrent use from multiple goroutines.
// Concurrency safety is provided by the session layer: Engine.execMu
// serializes all calls in single-transport mode.
type RTU struct {
	Logger       logging.Logger
	Link         RTULink
	Timeout      time.Duration
	lastActivity time.Time
	t35          time.Duration
	t1           time.Duration
	// drain is set from the moment a request is written until its answer has
	// been read: if the exchange fails or is abandoned, the answer may still
	// arrive, and must not be read as the answer to the next request. Resync
	// sets it too.
	drain bool
	// verify is set after a drain: the requests that follow first check that
	// the line is quiet, until one finds it so. An answer that arrived after
	// the drain may have been read as the answer to the next request, and that
	// request's own answer would then be waiting on the line.
	verify bool
	// OnAnomaly, when set, receives the bytes discarded before a request
	// (AnomalyDiscarded).
	OnAnomaly AnomalyFunc
	// OnDropped, when set (server use), is told of each request frame
	// ReadRequest dropped.
	OnDropped DroppedFunc
}

// NewRTU returns a new RTU transport.
func NewRTU(link RTULink, addr string, speed uint, timeout time.Duration, log logging.Logger) *RTU {
	t1 := SerialCharTime(speed)
	var t35 time.Duration
	if speed >= 19200 {
		t35 = 1750 * time.Microsecond
	} else {
		t35 = (SerialCharTime(speed) * 35) / 10
	}
	rt := &RTU{
		Logger:  log,
		Link:    link,
		Timeout: timeout,
		t1:      t1,
		t35:     t35,
	}
	discardLink(rt.Link, t35*3)
	return rt
}

// Close closes the link.
func (rt *RTU) Close() error {
	return rt.Link.Close()
}

// Interrupt makes the I/O of a request in flight fail at once with a timeout,
// without closing the link. It may be called from any goroutine.
func (rt *RTU) Interrupt() {
	_ = rt.Link.SetDeadline(time.Unix(1, 0))
}

// Resync makes the next request first discard what the link delivers until it
// is quiet, as after a failed exchange. The session layer calls it when a
// response did not match its request: the link may hold another answer.
func (rt *RTU) Resync() {
	rt.drain = true
}

// drainBeforeRequest discards what is left of an earlier exchange: at least
// 3 x t3.5, and until the line has been silent for t3.5, bounded by the
// request timeout, and cut short when ctx ends. It returns the number of bytes
// discarded.
func (rt *RTU) drainBeforeRequest(ctx context.Context) int {
	return drainLink(ctx, rt.Link, rt.t35*3, rt.t35, rt.Timeout)
}

// sleepCtx sleeps for d, returning early if ctx is cancelled.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	}
}

// record makes the logger and OnAnomaly of rt record their calls in r for
// the request that holds it, and returns what restores them (see recordTo).
func (rt *RTU) record(r *deferred.Recorder) (restore func()) {
	l, f := rt.Logger, rt.OnAnomaly
	rt.Logger, rt.OnAnomaly = recordTo(r, l, f)
	return func() { rt.Logger, rt.OnAnomaly = l, f }
}

// ExecuteRequest sends req and returns the response.
func (rt *RTU) ExecuteRequest(ctx context.Context, req *adu.Request) (*adu.Response, error) {
	if r := deferred.From(ctx); r != nil {
		defer rt.record(r)()
	}
	switch {
	case rt.drain:
		n := rt.drainBeforeRequest(ctx)
		reportDiscarded(rt.OnAnomaly, req, n)
		if err := ctx.Err(); err != nil {
			// The drain was cut short: the next request starts with it again.
			return nil, err
		}
		rt.drain = false
		rt.verify = true
	case rt.verify:
		// Bytes on a line that should be quiet: the last answer read may have
		// been another request's. Keep checking until the line is found quiet.
		n := rt.drainBeforeRequest(ctx)
		reportDiscarded(rt.OnAnomaly, req, n)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rt.verify = n > 0
	}
	deadline := requestDeadline(ctx, rt.Timeout)
	if err := rt.Link.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if err := ctxAfterDeadline(ctx); err != nil {
		return nil, err
	}
	// Unit ID, function code, payload and CRC must fit in one frame: a request
	// that does not is refused here and nothing is written (the ASCII and
	// Modbus/TCP framers refuse it too).
	if 2+len(req.Payload)+2 > adu.MaxRTUFrameLength {
		return nil, protocol.ErrProtocolError
	}
	gap := time.Until(rt.lastActivity.Add(rt.t35))
	if gap > 0 {
		if err := sleepCtx(ctx, gap); err != nil {
			return nil, err
		}
	}
	ts := time.Now()
	frame := adu.AssembleRTUFrame(req.UnitID, req.FunctionCode, req.Payload)
	rt.Logger.Debugf("TX: % X", frame)
	// From here on the request may reach the device, and its answer the link:
	// every return before a complete answer has been read leaves drain set.
	rt.drain = true
	if err := writeFull(rt.Link, frame); err != nil {
		return nil, err
	}
	rt.lastActivity = ts.Add(time.Duration(len(frame)) * rt.t1)
	postTxGap := time.Until(rt.lastActivity.Add(rt.t35))
	if postTxGap > 0 {
		if err := sleepCtx(ctx, postTxGap); err != nil {
			return nil, err
		}
	}
	res, err := rt.readRTUFrame(ctx, deadline)
	switch err {
	case nil:
		rt.drain = false
		rt.Logger.Debugf("RX: unit=0x%02x fc=0x%02x payload=% X", res.UnitID, res.FunctionCode, res.Payload)
	case protocol.ErrBadCRC, protocol.ErrProtocolError, protocol.ErrShortFrame:
		// Wait out the rest of the frame, but not past the request deadline.
		if sleepCtx(ctx, min(time.Duration(adu.MaxRTUFrameLength)*rt.t1, time.Until(deadline))) == nil {
			rt.drainBeforeRequest(ctx)
			// A drain that ctx cut short is repeated before the next request.
			if ctx.Err() == nil {
				rt.drain = false
			}
		}
	}
	if err != protocol.ErrRequestTimedOut {
		rt.lastActivity = time.Now()
	}
	return res, err
}

// ReadRequest reads the next request on the line (server use). It waits for
// a frame's first byte as long as the link lets it, then reads the rest by the
// length the frame says (its function code and byte count), within the time
// the longest frame takes plus Timeout; a request whose length the frame does
// not say ends at the line's silence (t3.5). A frame cut short or whose CRC
// does not match is dropped, with what follows it until the line is silent,
// and the next frame is read.
func (rt *RTU) ReadRequest() (*adu.Request, uint16, error) {
	buf := make([]byte, adu.MaxRTUFrameLength)
	for {
		if err := rt.Link.SetDeadline(time.Time{}); err != nil {
			return nil, 0, err
		}
		if err := readSome(rt.Link, buf[:1]); err != nil {
			return nil, 0, err
		}
		deadline := time.Now().Add(rt.t1*adu.MaxRTUFrameLength + rt.Timeout)
		if err := rt.Link.SetDeadline(deadline); err != nil {
			return nil, 0, err
		}
		n, err := rt.readRequestFrame(buf)
		if err == nil && !adu.ValidateRTUCRC(buf[:n]) {
			err = protocol.ErrBadCRC
		}
		if err != nil {
			if errors.Is(err, ErrLinkClosed) {
				return nil, 0, err
			}
			rt.Logger.Warnf("request frame dropped: %v (% X)", err, buf[:max(n, 1)])
			if rt.OnDropped != nil {
				rt.OnDropped(err)
			}
			drainLink(context.Background(), rt.Link, rt.t35, rt.t35, rt.Timeout)
			continue
		}
		unitID, fc, payload := adu.ParseRTUFrame(buf[:n])
		rt.Logger.Debugf("RX: % X", buf[:n])
		return &adu.Request{UnitID: unitID, FunctionCode: fc, Payload: payload}, 0, nil
	}
}

// ErrLinkClosed is the error ReadRequest returns once its link was closed.
var ErrLinkClosed = errors.New("modbus: the serial line was closed")

// readSome fills b from link, which may return no bytes and no error while it
// waits; a link that fails ends it with ErrLinkClosed wrapping the error.
func readSome(link RTULink, b []byte) error {
	if _, err := io.ReadFull(link, b); err != nil {
		return fmt.Errorf("%w: %w", ErrLinkClosed, err)
	}
	return nil
}

// readRequestFrame reads the rest of a request frame whose first byte is in
// buf, and returns its length.
func (rt *RTU) readRequestFrame(buf []byte) (int, error) {
	have := 1
	for {
		total, need := protocol.RTURequestLength(buf[:have])
		if total == protocol.RTURequestLengthVariable {
			return rt.readUntilSilence(buf, have)
		}
		if total == 0 {
			if _, err := io.ReadFull(rt.Link, buf[have:need]); err != nil {
				return have, midFrameErr(err)
			}
			have = need
			continue
		}
		if total > len(buf) || total < 4 {
			return have, protocol.ErrProtocolError
		}
		if _, err := io.ReadFull(rt.Link, buf[have:total]); err != nil {
			return have, midFrameErr(err)
		}
		return total, nil
	}
}

// readUntilSilence reads a frame of a length it does not know until the line
// is silent for t3.5.
//
// As in readVariableLengthResponse, a read whose deadline passed before it ran
// reports a timeout even when bytes are waiting. A timeout is therefore taken
// for the silence only when the frame read so far is whole (its CRC matches)
// or a second read, with a fresh deadline, times out too.
func (rt *RTU) readUntilSilence(buf []byte, have int) (int, error) {
	silence := max(rt.t35, 20*time.Millisecond)
	quiet := false
	for have < len(buf) {
		if err := rt.Link.SetDeadline(time.Now().Add(silence)); err != nil {
			return have, err
		}
		n, err := rt.Link.Read(buf[have:])
		for n == 0 && err == nil {
			n, err = rt.Link.Read(buf[have:])
		}
		have += n
		if err != nil {
			if os.IsTimeout(err) && !quiet && (have < 4 || !adu.ValidateRTUCRC(buf[:have])) {
				quiet = true
				continue
			}
			break
		}
		quiet = false
	}
	if have < 4 {
		return have, protocol.ErrShortFrame
	}
	return have, nil
}

// WriteResponse writes a response (server use).
func (rt *RTU) WriteResponse(res *adu.Response) error {
	frame := adu.AssembleRTUFrame(res.UnitID, res.FunctionCode, res.Payload)
	rt.Logger.Debugf("TX: % X", frame)
	if err := writeFull(rt.Link, frame); err != nil {
		return err
	}
	rt.lastActivity = time.Now().Add(rt.t1 * time.Duration(len(frame)))
	return nil
}

func (rt *RTU) readRTUFrame(ctx context.Context, deadline time.Time) (*adu.Response, error) {
	rxbuf := make([]byte, adu.MaxRTUFrameLength)
	byteCount, err := io.ReadFull(rt.Link, rxbuf[0:3])
	if (byteCount > 0 || err == nil) && byteCount != 3 {
		return nil, protocol.ErrShortFrame
	}
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	bytesNeeded, err := protocol.ExpectedRTUResponseLength(protocol.FunctionCode(rxbuf[1]), rxbuf[2])
	if err != nil {
		return nil, err
	}
	if bytesNeeded == protocol.RTUResponseLengthVariable {
		switch protocol.FunctionCode(rxbuf[1]) {
		case protocol.FCEncapsulatedInterface:
			if protocol.MEIType(rxbuf[2]) == protocol.MEIReadDeviceIdentification {
				return rt.readDeviceIDResponse(rxbuf[:3])
			}
			return rt.readVariableLengthResponse(ctx, deadline, rxbuf[:3])
		case protocol.FCDiagnostics:
			return rt.readVariableLengthResponse(ctx, deadline, rxbuf[:3])
		default:
			return nil, protocol.ErrProtocolError
		}
	}
	if bytesNeeded == protocol.RTUResponseLengthFIFO {
		if _, err = io.ReadFull(rt.Link, rxbuf[3:4]); err != nil {
			return nil, midFrameErr(err)
		}
		bytesNeeded = (int(rxbuf[2]) << 8) | int(rxbuf[3])
		if bytesNeeded < 0 || 4+bytesNeeded+2 > adu.MaxRTUFrameLength {
			return nil, protocol.ErrProtocolError
		}
		if _, err = io.ReadFull(rt.Link, rxbuf[4:4+bytesNeeded+2]); err != nil {
			return nil, midFrameErr(err)
		}
		frameLen := 4 + bytesNeeded + 2
		if !adu.ValidateRTUCRC(rxbuf[:frameLen]) {
			return nil, protocol.ErrBadCRC
		}
		unitID, fc, payload := adu.ParseRTUFrame(rxbuf[:frameLen])
		return &adu.Response{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
	}
	bytesNeeded += 2
	if byteCount+bytesNeeded > adu.MaxRTUFrameLength {
		return nil, protocol.ErrProtocolError
	}
	n, err := io.ReadFull(rt.Link, rxbuf[3:3+bytesNeeded])
	if err != nil {
		if err = midFrameErr(err); err == protocol.ErrShortFrame {
			rt.Logger.Warnf("expected %v bytes, received %v", bytesNeeded, n)
		}
		return nil, err
	}
	frameLen := 3 + bytesNeeded
	if !adu.ValidateRTUCRC(rxbuf[:frameLen]) {
		return nil, protocol.ErrBadCRC
	}
	unitID, fc, payload := adu.ParseRTUFrame(rxbuf[:frameLen])
	return &adu.Response{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
}

// midFrameErr maps the end of the stream inside a frame, after its header was received, to
// ErrShortFrame: the response was cut short. Other errors (timeouts in particular) pass through.
func midFrameErr(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return protocol.ErrShortFrame
	}
	return err
}

// readDeviceIDResponse reads an FC43/14 Read Device Identification response
// (section 6.21) by its structure, after header (unit, function code, MEI
// type): Read Device ID code, conformity level, More Follows, Next Object Id
// and Number Of Objects, then each object's id, length and value, then the
// CRC. The length is known from the frame, so it does not depend on timing; a
// frame that ends early is ErrShortFrame, and one whose objects run past the
// largest RTU frame is ErrProtocolError. Like the frames of fixed length, it
// reads under the request deadline ExecuteRequest set, which Interrupt cuts
// short.
func (rt *RTU) readDeviceIDResponse(header []byte) (*adu.Response, error) {
	buf := make([]byte, adu.MaxRTUFrameLength)
	offset := copy(buf, header)
	read := func(n int) error {
		if offset+n > len(buf) {
			return protocol.ErrProtocolError
		}
		if _, err := io.ReadFull(rt.Link, buf[offset:offset+n]); err != nil {
			return midFrameErr(err)
		}
		offset += n
		return nil
	}
	// Read Device ID code, conformity level, More Follows, Next Object Id,
	// Number Of Objects.
	if err := read(5); err != nil {
		return nil, err
	}
	for range int(buf[offset-1]) {
		if err := read(2); err != nil { // object id, object length
			return nil, err
		}
		if err := read(int(buf[offset-1])); err != nil {
			return nil, err
		}
	}
	if err := read(2); err != nil {
		return nil, err
	}
	if !adu.ValidateRTUCRC(buf[:offset]) {
		return nil, protocol.ErrBadCRC
	}
	unitID, fc, payload := adu.ParseRTUFrame(buf[:offset])
	return &adu.Response{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
}

// readVariableLengthResponse reads an RTU response whose length is not known
// from the header alone (FC08 diagnostics, FC2B encapsulated interface other
// than Read Device Identification).
// It reads byte-by-byte until an inter-frame silence (t3.5) is detected, then
// validates CRC and parses the frame. A device that trickles bytes cannot keep
// it reading past the request deadline or a cancelled ctx.
//
// A read whose deadline passed before it ran reports a timeout even when bytes
// are waiting (a net.Conn does), so a reader that runs late, on a loaded host,
// would take the middle of a frame for its end. A timeout is therefore taken
// for the silence only when a second read, with a fresh deadline, times out
// too.
func (rt *RTU) readVariableLengthResponse(ctx context.Context, deadline time.Time, header []byte) (*adu.Response, error) {
	const minFrameBytes = 6
	buf := make([]byte, adu.MaxRTUFrameLength)
	copy(buf, header)
	offset := len(header)
	quiet := false
	for offset < adu.MaxRTUFrameLength {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		byteDeadline := time.Now().Add(rt.t35)
		if byteDeadline.After(deadline) {
			byteDeadline = deadline
		}
		if err := rt.Link.SetDeadline(byteDeadline); err != nil {
			return nil, err
		}
		n, readErr := rt.Link.Read(buf[offset : offset+1])
		if n > 0 {
			offset += n
			quiet = false
			continue
		}
		if readErr != nil && os.IsTimeout(readErr) {
			if !time.Now().Before(deadline) {
				return nil, protocol.ErrRequestTimedOut
			}
			if !quiet {
				quiet = true
				continue
			}
			break
		}
		if readErr != nil {
			return nil, readErr
		}
		break
	}
	if offset < minFrameBytes {
		return nil, protocol.ErrShortFrame
	}
	if !adu.ValidateRTUCRC(buf[:offset]) {
		return nil, protocol.ErrBadCRC
	}
	unitID, fc, payload := adu.ParseRTUFrame(buf[:offset])
	return &adu.Response{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
}
