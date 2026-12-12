// SPDX-License-Identifier: MIT

package modbus

import (
	"testing"
)

// SerialPort is the open port of an rtu:// or ascii:// client, nil before Open,
// after Close and for the other transports.
func TestClientSerialPort(t *testing.T) {
	for _, url := range []string{"rtu:///dev/ttyUSB0", "ascii:///dev/ttyUSB0"} {
		t.Run(url, func(t *testing.T) {
			recordSerialOpens(t, nil)
			mc, err := New(Config{URL: url})
			if err != nil {
				t.Fatal(err)
			}
			if mc.SerialPort() != nil {
				t.Fatal("a port before Open")
			}
			if err := mc.Open(); err != nil {
				t.Fatal(err)
			}
			if _, ok := mc.SerialPort().(recordedSerialPort); !ok {
				t.Fatalf("SerialPort after Open: %T", mc.SerialPort())
			}
			if err := mc.Close(); err != nil {
				t.Fatal(err)
			}
			if mc.SerialPort() != nil {
				t.Fatal("a port after Close")
			}
		})
	}
	mc, err := New(Config{URL: "tcp://127.0.0.1:1502"})
	if err != nil {
		t.Fatal(err)
	}
	if mc.SerialPort() != nil {
		t.Fatal("a TCP client has a serial port")
	}
}
