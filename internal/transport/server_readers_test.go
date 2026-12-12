// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/logging"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// memConn is a net.Conn that reads from r and records what is written.
type memConn struct {
	r        io.Reader
	written  bytes.Buffer
	writeErr error
	dlErr    error
	closed   bool
	readDL   time.Time
	writeDL  time.Time
}

func (c *memConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *memConn) Write(p []byte) (int, error) {
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.written.Write(p)
}
func (c *memConn) Close() error                      { c.closed = true; return nil }
func (c *memConn) LocalAddr() net.Addr               { return &net.TCPAddr{} }
func (c *memConn) RemoteAddr() net.Addr              { return &net.TCPAddr{} }
func (c *memConn) SetDeadline(t time.Time) error     { c.readDL, c.writeDL = t, t; return c.dlErr }
func (c *memConn) SetReadDeadline(t time.Time) error { c.readDL = t; return c.dlErr }
func (c *memConn) SetWriteDeadline(t time.Time) error {
	c.writeDL = t
	return c.dlErr
}

// recLogger records the entries logged at warning level.
type recLogger struct {
	logging.Logger
	warnings []string
}

func (l *recLogger) Warnf(format string, args ...any) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func cat(frames ...[]byte) []byte { return bytes.Join(frames, nil) }

func TestRTUStreamReadsEachLengthRule(t *testing.T) {
	queryData := adu.AssembleRTUFrame(1, 0x08, []byte{0, 0, 1, 2, 3, 4})
	for name, c := range map[string]struct {
		frame []byte
		fc    byte
	}{
		"fixed length":                {adu.AssembleRTUFrame(1, 0x03, []byte{0, 1, 0, 2}), 0x03},
		"by its byte count":           {adu.AssembleRTUFrame(1, 0x10, []byte{0, 1, 0, 2, 4, 0, 7, 0, 8}), 0x10},
		"read/write multiple":         {adu.AssembleRTUFrame(1, 0x17, []byte{0, 1, 0, 1, 0, 2, 0, 1, 2, 0, 9}), 0x17},
		"file record":                 {adu.AssembleRTUFrame(1, 0x14, []byte{7, 6, 0, 1, 0, 0, 0, 1}), 0x14},
		"device identification":       {adu.AssembleRTUFrame(1, 0x2B, []byte{0x0E, 1, 0}), 0x2B},
		"other diagnostics":           {adu.AssembleRTUFrame(1, 0x08, []byte{0, 0x0B, 0, 0}), 0x08},
		"return query data":           {queryData, 0x08},
		"return query data, no data":  {adu.AssembleRTUFrame(1, 0x08, []byte{0, 0}), 0x08},
		"vendor diagnostics, 5 bytes": {adu.AssembleRTUFrame(1, 0x08, []byte{0x10, 0x01, 1, 2, 3}), 0x08},
		"vendor diagnostics, no data": {adu.AssembleRTUFrame(1, 0x08, []byte{0x10, 0x01}), 0x08},
		"unknown function code":       {adu.AssembleRTUFrame(1, 0x41, []byte{1, 2, 3}), 0x41},
		"another MEI type":            {adu.AssembleRTUFrame(1, 0x2B, []byte{0x0D, 1}), 0x2B},
	} {
		// The next frame follows at once: ReadFrame reads no byte of it.
		next := adu.AssembleRTUFrame(2, 0x06, []byte{0, 1, 0, 2})
		r := bytes.NewReader(cat(c.frame, next))
		rs := NewRTUStream(&memConn{r: r}, time.Second, logging.NopLogger())
		started := 0
		rs.SetOnFrameStart(func() { started++ })
		req, txn, err := rs.ReadFrame()
		if err != nil || txn != 0 || req.UnitID != 1 || req.FunctionCode != c.fc || len(req.Payload) != len(c.frame)-4 {
			t.Errorf("%s: %+v %d %v", name, req, txn, err)
			continue
		}
		if r.Len() != len(next) || started != 1 {
			t.Errorf("%s: %d bytes left, want %d; frame starts %d", name, r.Len(), len(next), started)
		}
		if req, _, err := rs.ReadFrame(); err != nil || req.UnitID != 2 {
			t.Errorf("%s: the next frame: %+v %v", name, req, err)
		}
		if _, _, err := rs.ReadFrame(); err != io.EOF {
			t.Errorf("%s: at the end: %v, want io.EOF", name, err)
		}
		if _, ok := rs.BadFrame(); ok {
			t.Errorf("%s: a bad frame reported", name)
		}
	}
}

