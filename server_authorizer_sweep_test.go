// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"

	"github.com/otfabric/go-modbus/internal/adu"
)

// A RequestAuthorizer that refuses everything keeps every request from a
// handler: every function code, every FC08 sub-function and every FC43 MEI
// type, sent with a well-formed PDU where the server serves the function code
// and four zero bytes where it does not. The server answers each with an
// exception, or not at all (an exception function code in a request); the
// authorizer is asked about every request a handler would have served.
func TestAuthorizer_RefuseAllSweep(t *testing.T) {
	dev := e2eNewDevice()
	var mu sync.Mutex
	asked := map[FunctionCode]int{}
	ms, err := NewServer(&ServerConfig{
		URL: "tcp://127.0.0.1:0",
		Authorizer: RequestAuthorizerFunc(func(_ context.Context, r *AuthorizationRequest) error {
			mu.Lock()
			asked[r.FunctionCode]++
			mu.Unlock()
			return errors.New("refused")
		}),
	}, dev)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := withConn(context.Background(), connState{id: 1})
	serve := func(fc byte, payload []byte) {
		t.Helper()
		req := &adu.Request{UnitID: e2eUnit, FunctionCode: fc, Payload: payload}
		res, _ := ms.serveRequest(ctx, req, 1, "127.0.0.1:1", "")
		if res != nil && res.FunctionCode != fc|0x80 {
			t.Fatalf("FC 0x%02x % X: answered with FC 0x%02x, want an exception", fc, payload, res.FunctionCode)
		}
	}
	valid := map[byte][]byte{
		0x01: {0, 0, 0, 1}, 0x02: {0, 0, 0, 1}, 0x03: {0, 0, 0, 1}, 0x04: {0, 0, 0, 1},
		0x05: {0, 0, 0xFF, 0}, 0x06: {0, 7, 0xBE, 0xEF}, 0x07: {},
		0x0B: {}, 0x0C: {},
		0x0F: {0, 0, 0, 1, 1, 1}, 0x10: {0, 0, 0, 1, 2, 0, 5}, 0x11: {},
		0x14: {7, 6, 0, 1, 0, 0, 0, 1}, 0x15: {9, 6, 0, 1, 0, 0, 0, 1, 0, 5},
		0x16: {0, 0, 0xFF, 0xFF, 0, 0}, 0x17: {0, 0, 0, 1, 0, 0, 0, 1, 2, 0, 5},
		0x18: {0, 0}, 0x2B: {0x0E, 1, 0},
	}
	for fc := range 256 {
		p, ok := valid[byte(fc)]
		if !ok {
			p = []byte{0, 0, 0, 0}
		}
		serve(byte(fc), p)
	}
	for sub := range 0x10000 {
		serve(byte(FCDiagnostics), []byte{byte(sub >> 8), byte(sub), 0, 0})
	}
	for mei := range 256 {
		serve(byte(FCEncapsulatedInterface), []byte{byte(mei), 1, 0})
	}
	if n := dev.callCount(); n != 0 {
		t.Fatalf("%d requests reached a handler: %+v", n, dev.takeCalls()[:min(n, 5)])
	}
	mu.Lock()
	defer mu.Unlock()
	for fc := range valid {
		if asked[FunctionCode(fc)] == 0 {
			t.Errorf("the authorizer was not asked about FC 0x%02x", fc)
		}
	}
	if asked[FCDiagnostics] != 1+0x10000 {
		t.Errorf("asked %d times about FC08, want once per sub-function and once for the sweep", asked[FCDiagnostics])
	}
}

// allocHandler serves holding registers from a fixed table without
// allocating, so that an allocation budget measures the server.
type allocHandler struct{ regs [125]uint16 }

func (h *allocHandler) HandleCoils(context.Context, *CoilsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}
func (h *allocHandler) HandleDiscreteInputs(context.Context, *DiscreteInputsRequest) ([]bool, error) {
	return nil, ErrIllegalFunction
}
func (h *allocHandler) HandleHoldingRegisters(_ context.Context, r *HoldingRegistersRequest) ([]uint16, error) {
	if r.IsWrite {
		return nil, nil
	}
	return h.regs[:r.Quantity], nil
}
func (h *allocHandler) HandleInputRegisters(context.Context, *InputRegistersRequest) ([]uint16, error) {
	return nil, ErrIllegalFunction
}

// The request path with nothing configured (no Metrics, no Authorizer, no
// PDUTap) costs what it cost before the security hooks existed: the budgets
// are the allocations of serveRequest at v1.23.1, measured with go1.27.4 on
// darwin/arm64 (5, 6 and 6, the request itself included), and v1.24.0
// measures the same. An unset hook must stay free (OBS-R02, PERF-R01).
func TestServeRequest_AllocationBudgetUnset(t *testing.T) {
	ms, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0"}, &allocHandler{})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := withConn(context.Background(), connState{id: 1})
	for _, tc := range []struct {
		name    string
		fc      FunctionCode
		payload []byte
		budget  float64
	}{
		{"FC03", FCReadHoldingRegisters, []byte{0, 0, 0, 1}, 5},
		{"FC06", FCWriteSingleRegister, []byte{0, 7, 0xBE, 0xEF}, 6},
		{"FC16", FCWriteMultipleRegisters, []byte{0, 0, 0, 2, 4, 0, 1, 0, 2}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := testing.AllocsPerRun(1000, func() {
				req := &adu.Request{UnitID: 1, FunctionCode: byte(tc.fc), Payload: tc.payload}
				_, _ = ms.serveRequest(ctx, req, 1, "127.0.0.1:1", "")
			})
			if n > tc.budget {
				t.Errorf("%v allocations per request with %s, budget %v", n, runtime.Version(), tc.budget)
			}
		})
	}
}
