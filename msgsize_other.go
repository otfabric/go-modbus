// SPDX-License-Identifier: MIT

//go:build !windows && !plan9

package modbus

import (
	"errors"
	"syscall"
)

// isMessageTooLarge reports whether err is the read of a datagram larger than
// the buffer. Elsewhere than on Windows such a read is truncated without an
// error; EMSGSIZE is checked in case a platform reports it.
func isMessageTooLarge(err error) bool {
	return errors.Is(err, syscall.EMSGSIZE)
}
