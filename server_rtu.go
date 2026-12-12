// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"

	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// serveRTU is an rtu:// server's goroutine on its serial line: each request
// read is served in turn, its answer written unless the request was a
// broadcast (unit id 0) or the handler stays silent. It ends when Stop or
// Shutdown closes the port.
//
// A callback (a handler, the Authorizer, the Logger, a ServerMetrics hook)
// that calls runtime.Goexit ends this goroutine before its request is
// answered. The line is not given up: unless the server is stopping, or a
// Shutdown called from the callback released it, a new goroutine serves the
// line from the next request on, as the server goes on after a TCP
// connection's callback exited.
func (ms *Server) serveRTU(run *serverRun, rt *inttrans.RTU) {
	defer run.wg.Done()
	share := run.wg.newShare()
	ended := false
	defer func() {
		run.wg.doneShare(share)
		if !ended && run.ctx.Err() == nil && !share.released.Load() {
			run.wg.Add(1)
			go ms.serveRTU(run, rt)
		}
	}()
	ms.serveRTULine(run, share, rt)
	ended = true
}

// serveRTULine reads and serves the requests on the line until it ends.
func (ms *Server) serveRTULine(run *serverRun, share *runShare, rt *inttrans.RTU) {
	ctx := context.WithValue(run.ctx, connKey{}, connState{run: run, share: share, localAddr: ms.conf.URL})
	var seq uint64
	for {
		req, _, err := rt.ReadRequest()
		if err != nil {
			if run.ctx.Err() == nil && !errors.Is(err, inttrans.ErrLinkClosed) {
				ms.logger.Warningf("serial line %s: %v", ms.conf.URL, err)
			}
			return
		}
		if run.ctx.Err() != nil || share.released.Load() {
			return
		}
		seq++
		req.Seq = seq
		res, _ := ms.serveRequest(ctx, req, 0, ms.conf.URL, "")
		if res == nil || req.UnitID == 0 {
			continue
		}
		if err := rt.WriteResponse(res); err != nil {
			ms.logger.Warningf("serial line %s: answer not written: %v", ms.conf.URL, err)
		}
	}
}
