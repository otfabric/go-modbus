// SPDX-License-Identifier: MIT

package modbus

// isMessageTooLarge reports whether err is the read of a datagram larger than
// the buffer. Plan 9 has no EMSGSIZE; a truncated read fills the buffer and
// is caught by the n == len(b) check of the datagram reader.
func isMessageTooLarge(error) bool {
	return false
}
