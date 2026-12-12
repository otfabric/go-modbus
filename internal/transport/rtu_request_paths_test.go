// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/protocol"
)

// scriptLink is a serial link for the request reader's fault paths. Read
// hands over data, first returning no bytes and no error zeroReads times,
// then readErr (io.EOF when nil) once data is exhausted. The failDeadline-th
// call of SetDeadline (counted from 1, 0 for none) fails with errDeadline.
type scriptLink struct {
	data         []byte
	zeroReads    int
	readErr      error
	failDeadline int
	deadlines    int
}

var errDeadline = errors.New("set deadline failed")

func (l *scriptLink) Close() error                { return nil }
func (l *scriptLink) Write(p []byte) (int, error) { return len(p), nil }
func (l *scriptLink) SetDeadline(time.Time) error {
	l.deadlines++
	if l.deadlines == l.failDeadline {
		return errDeadline
	}
	return nil
}

func (l *scriptLink) Read(p []byte) (int, error) {
	if l.zeroReads > 0 && len(l.data) > 0 {
		l.zeroReads--
		return 0, nil
	}
	if len(l.data) == 0 {
		if l.readErr != nil {
			return 0, l.readErr
		}
		return 0, io.EOF
	}
	n := copy(p, l.data)
	l.data = l.data[n:]
	return n, nil
}

// readRequestRecording reads one request from link and records the frames
// the reader dropped.
func readRequestRecording(link RTULink) (dropped []error, err error) {
	rt := rawRTU(link)
	rt.OnDropped = func(err error) { dropped = append(dropped, err) }
	_, _, err = rt.ReadRequest()
	return dropped, err
}

// A link whose deadline cannot be set ends ReadRequest with that error, before
// the first byte or after it: the reader cannot bound the frame's time.
func TestRTUReadRequestDeadlineFailures(t *testing.T) {
	for _, call := range []int{1, 2} {
		link := &scriptLink{data: []byte{1, 3, 0, 0, 0, 1, 0x84, 0x0A}, failDeadline: call}
		dropped, err := readRequestRecording(link)
		if !errors.Is(err, errDeadline) || len(dropped) != 0 {
			t.Errorf("SetDeadline call %d fails: err %v, dropped %v; want errDeadline, none dropped", call, err, dropped)
		}
	}
}

// A frame of a length the request does not say (a user-defined function code)
// whose silence deadline cannot be set is dropped, and the reader goes on.
func TestRTUReadRequestSilenceDeadlineFailure(t *testing.T) {
	link := &scriptLink{data: []byte{1, 0x41, 1, 2, 3}, failDeadline: 3}
	dropped, err := readRequestRecording(link)
	if !errors.Is(err, ErrLinkClosed) || len(dropped) != 1 || !errors.Is(dropped[0], errDeadline) {
		t.Fatalf("err %v, dropped %v; want the frame dropped with errDeadline, then ErrLinkClosed", err, dropped)
	}
}

// A line closed in the middle of a frame of known length ends ReadRequest at
// once: nothing is dropped or drained on a closed line. (A frame read until
// silence ends at any read error, as at the silence itself.)
func TestRTUReadRequestClosedMidFrame(t *testing.T) {
	for name, data := range map[string][]byte{
		"length by function code": {1, 3, 0},
		"length by byte count":    {1, 0x10, 0},
	} {
		link := &scriptLink{data: data, readErr: ErrLinkClosed}
		dropped, err := readRequestRecording(link)
		if !errors.Is(err, ErrLinkClosed) || len(dropped) != 0 {
			t.Errorf("%s: err %v, dropped %v; want ErrLinkClosed, none dropped", name, err, dropped)
		}
	}
}

// A frame cut short before its byte count (FC16: the count is the 7th byte)
// is dropped as a short frame.
func TestRTUReadRequestCutBeforeByteCount(t *testing.T) {
	dropped, err := readRequestRecording(&scriptLink{data: []byte{1, 0x10, 0, 1}})
	if !errors.Is(err, ErrLinkClosed) || len(dropped) != 1 || !errors.Is(dropped[0], protocol.ErrShortFrame) {
		t.Fatalf("err %v, dropped %v; want one short frame dropped, then ErrLinkClosed", err, dropped)
	}
}

// Until silence: a link that returns no bytes and no error while it waits is
// read again, and a frame of fewer than 4 bytes is dropped as short.
func TestRTUReadRequestUntilSilence(t *testing.T) {
	rt := rawRTU(&scriptLink{data: []byte{1, 0x41, 1, 2, 3, 0xAA, 0xBB}, zeroReads: 2})
	n, err := rt.readUntilSilence(make([]byte, 256), 0)
	if err != nil || n != 7 {
		t.Fatalf("read %d bytes, %v; want 7 bytes across the empty reads", n, err)
	}
	dropped, err := readRequestRecording(&scriptLink{data: []byte{1, 0x41, 2}})
	if !errors.Is(err, ErrLinkClosed) || len(dropped) != 1 || !errors.Is(dropped[0], protocol.ErrShortFrame) {
		t.Fatalf("err %v, dropped %v; want one short frame dropped, then ErrLinkClosed", err, dropped)
	}
}

// drainLink stops, having discarded nothing, when its window is already over,
// when the link's deadline cannot be set (it cannot bound the read) or when
// its context has ended.
func TestDrainLinkStops(t *testing.T) {
	if n := drainLink(context.Background(), &scriptLink{data: []byte{1}}, 0, 0, 0); n != 0 {
		t.Errorf("empty window: discarded %d bytes, want none", n)
	}
	link := &scriptLink{data: []byte{1, 2, 3}, failDeadline: 1}
	if n := drainLink(context.Background(), link, time.Second, time.Second, time.Second); n != 0 || len(link.data) != 3 {
		t.Errorf("deadline failure: discarded %d bytes, %d left; want nothing read", n, len(link.data))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	link = &scriptLink{data: []byte{1, 2, 3}}
	if n := drainLink(ctx, link, time.Second, time.Second, time.Second); n != 0 || len(link.data) != 3 {
		t.Errorf("ended context: discarded %d bytes, %d left; want nothing read", n, len(link.data))
	}
}

// idleLink returns no bytes and no error: a line that has ended its frame.
type idleLink struct{ scriptLink }

func (*idleLink) Read([]byte) (int, error) { return 0, nil }

// A variable-length answer (FC08) that ends before 6 bytes is short.
func TestRTUVariableLengthResponseShort(t *testing.T) {
	rt := rawRTU(&idleLink{})
	_, err := rt.readVariableLengthResponse(context.Background(), time.Now().Add(time.Second), []byte{1, 8, 0})
	if !errors.Is(err, protocol.ErrShortFrame) {
		t.Fatalf("%v, want ErrShortFrame", err)
	}
}
