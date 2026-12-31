// SPDX-License-Identifier: MIT

package transport

import (
	"context"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// broadcastAnswer returns the answer a slave would give to a write, for one
// that is a broadcast (unit id 0) and gets none, or nil for any other request:
// a broadcast is necessarily a write (MODBUS over Serial Line V1.02, 2.1).
func broadcastAnswer(req *adu.Request) *adu.Response {
	if req.UnitID != 0 {
		return nil
	}
	payload := req.Payload
	switch protocol.FunctionCode(req.FunctionCode) {
	case protocol.FCWriteSingleCoil, protocol.FCWriteSingleRegister, protocol.FCMaskWriteRegister, protocol.FCWriteFileRecord:
		// The answer echoes the request.
	case protocol.FCWriteMultipleCoils, protocol.FCWriteMultipleRegisters:
		// The answer is the address and the quantity.
		if len(payload) < 4 {
			return nil
		}
		payload = payload[:4]
	default:
		return nil
	}
	return &adu.Response{UnitID: 0, FunctionCode: req.FunctionCode, Payload: append([]byte(nil), payload...)}
}

// turnaround keeps the line quiet from sent on for delay, the time the slaves
// have to process a broadcast (MODBUS over Serial Line V1.02, 2.4.1).
func turnaround(ctx context.Context, sent time.Time, delay time.Duration) error {
	return sleepCtx(ctx, time.Until(sent.Add(delay)))
}