func TestRTUStreamFramesItCannotFrame(t *testing.T) {
	bad := adu.AssembleRTUFrame(7, 0x03, []byte{0, 1, 0, 2})
	bad[len(bad)-1] ^= 0xFF
	oddQuery := append([]byte{1, 0x08, 0, 0}, bytes.Repeat([]byte{0x55}, 300)...)
	noCRC := append([]byte{1, 0x41}, bytes.Repeat([]byte{0xAA}, 300)...)
	for name, c := range map[string]struct {
		data   []byte
		want   error
		length uint16
		fc     bool
	}{
		"bad CRC":                {bad, protocol.ErrBadCRC, 8, true},
		"longer than a frame":    {[]byte{1, 0x10, 0, 0, 0, 0x7B, 0xFF}, protocol.ErrProtocolError, 7, true},
		"no CRC in 256 bytes":    {noCRC, protocol.ErrBadCRC, 256, true},
		"query data without CRC": {oddQuery, protocol.ErrBadCRC, 256, true},
	} {
		l := &recLogger{Logger: logging.NopLogger()}
		rs := NewRTUStream(&memConn{r: bytes.NewReader(c.data)}, time.Second, l)
		if _, _, err := rs.ReadFrame(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		bf, ok := rs.BadFrame()
		if !ok || bf.UnitID != c.data[0] || bf.Length != c.length || bf.HasFunctionCode != c.fc || bf.FunctionCode != c.data[1] {
			t.Errorf("%s: bad frame %+v %v", name, bf, ok)
		}
		if len(l.warnings) != 1 {
			t.Errorf("%s: warnings %q", name, l.warnings)
		}
	}
	// Cut short: the client left inside the frame (not a bad frame).
	for name, data := range map[string][]byte{
		"in the length":   {1, 0x10, 0},
		"in the rest":     {1, 0x03, 0, 1},
		"in a CRC search": {1, 0x41, 1},
		"after one byte":  {1},
	} {
		rs := NewRTUStream(&memConn{r: bytes.NewReader(data)}, time.Second, logging.NopLogger())
		if _, _, err := rs.ReadFrame(); err != io.ErrUnexpectedEOF {
			t.Errorf("%s: %v, want io.ErrUnexpectedEOF", name, err)
		}
		if _, ok := rs.BadFrame(); ok {
			t.Errorf("%s: reported as a bad frame", name)
		}
	}
	// Another read error passes through.
	sentinel := errors.New("reset")
	rs := NewRTUStream(&memConn{r: io.MultiReader(bytes.NewReader([]byte{1, 3}), errReader{sentinel})}, time.Second, logging.NopLogger())
	if _, _, err := rs.ReadFrame(); !errors.Is(err, sentinel) {
		t.Errorf("read error: %v", err)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestRTUStreamWritesAndHooks(t *testing.T) {
	c := &memConn{r: bytes.NewReader(nil)}
	rs := NewRTUStream(c, time.Second, logging.NopLogger())
	if err := rs.WriteFrame(9, &adu.Response{UnitID: 1, FunctionCode: 3, Payload: []byte{2, 0, 7}}); err != nil {
		t.Fatal(err)
	}
	if want := adu.AssembleRTUFrame(1, 3, []byte{2, 0, 7}); !bytes.Equal(c.written.Bytes(), want) || c.writeDL.IsZero() {
		t.Fatalf("wrote % X (deadline %v), want % X", c.written.Bytes(), c.writeDL, want)
	}
	c.dlErr = errors.New("no deadline")
	if err := rs.WriteFrame(0, &adu.Response{UnitID: 1, FunctionCode: 3}); !errors.Is(err, c.dlErr) {
		t.Fatalf("write deadline error: %v", err)
	}
	c.dlErr = nil
	at := time.Now()
	if err := rs.SetReadDeadline(at); err != nil || !c.readDL.Equal(at) {
		t.Fatalf("read deadline %v %v", c.readDL, err)
	}
	if rs.Conn() != c {
		t.Fatal("Conn")
	}
	var recorded *recLogger
	rs.RecordReads(func(l logging.Logger) logging.Logger {
		recorded = &recLogger{Logger: l}
		return recorded
	})
	bad := adu.AssembleRTUFrame(1, 3, []byte{0, 0, 0, 1})
	bad[7] ^= 1
	c.r = bytes.NewReader(bad)
	if _, _, err := rs.ReadFrame(); !errors.Is(err, protocol.ErrBadCRC) || len(recorded.warnings) != 1 {
		t.Fatalf("recorded reads: %v %q", err, recorded.warnings)
	}
	if err := rs.Close(); err != nil || !c.closed {
		t.Fatal("Close")
	}
}

func TestASCIIStreamReadsFramesAndDropsBadOnes(t *testing.T) {
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 1, 0, 2})
	badLRC := adu.AssembleASCIIFrame(2, 0x03, []byte{0, 1, 0, 2})
	badLRC[len(badLRC)-3] ^= 1
	tooLong := append([]byte{':'}, bytes.Repeat([]byte{'0'}, adu.MaxASCIIFrameLength)...)
	data := cat(
		[]byte("noise\r\n"),
		badLRC,
		[]byte(":0103"), // restarted by the next ':'
		[]byte(":01GG\r\n"),
		[]byte(":010\r\n"),
		tooLong, []byte("\r\n"),
		good,
		adu.AssembleASCIIFrame(3, 0x06, []byte{0, 1, 0, 2}),
	)
	var drops []error
	c := &memConn{r: bytes.NewReader(data)}
	as := NewASCIIStream(c, time.Second, logging.NopLogger())
	as.OnDropped = func(err error) { drops = append(drops, err) }
	started := 0
	as.SetOnFrameStart(func() { started++ })
	req, txn, err := as.ReadFrame()
	if err != nil || txn != 0 || req.UnitID != 1 || req.FunctionCode != 3 || !bytes.Equal(req.Payload, []byte{0, 1, 0, 2}) {
		t.Fatalf("%+v %v", req, err)
	}
	if started != 6 {
		// Each ':' starts a frame, the noise before them none.
		t.Fatalf("frame starts %d, want 6", started)
	}
	want := []error{protocol.ErrBadLRC, errASCIIRestarted, protocol.ErrProtocolError, protocol.ErrProtocolError, errASCIITooLong}
	if len(drops) != len(want) {
		t.Fatalf("dropped %v, want %v", drops, want)
	}
	for i := range want {
		if !errors.Is(drops[i], want[i]) {
			t.Errorf("drop %d: %v, want %v", i, drops[i], want[i])
		}
	}
	if req, _, err := as.ReadFrame(); err != nil || req.UnitID != 3 {
		t.Fatalf("the next frame: %+v %v", req, err)
	}
	if _, _, err := as.ReadFrame(); err != io.EOF {
		t.Fatalf("at the end: %v", err)
	}
	if _, ok := as.BadFrame(); ok {
		t.Fatal("BadFrame")
	}
	// The client leaves inside a frame.
	as = NewASCIIStream(&memConn{r: strings.NewReader(":0103")}, time.Second, logging.NopLogger())
	if _, _, err := as.ReadFrame(); err != io.ErrUnexpectedEOF {
		t.Fatalf("cut short: %v", err)
	}
	// Without OnDropped, a dropped frame is only logged.
	l := &recLogger{Logger: logging.NopLogger()}
	as = NewASCIIStream(&memConn{r: bytes.NewReader(cat(badLRC, good))}, time.Second, l)
	if req, _, err := as.ReadFrame(); err != nil || req.UnitID != 1 || len(l.warnings) != 1 {
		t.Fatalf("%+v %v %q", req, err, l.warnings)
	}
}

func TestASCIIStreamWrites(t *testing.T) {
	c := &memConn{r: bytes.NewReader(nil)}
	as := NewASCIIStream(c, time.Second, logging.NopLogger())
	if err := as.WriteFrame(5, &adu.Response{UnitID: 1, FunctionCode: 6, Payload: []byte{0, 1, 0, 2}}); err != nil {
		t.Fatal(err)
	}
	if want := adu.AssembleASCIIFrame(1, 6, []byte{0, 1, 0, 2}); !bytes.Equal(c.written.Bytes(), want) {
		t.Fatalf("wrote %q, want %q", c.written.Bytes(), want)
	}
	c.writeErr = errors.New("broken")
	if err := as.WriteFrame(0, &adu.Response{UnitID: 1, FunctionCode: 6}); !errors.Is(err, c.writeErr) {
		t.Fatalf("write error: %v", err)
	}
}

// lineLink is a serial line for ASCIILine: it delivers chunks; then, while
// a deadline is set, (0, nil) polls until it passes and ErrRequestTimedOut
// after, as the serial port does; without a deadline, the chunks of later,
// then the errors of tail one per read, then io.EOF.
type lineLink struct {
	chunks   [][]byte
	later    [][]byte
	tail     []error
	deadline time.Time
	dlErr    error
	written  bytes.Buffer
	closed   bool
}

func (l *lineLink) Read(p []byte) (int, error) {
	if len(l.chunks) > 0 {
		n := copy(p, l.chunks[0])
		l.chunks = l.chunks[1:]
		return n, nil
	}
	if !l.deadline.IsZero() {
		if time.Now().After(l.deadline) {
			return 0, protocol.ErrRequestTimedOut
		}
		time.Sleep(time.Millisecond)
		return 0, nil
	}
	if len(l.later) > 0 {
		n := copy(p, l.later[0])
		l.later = l.later[1:]
		return n, nil
	}
	if len(l.tail) > 0 {
		err := l.tail[0]
		l.tail = l.tail[1:]
		return 0, err
	}
	return 0, io.EOF
}
func (l *lineLink) Write(p []byte) (int, error)   { return l.written.Write(p) }
func (l *lineLink) Close() error                  { l.closed = true; return nil }
func (l *lineLink) SetDeadline(t time.Time) error { l.deadline = t; return l.dlErr }

func rawASCIILine(l RTULink, timeout time.Duration) *ASCIILine {
	return &ASCIILine{Logger: logging.NopLogger(), Link: l, Timeout: timeout, chunk: make([]byte, 64)}
}

func TestASCIILineReadsFrames(t *testing.T) {
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 1, 0, 2})
	second := adu.AssembleASCIIFrame(0, 0x06, []byte{0, 1, 0, 2})
	badLRC := adu.AssembleASCIIFrame(2, 0x03, []byte{0, 1, 0, 2})
	badLRC[len(badLRC)-3] ^= 1
	// The last read holds the rest of one frame and all of the next.
	link := &lineLink{chunks: [][]byte{
		[]byte("garbage"), badLRC[:5], badLRC[5:], good[:3], cat(good[3:], second),
	}}
	var drops []error
	al := rawASCIILine(link, time.Second)
	al.OnDropped = func(err error) { drops = append(drops, err) }
	req, txn, err := al.ReadRequest()
	if err != nil || txn != 0 || req.UnitID != 1 || !bytes.Equal(req.Payload, []byte{0, 1, 0, 2}) {
		t.Fatalf("%+v %v", req, err)
	}
	if len(drops) != 1 || !errors.Is(drops[0], protocol.ErrBadLRC) {
		t.Fatalf("drops %v", drops)
	}
	// The second frame of the same read.
	if req, _, err := al.ReadRequest(); err != nil || req.UnitID != 0 || req.FunctionCode != 6 {
		t.Fatalf("second: %+v %v", req, err)
	}
	if _, _, err := al.ReadRequest(); !errors.Is(err, ErrLinkClosed) || !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	if err := al.WriteResponse(&adu.Response{UnitID: 1, FunctionCode: 3, Payload: []byte{2, 0, 9}}); err != nil ||
		!bytes.Equal(link.written.Bytes(), adu.AssembleASCIIFrame(1, 3, []byte{2, 0, 9})) {
		t.Fatalf("write: %q %v", link.written.Bytes(), err)
	}
	if err := al.Close(); err != nil || !link.closed {
		t.Fatal("Close")
	}
}

