// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
)

// lateLink is a link whose reader is held up once, for stall, between setting
// a deadline of the line's silence and the read it is for: a goroutine that a
// loaded host runs late.
type lateLink struct {
	net.Conn
	stall time.Duration
}

func (l *lateLink) SetDeadline(t time.Time) error {
	err := l.SetReadDeadline(t)
	if d := time.Until(t); l.stall > 0 && d > 0 && d <= 20*time.Millisecond {
		time.Sleep(l.stall)
		l.stall = 0
	}
	return err
}

// A server's reader that runs late does not take the middle of a request for
// its end: the read then reports a timeout although the rest of the frame
// waits. The request (Return Query Data, whose length the frame does not say)
// is returned whole. Up to v1.35.3 it was dropped and its client timed out. A
// reader that is on time returns it after one silence, as before, or at once
// when the frame has the greatest length.
func TestRTUReadRequest_LateReaderKeepsTheFrame(t *testing.T) {
	const silence = 20 * time.Millisecond
	for _, tc := range []struct {
		name        string
		data        int
		stall, want time.Duration
	}{
		{"on time", 10, 0, silence},
		{"on time, longest", 250, 0, 0},
		{"late", 10, 25 * time.Millisecond, 25*time.Millisecond + silence},
		{"late, longest", 250, 25 * time.Millisecond, 25 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				payload := append([]byte{0, 0}, bytes.Repeat([]byte{0xA5}, tc.data)...)
				server, client := net.Pipe()
				defer func() { _ = client.Close(); _ = server.Close() }()
				rt := rawRTU(&lateLink{Conn: server, stall: tc.stall})
				dropped := 0
				rt.OnDropped = func(error) { dropped++ }
				go func() { _, _ = client.Write(adu.AssembleRTUFrame(1, 0x08, payload)) }()
				// Ends a reader that dropped the request and waits for the next.
				end := time.AfterFunc(time.Second, func() { _ = client.Close() })
				defer end.Stop()

				start := time.Now()
				req, _, err := rt.ReadRequest()
				if err != nil || dropped != 0 {
					t.Fatalf("ReadRequest: %v, %d frames dropped; want the request", err, dropped)
				}
				if !bytes.Equal(req.Payload, payload) {
					t.Errorf("payload of %d bytes, want the %d sent", len(req.Payload), len(payload))
				}
				if d := time.Since(start); d != tc.want {
					t.Errorf("returned after %v, want %v", d, tc.want)
				}
			})
		})
	}
}

// A frame that is cut short is still dropped once the line is silent: the
// second read bounds the wait.
func TestRTUReadRequest_CutFrameEndsAtTheSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		defer func() { _ = client.Close(); _ = server.Close() }()
		go func() { _, _ = client.Write(adu.AssembleRTUFrame(1, 0x08, make([]byte, 12))[:9]) }()
		start := time.Now()
		rt := rawRTU(&lateLink{Conn: server})
		n, err := rt.readUntilSilence(make([]byte, adu.MaxRTUFrameLength), 0)
		if d := time.Since(start); n != 9 || err != nil || d != 40*time.Millisecond {
			t.Errorf("read %d bytes, %v after %v; want the 9 sent after two silences of 20ms", n, err, d)
		}
	})
}
