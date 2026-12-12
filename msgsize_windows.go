// SPDX-License-Identifier: MIT

package modbus

import (
	"errors"
	"syscall"
)

// wsaeMsgSize is WSAEMSGSIZE, the error of a datagram read into a buffer
// smaller than the datagram (Windows Sockets error 10040).
const wsaeMsgSize syscall.Errno = 10040

// isMessageTooLarge reports whether err is the read of a datagram larger than
// the buffer.
func isMessageTooLarge(err error) bool {
	return errors.Is(err, wsaeMsgSize)
}
