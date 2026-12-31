// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"testing"
	"time"
)

// With Config.BroadcastDelay a write to unit 0 is a broadcast: sent once, not
// waited for an answer, the line quiet for the delay after it, and the next
// request on the line gets its own answer.
func TestClientBroadcast(t *testing.T) {
	const delay = 60 * time.Millisecond
	for _, scheme := range []string{"rtu", "ascii"} {
		t.Run(scheme, func(t *testing.T) {
			rtuLine(t)
			h := &unitOneRegisters{}
			srv, err := NewServer(&ServerConfig{URL: scheme + ":///dev/server", Speed: 115200, UnitIDs: MustUnitIDSet(1)}, h)
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.Stop() }()
			// A retry would send a broadcast twice.
			cl, err := New(Config{URL: scheme + ":///dev/client", Speed: 115200, Timeout: 2 * time.Second, BroadcastDelay: delay, RetryPolicy: NewExponentialBackoff(ExponentialBackoffConfig{MaxAttempts: 3, RetryOnTimeout: true})})
			if err != nil {
				t.Fatal(err)
			}
			if err := cl.Open(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cl.Close() }()

			for name, write := range map[string]func() error{
				"single coil":     func() error { return cl.WriteCoil(t.Context(), 0, 0, true) },
				"coils":           func() error { return cl.WriteCoils(t.Context(), 0, 0, []bool{true, false, true}) },
				"single register": func() error { return cl.WriteRegister(t.Context(), 0, 1, 11) },
				"registers":       func() error { return cl.WriteRegisters(t.Context(), 0, 2, []uint16{12, 13}) },
				"mask write":      func() error { return cl.MaskWriteRegister(t.Context(), 0, 9, 0xF2, 0x25) },
				"file record": func() error {
					return cl.WriteFileRecords(t.Context(), 0, []FileRecord{{FileNumber: 4, RecordNumber: 7, Data: []uint16{1, 2}}})
				},
			} {
				start := time.Now()
				if err := write(); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if d := time.Since(start); d < delay || d > time.Second {
					t.Fatalf("%s took %v, want the delay of %v", name, d, delay)
				}
			}
			if v, err := cl.ReadRegisters(t.Context(), 1, 1, 3, HoldingRegister); err != nil || v[0] != 11 || v[1] != 12 || v[2] != 13 {
				t.Fatalf("read after the broadcasts: %v, %v", v, err)
			}
			h.mu.Lock()
			writes := 0
			for _, u := range h.seen {
				if u == 0 {
					writes++
				}
			}
			h.mu.Unlock()
			if writes < 2 || writes > 4 { // the registers, and what the server makes of the mask write
				t.Fatalf("%d broadcasts reached the registers", writes)
			}

			// A read of unit 0 is no broadcast: it waits for an answer. So does a
			// write whose context ends within the delay.
			short, cancel := context.WithTimeout(t.Context(), delay/2)
			defer cancel()
			if _, err := cl.ReadRegisters(short, 0, 1, 1, HoldingRegister); err == nil {
				t.Fatal("a read of unit 0 was answered")
			}
			short, cancel = context.WithTimeout(t.Context(), delay/2)
			defer cancel()
			if err := cl.WriteRegister(short, 0, 1, 14); err == nil {
				t.Fatal("a write whose context ended within the delay succeeded")
			}
			if v, err := cl.ReadRegisters(t.Context(), 1, 1, 1, HoldingRegister); err != nil || v[0] != 14 {
				t.Fatalf("read after the write cut short: %v, %v", v, err)
			}
		})
	}
}

func TestClientBroadcastDelayConfiguration(t *testing.T) {
	for _, conf := range []Config{
		{URL: "tcp://127.0.0.1:502", BroadcastDelay: time.Millisecond},
		{URL: "rtuovertcp://127.0.0.1:502", BroadcastDelay: time.Millisecond},
		{URL: "rtu:///dev/x", BroadcastDelay: -time.Millisecond},
		{URL: "ascii:///dev/x", BroadcastDelay: MaxTimeout + 1},
	} {
		_, err := New(conf)
		var ce *ConfigurationError
		if !errors.As(err, &ce) || ce.Field != "BroadcastDelay" {
			t.Errorf("%s with %v: %v", conf.URL, conf.BroadcastDelay, err)
		}
	}
	if _, err := New(NewConfig(TransportConfig{URL: "rtu:///dev/x", BroadcastDelay: -1}, ExecutionConfig{}, ObservabilityConfig{})); err == nil {
		t.Error("TransportConfig.BroadcastDelay is not passed on")
	}
}