// A frame whose characters stop for longer than Timeout is dropped; the line
// then waits for a frame's first character without a deadline.
func TestASCIILineInterCharacterTimeout(t *testing.T) {
	good := adu.AssembleASCIIFrame(1, 0x03, []byte{0, 1, 0, 2})
	link := &lineLink{chunks: [][]byte{[]byte(":0103")}, later: [][]byte{good}}
	al := rawASCIILine(link, 30*time.Millisecond)
	var drops []error
	al.OnDropped = func(err error) { drops = append(drops, err) }
	start := time.Now()
	req, _, err := al.ReadRequest()
	if err != nil || req.UnitID != 1 {
		t.Fatalf("%+v %v", req, err)
	}
	if time.Since(start) < 30*time.Millisecond {
		t.Fatal("the frame was dropped before the inter-character timeout")
	}
	if len(drops) != 1 || !errors.Is(drops[0], errASCIICutShort) || !errors.Is(drops[0], protocol.ErrProtocolError) {
		t.Fatalf("drops %v", drops)
	}
}

func TestASCIILineErrors(t *testing.T) {
	sentinel := errors.New("unplugged")
	for name, link := range map[string]*lineLink{
		"deadline":   {dlErr: sentinel},
		"read":       {tail: []error{sentinel}},
		"mid-frame":  {chunks: [][]byte{[]byte(":01")}, tail: []error{sentinel}},
		"os timeout": {tail: []error{os.ErrDeadlineExceeded, sentinel}},
	} {
		if _, _, err := rawASCIILine(link, 20*time.Millisecond).ReadRequest(); !errors.Is(err, ErrLinkClosed) {
			t.Errorf("%s: %v, want ErrLinkClosed", name, err)
		}
	}
	// NewASCIILine discards what the line held.
	link := &lineLink{chunks: [][]byte{adu.AssembleASCIIFrame(1, 3, []byte{0, 0, 0, 1})}}
	al := NewASCIILine(link, time.Second, logging.NopLogger())
	if _, _, err := al.ReadRequest(); !errors.Is(err, io.EOF) {
		t.Fatalf("a request received before the server: %v", err)
	}
}

