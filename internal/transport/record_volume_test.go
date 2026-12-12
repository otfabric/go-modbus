// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// One attempt of a TCP request records a bounded number of observations,
// whatever its peer sends: the frames it skips are capped at maxAnomalies, so
// a peer that answers with nothing but wrong frames makes at most one
// anomaly (a security observation) and two warnings per skipped frame, and
// the TX entry. Both stay below the capacities of a Recorder
// (deferred.Limit, deferred.SecurityLimit), so a normal attempt drops
// nothing and a hostile peer cannot make one fill them.
func TestTCPAttemptRecordsBoundedVolume(t *testing.T) {
	const maxOrdinary, maxSecurity = 1 + 2*maxAnomalies, maxAnomalies
	if maxOrdinary >= deferred.Limit || maxSecurity >= deferred.SecurityLimit {
		t.Fatalf("one attempt may record %d ordinary and %d security observations: not below %d and %d",
			maxOrdinary, maxSecurity, deferred.Limit, deferred.SecurityLimit)
	}
	for _, tc := range []struct {
		name string
		// frame returns the i-th frame the peer answers with, for the
		// request's transaction id.
		frame   func(i int, txn uint16) []byte
		wantErr error
	}{
		{"transaction ids", func(_ int, txn uint16) []byte { return mbapFrame(txn+1, 0) }, protocol.ErrBadTransactionID},
		{"protocol ids", func(_ int, txn uint16) []byte { return mbapFrame(txn, 1) }, protocol.ErrUnknownProtocolID},
		{"mixed", func(i int, txn uint16) []byte {
			if i%2 == 0 {
				return mbapFrame(txn, 7)
			}
			return mbapFrame(txn-1, 0)
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, peer := tcpPair(t)
			go func() {
				hdr := make([]byte, 12)
				if _, err := io.ReadFull(peer, hdr); err != nil {
					return
				}
				txn := binary.BigEndian.Uint16(hdr[0:2])
				for i := range 4 * maxAnomalies {
					if _, err := peer.Write(tc.frame(i, txn)); err != nil {
						return
					}
				}
			}()
			log := &callLog{}
			var dropped dropCount
			r := deferred.New(dropped.ordinary).WithSecurity(&dropped.security, dropped.securityReported)
			ctx, cancel := context.WithTimeout(deferred.With(context.Background(), r), 2*time.Second)
			defer cancel()
			tt := NewTCP(client, time.Second, log)
			tt.OnAnomaly = log.anomaly
			_, err := tt.ExecuteRequest(ctx, readRegsReq(0))
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("ExecuteRequest = %v, want %v", err, tc.wantErr)
			}
			n, sec := r.Len()
			if sec != maxAnomalies || n > maxOrdinary {
				t.Errorf("recorded %d ordinary and %d security observations, want at most %d and %d", n, sec, maxOrdinary, maxSecurity)
			}
			r.Flush()
			if dropped.any() {
				t.Errorf("dropped %d ordinary, %d security (%d counted), want nothing", dropped.n, dropped.securityN, dropped.security.Load())
			}
		})
	}
}

// dropCount notes what a Recorder reports it dropped.
type dropCount struct {
	n, securityN int
	security     atomic.Uint64
}

func (d *dropCount) ordinary(n int)         { d.n += n }
func (d *dropCount) securityReported(n int) { d.securityN += n }
func (d *dropCount) any() bool              { return d.n > 0 || d.securityN > 0 || d.security.Load() > 0 }

// mbapFrame is a response frame to a read of one holding register, with the
// transaction id txn and the protocol id proto.
func mbapFrame(txn, proto uint16) []byte {
	frame := []byte{0, 0, 0, 0, 0, 5, 1, 3, 2, 0, 9}
	binary.BigEndian.PutUint16(frame[0:2], txn)
	binary.BigEndian.PutUint16(frame[2:4], proto)
	return frame
}
