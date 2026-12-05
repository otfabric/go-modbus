// SPDX-License-Identifier: MIT

package modbus

import (
	"bytes"
	"runtime"
	"strconv"
)

// testGoroutineID returns the identifier of the calling goroutine, 0 if the
// runtime does not report it. Tests only: the library does not identify
// goroutines (see internal/appframe).
func testGoroutineID() uint64 {
	var buf [64]byte
	rest, ok := bytes.CutPrefix(buf[:runtime.Stack(buf[:], false)], []byte("goroutine "))
	if !ok {
		return 0
	}
	n := bytes.IndexByte(rest, ' ')
	if n < 0 {
		return 0
	}
	id, err := strconv.ParseUint(string(rest[:n]), 10, 64)
	if err != nil {
		return 0
	}
	return id
}
