// SPDX-License-Identifier: MIT

package modbus_test

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/otfabric/go-modbus"
)

// memDevice is a connection that answers each FC03 request from memory, so
// that a benchmark measures the client and no system call.
type memDevice struct {
	net.Conn
	out  [260]byte
	r, n int
}

func (c *memDevice) Write(b []byte) (int, error) {
	q := int(binary.BigEndian.Uint16(b[10:]))
	copy(c.out[:], b[:8])
	binary.BigEndian.PutUint16(c.out[4:], uint16(3+2*q))
	c.out[8] = byte(2 * q)
	c.r, c.n = 0, 9+2*q
	return len(b), nil
}

func (c *memDevice) Read(b []byte) (int, error) {
	n := copy(b, c.out[c.r:c.n])
	c.r += n
	return n, nil
}

func (c *memDevice) Close() error                     { return nil }
func (c *memDevice) SetDeadline(time.Time) error      { return nil }
func (c *memDevice) SetReadDeadline(time.Time) error  { return nil }
func (c *memDevice) SetWriteDeadline(time.Time) error { return nil }
func (c *memDevice) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (c *memDevice) RemoteAddr() net.Addr             { return &net.TCPAddr{} }

// BenchmarkClientLogging is one FC03 request of 125 registers through a tcp
// client, excluding the network, by what becomes of its debug entries.
func BenchmarkClientLogging(b *testing.B) {
	handler := func(l slog.Level) slog.Handler {
		return slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: l})
	}
	for _, bc := range []struct {
		name string
		log  modbus.Logger
	}{
		{"none", nil},
		{"slog=info", modbus.NewSlogLogger(handler(slog.LevelInfo))},
		{"slogfields=info", modbus.NewSlogFieldLogger(handler(slog.LevelInfo))},
		{"slog=debug", modbus.NewSlogLogger(handler(slog.LevelDebug))},
	} {
		b.Run(bc.name, func(b *testing.B) {
			c, err := modbus.New(modbus.Config{
				URL: "tcp://127.0.0.1:502", Timeout: time.Second, Logger: bc.log,
				Dialer: func(context.Context, string, string) (net.Conn, error) { return &memDevice{}, nil },
			})
			if err != nil {
				b.Fatal(err)
			}
			if err := c.Open(); err != nil {
				b.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			b.ReportAllocs()
			for b.Loop() {
				if _, err := c.ReadHoldingRegisters(context.Background(), 1, 0, 125); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
