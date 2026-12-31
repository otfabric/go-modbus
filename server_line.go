// SPDX-License-Identifier: MIT

package modbus

import (
	"errors"
	"fmt"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
)

// ErrSerialLineFailed is matched by the error Server.Wait returns when the
// serial port of an rtu or ascii server failed: the error wraps the port's
// own. Since v1.36.0.
var ErrSerialLineFailed = errors.New("modbus: the server's serial line failed")

// lineTransport is the framing of a serial line a server is a slave on:
// inttrans.RTU (rtu://) or inttrans.ASCIILine (ascii://).
type lineTransport interface {
	ReadRequest() (*adu.Request, uint16, error)
	WriteResponse(res *adu.Response) error
}

// serveLine is an rtu:// or ascii:// server's goroutine on its serial line:
// each request read is served in turn, its answer written unless the request
// was a broadcast (unit id 0) or the handler stays silent. It ends when Stop
// or Shutdown closes the port. id is the ConnectionID of the line's requests
// for this run.
//
// A callback (a handler, the Authorizer, the Logger, a ServerMetrics hook,
// the PDUTap) that calls runtime.Goexit ends this goroutine before its
// request is answered. The line is not given up: unless the server is
// stopping, or a Shutdown called from the callback released it, a new
// goroutine serves the line from the next request on, as the server goes on
// after a TCP connection's callback exited.
//
// The caller added one to run.wg for the goroutine, which turns it into the
// goroutine's share: the goroutine is then counted as a share alone, as a
// connection is, so that a Stop called from one of its callbacks finds at
// most one share running and returns (see Server.Shutdown). Up to v1.34.x it
// also held the count, and such a Stop waited for StopTimeout.
func (ms *Server) serveLine(run *serverRun, lt lineTransport, id ConnectionID, seq *uint64) {
	share := run.wg.newShare()
	run.wg.Done()
	ended := false
	defer func() {
		if !ended && run.ctx.Err() == nil && !share.released.Load() {
			// Counted before the share ends: the run's count does not
			// reach zero in between.
			run.wg.Add(1)
			go ms.serveLine(run, lt, id, seq)
		}
		run.wg.doneShare(share)
	}()
	ms.serveLineRequests(run, share, lt, id, seq)
	ended = true
}

// serveLineRequests reads and serves the requests on the line until it ends.
// seq numbers them across the goroutines that serve the line in one run.
func (ms *Server) serveLineRequests(run *serverRun, share *runShare, lt lineTransport, id ConnectionID, seq *uint64) {
	ctx := withConn(run.ctx, connState{id: id, run: run, share: share, localAddr: ms.conf.URL})
	for {
		req, _, err := lt.ReadRequest()
		if err != nil {
			if run.ctx.Err() == nil {
				run.failure = fmt.Errorf("%w: %w", ErrSerialLineFailed, err)
				close(run.failed)
				ms.logger.Warningf("serial line %s is no longer served: %v", ms.conf.URL, err)
			}
			return
		}
		if run.ctx.Err() != nil || share.released.Load() {
			return
		}
		if ms.otherUnit(req.UnitID) {
			// Another slave's frame (ServerConfig.UnitIDs): ignored, as the
			// slave it addresses answers it (MODBUS over Serial Line V1.02,
			// 2.2). It may be that slave's answer, read as a request.
			ms.frameDropped(nil)
			continue
		}
		var received time.Time
		if ms.conf.PDUTap != nil {
			received = time.Now()
		}
		*seq++
		req.Seq = *seq
		res, _ := ms.serveRequest(ctx, req, 0, ms.conf.URL, "")
		if req.UnitID == 0 {
			// A broadcast is not answered (MODBUS over Serial Line V1.02,
			// 2.1).
			res = nil
		}
		if !share.released.Load() {
			ms.tapServerExchange(ctx, req, res, ms.conf.URL, "", received)
		}
		if res == nil || share.released.Load() {
			continue
		}
		if err := lt.WriteResponse(res); err != nil {
			ms.logger.Warningf("serial line %s: answer not written: %v", ms.conf.URL, err)
		}
	}
}
