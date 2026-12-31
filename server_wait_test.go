// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Wait says why a server no longer serves: its serial line failed, or it was
// stopped. A server whose line failed serves again once it is stopped and
// started with the port back.
func TestServerWait(t *testing.T) {
	for _, scheme := range []string{"rtu", "ascii"} {
		t.Run(scheme, func(t *testing.T) {
			line := rtuLine(t)
			srv, err := NewServer(&ServerConfig{URL: scheme + ":///dev/server", UnitIDs: MustUnitIDSet(1)}, &unitOneRegisters{})
			if err != nil {
				t.Fatal(err)
			}
			if err := srv.Wait(t.Context()); !errors.Is(err, ErrServerStopped) {
				t.Fatalf("not started: %v", err)
			}
			if err := srv.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Stop() })
			short, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
			defer cancel()
			if err := srv.Wait(short); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("while it serves: %v", err)
			}
			waited := make(chan error, 2)
			for range cap(waited) {
				go func() { waited <- srv.Wait(context.Background()) }()
			}
			_ = line.Close()
			for range cap(waited) {
				if err := <-waited; !errors.Is(err, ErrSerialLineFailed) || errors.Is(err, ErrServerStopped) {
					t.Fatalf("its line failed: %v", err)
				}
			}
			if err := srv.Wait(t.Context()); !errors.Is(err, ErrSerialLineFailed) {
				t.Fatalf("asked after it failed: %v", err)
			}
			_ = srv.Stop()
			if err := srv.Wait(t.Context()); !errors.Is(err, ErrServerStopped) {
				t.Fatalf("stopped: %v", err)
			}

			rtuLine(t)
			if err := srv.Start(); err != nil {
				t.Fatal(err)
			}
			go func() { waited <- srv.Wait(context.Background()) }()
			client, err := New(Config{URL: scheme + ":///dev/client", Timeout: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Open(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Close() }()
			if _, err := client.ReadRegisters(t.Context(), 1, 2, 1, HoldingRegister); err != nil {
				t.Fatalf("after a second start: %v", err)
			}
			_ = srv.Stop()
			if err := <-waited; !errors.Is(err, ErrServerStopped) {
				t.Fatalf("stopped while it was waited for: %v", err)
			}
		})
	}
}

// On a network server Wait returns once it is stopped.
func TestServerWaitNetwork(t *testing.T) {
	srv, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0"}, &unitOneRegisters{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- srv.Wait(context.Background()) }()
	_ = srv.Stop()
	if err := <-waited; !errors.Is(err, ErrServerStopped) {
		t.Fatal(err)
	}
}
