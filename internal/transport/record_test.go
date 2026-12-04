// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/logging"
)

// callLog is a Logger and an AnomalyFunc that note what they are called with.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (c *callLog) add(s string) {
	c.mu.Lock()
	c.calls = append(c.calls, s)
	c.mu.Unlock()
}

func (c *callLog) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *callLog) Debugf(f string, a ...any) { c.add("debug " + fmt.Sprintf(f, a...)) }
func (c *callLog) Infof(f string, a ...any)  { c.add("info " + fmt.Sprintf(f, a...)) }
func (c *callLog) Warnf(f string, a ...any)  { c.add("warn " + fmt.Sprintf(f, a...)) }
func (c *callLog) Errorf(f string, a ...any) { c.add("error " + fmt.Sprintf(f, a...)) }

func (c *callLog) anomaly(_ *adu.Request, a Anomaly) { c.add(fmt.Sprintf("anomaly %d", a.Kind)) }

// With a Recorder in the request's context, a transport records its log
// entries and anomalies there instead of making them, and has its own Logger
// and OnAnomaly back once the request has returned.
func TestTransportsRecordToTheRequestsRecorder(t *testing.T) {
	for _, tc := range []struct {
		name string
		// run sets the transport up on a fresh link with l and f, makes it
		// meet an anomaly, and runs one request with ctx.
		run func(t *testing.T, ctx context.Context, l logging.Logger, f AnomalyFunc) (logging.Logger, AnomalyFunc)
	}{
		{"tcp", func(t *testing.T, ctx context.Context, l logging.Logger, f AnomalyFunc) (logging.Logger, AnomalyFunc) {
			client, peer := tcpPair(t)
			go func() {
				// Answer the request with a frame of the previous transaction
				// first, then its own.
				hdr := make([]byte, 12)
				if _, err := io.ReadFull(peer, hdr); err != nil {
					return
				}
				txn := binary.BigEndian.Uint16(hdr[0:2])
				for _, id := range []uint16{txn - 1, txn} {
					frame := []byte{0, 0, 0, 0, 0, 5, 1, 3, 2, 0, 9}
					binary.BigEndian.PutUint16(frame[0:2], id)
					if _, err := peer.Write(frame); err != nil {
						return
					}
				}
			}()
			tt := NewTCP(client, time.Second, l)
			tt.lastTxnID = 7
			tt.OnAnomaly = f
			if _, err := tt.ExecuteRequest(ctx, readRegsReq(0)); err != nil {
				t.Fatal(err)
			}
			return tt.Logger, tt.OnAnomaly
		}},
		{"rtu", func(t *testing.T, ctx context.Context, l logging.Logger, f AnomalyFunc) (logging.Logger, AnomalyFunc) {
			client, peer := tcpPair(t)
			rt := NewRTU(client, "", 19200, time.Second, l)
			rt.OnAnomaly = f
			drainFirst(t, peer, adu.AssembleRTUFrame(1, 3, []byte{2, 0, 9}), rt.Resync)
			go rtuReadRegsAnswer(peer)
			if _, err := rt.ExecuteRequest(ctx, readRegsReq(0)); err != nil {
				t.Fatal(err)
			}
			return rt.Logger, rt.OnAnomaly
		}},
		{"ascii", func(t *testing.T, ctx context.Context, l logging.Logger, f AnomalyFunc) (logging.Logger, AnomalyFunc) {
			client, peer := tcpPair(t)
			at := NewASCII(client, time.Second, l)
			at.OnAnomaly = f
			drainFirst(t, peer, adu.AssembleASCIIFrame(1, 3, []byte{2, 0, 9}), at.Resync)
			go asciiReadRegsAnswer(peer)
			if _, err := at.ExecuteRequest(ctx, readRegsReq(0)); err != nil {
				t.Fatal(err)
			}
			return at.Logger, at.OnAnomaly
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &callLog{}
			r := deferred.New(nil)
			ctx, cancel := context.WithTimeout(deferred.With(context.Background(), r), 2*time.Second)
			defer cancel()
			l, f := tc.run(t, ctx, log, log.anomaly)
			if got := log.snapshot(); len(got) != 0 {
				t.Fatalf("called during the request: %q", got)
			}
			if l != logging.Logger(log) || f == nil {
				t.Fatalf("Logger %T after the request, want its own back", l)
			}
			r.Flush()
			got := log.snapshot()
			anomalies := 0
			for _, c := range got {
				if c == fmt.Sprintf("anomaly %d", AnomalyTransactionID) || c == fmt.Sprintf("anomaly %d", AnomalyDiscarded) {
					anomalies++
				}
			}
			if anomalies == 0 {
				t.Fatalf("delivered %q, want the anomaly", got)
			}
		})
	}
}

// drainFirst puts late on the line and makes the transport drain it before
// its next request.
func drainFirst(t *testing.T, peer io.Writer, late []byte, resync func()) {
	t.Helper()
	if _, err := peer.Write(late); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	resync()
}

// Without a Recorder, recordTo leaves the logger and the function as they are;
// with one, a nil function stays nil.
func TestRecordTo(t *testing.T) {
	log := &callLog{}
	l, f := recordTo(nil, log, log.anomaly)
	if l != logging.Logger(log) || f == nil {
		t.Fatal("recordTo(nil) changed the logger or the function")
	}
	r := deferred.New(nil)
	if _, f := recordTo(r, log, nil); f != nil {
		t.Error("recordTo made a function of nil")
	}
}

// asciiReadRegsAnswer answers every line read from conn with one register.
func asciiReadRegsAnswer(conn io.ReadWriter) {
	b := make([]byte, 1)
	for {
		if _, err := io.ReadFull(conn, b); err != nil {
			return
		}
		if b[0] != '\n' {
			continue
		}
		if _, err := conn.Write(adu.AssembleASCIIFrame(1, 3, []byte{2, 0, 9})); err != nil {
			return
		}
	}
}