func TestParseMBAPDatagram(t *testing.T) {
	frame := adu.AssembleMBAP(0x1234, 9, 0x03, []byte{0, 1, 0, 2})
	req, txn, err := ParseMBAPDatagram(frame)
	if err != nil || txn != 0x1234 || req.UnitID != 9 || req.FunctionCode != 3 || !bytes.Equal(req.Payload, []byte{0, 1, 0, 2}) {
		t.Fatalf("%+v %d %v", req, txn, err)
	}
	frame[8] = 0xEE
	if req.Payload[0] != 0 {
		t.Fatal("the request aliases the datagram")
	}
	other := adu.AssembleMBAP(1, 1, 3, nil)
	other[2] = 1
	for name, c := range map[string]struct {
		b    []byte
		want error
	}{
		"short":               {frame[:7], protocol.ErrShortFrame},
		"protocol id":         {other, protocol.ErrUnknownProtocolID},
		"length out of range": {[]byte{0, 1, 0, 0, 0, 1, 1, 3}, protocol.ErrInvalidMBAPLength},
		"trailing bytes":      {append(adu.AssembleMBAP(1, 1, 3, []byte{0, 0, 0, 1}), 0), protocol.ErrInvalidMBAPLength},
		"cut short":           {frame[:len(frame)-1], protocol.ErrInvalidMBAPLength},
	} {
		if _, _, err := ParseMBAPDatagram(c.b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if MaxMBAPDatagram != 260 || MaxRTUDatagram != 256 {
		t.Fatalf("maxima %d %d", MaxMBAPDatagram, MaxRTUDatagram)
	}
}

func TestParseRTUDatagram(t *testing.T) {
	frame := adu.AssembleRTUFrame(4, 0x06, []byte{0, 1, 0, 2})
	req, err := ParseRTUDatagram(frame)
	if err != nil || req.UnitID != 4 || req.FunctionCode != 6 || !bytes.Equal(req.Payload, []byte{0, 1, 0, 2}) {
		t.Fatalf("%+v %v", req, err)
	}
	bad := append([]byte(nil), frame...)
	bad[3] ^= 1
	for name, c := range map[string]struct {
		b    []byte
		want error
	}{
		"short":   {frame[:3], protocol.ErrShortFrame},
		"long":    {make([]byte, 257), protocol.ErrProtocolError},
		"bad CRC": {bad, protocol.ErrBadCRC},
	} {
		if _, err := ParseRTUDatagram(c.b); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestTCPServerStreamMethods(t *testing.T) {
	c := &memConn{r: bytes.NewReader([]byte{0, 1, 0, 1, 0, 1, 1})}
	tt := NewTCP(c, time.Second, logging.NopLogger())
	if tt.Conn() != c {
		t.Fatal("Conn")
	}
	started := false
	tt.SetOnFrameStart(func() { started = true })
	var recorded *recLogger
	tt.RecordReads(func(l logging.Logger) logging.Logger { recorded = &recLogger{Logger: l}; return recorded })
	if _, _, err := tt.ReadFrame(); !errors.Is(err, protocol.ErrUnknownProtocolID) || !started || len(recorded.warnings) != 1 {
		t.Fatalf("%v %v %q", err, started, recorded.warnings)
	}
	bf, ok := tt.BadFrame()
	if !ok || bf.TransactionID != 1 || bf.ProtocolID != 1 || bf.Length != 1 || bf.UnitID != 1 || bf.HasFunctionCode {
		t.Fatalf("%+v %v", bf, ok)
	}
}

func TestRTUReadRequestReportsDroppedFrames(t *testing.T) {
	bad := adu.AssembleRTUFrame(1, 0x03, []byte{0, 1, 0, 2})
	bad[len(bad)-1] ^= 0xFF
	rt := rawRTU(&queueLink{data: cat(bad)})
	var drops []error
	rt.OnDropped = func(err error) { drops = append(drops, err) }
	if _, _, err := rt.ReadRequest(); !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
	if len(drops) != 1 || !errors.Is(drops[0], protocol.ErrBadCRC) {
		t.Fatalf("drops %v", drops)
	}
}

// bytesThenErr returns data together with err from its first read, and err
// alone after.
type bytesThenErr struct {
	data []byte
	err  error
}

func (l *bytesThenErr) Read(p []byte) (int, error) {
	n := copy(p, l.data)
	l.data = l.data[n:]
	return n, l.err
}
func (l *bytesThenErr) Write(p []byte) (int, error) { return len(p), nil }
func (l *bytesThenErr) Close() error                { return nil }
func (l *bytesThenErr) SetDeadline(time.Time) error { return nil }

// The bytes of a read that also fails are used before the error ends the
// read: a frame they complete is returned first.
func TestServerReadersUseTheBytesOfAFailedRead(t *testing.T) {
	sentinel := errors.New("unplugged")
	frame := adu.AssembleASCIIFrame(1, 3, []byte{0, 0, 0, 1})
	al := rawASCIILine(&bytesThenErr{data: frame, err: sentinel}, time.Second)
	if req, _, err := al.ReadRequest(); err != nil || req.UnitID != 1 {
		t.Fatalf("%+v %v", req, err)
	}
	if _, _, err := al.ReadRequest(); !errors.Is(err, sentinel) || !errors.Is(err, ErrLinkClosed) {
		t.Fatalf("then: %v", err)
	}
	// On a stream, an error inside a frame other than the end of the
	// stream passes through.
	as := NewASCIIStream(&memConn{r: &bytesThenErr{data: []byte(":01"), err: sentinel}}, time.Second, logging.NopLogger())
	if _, _, err := as.ReadFrame(); !errors.Is(err, sentinel) {
		t.Fatalf("stream: %v", err)
	}
}
