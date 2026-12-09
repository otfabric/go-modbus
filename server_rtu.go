// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"fmt"

	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// serveRTU is an rtu:// server's loop on its serial line: each request read is
// served in turn, its answer written unless the request was a broadcast (unit
// id 0) or the handler stays silent. It ends when Stop or Shutdown closes the
// port.
func (ms *Server) serveRTU(run *serverRun, spw *serialPortWrapper) {
	defer run.wg.Done()
	share := run.wg.newShare()
	defer run.wg.doneShare(share)
	rt := inttrans.NewRTU(spw, ms.conf.URL, ms.conf.Speed, ms.conf.Timeout, newLogger(fmt.Sprintf("rtu-server(%s)", ms.conf.URL), ms.conf.Logger))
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
