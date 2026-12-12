// SPDX-License-Identifier: MIT

package protocol

import "testing"

func TestRTURequestLength(t *testing.T) {
	for _, c := range []struct {
		head        []byte
		total, need int
	}{
		{[]byte{1}, 0, 2},
		{[]byte{1, 0x03}, 8, 2},
		{[]byte{1, 0x07}, 4, 2},
		{[]byte{1, 0x16}, 10, 2},
		{[]byte{1, 0x18}, 6, 2},
		{[]byte{1, 0x10}, 0, 7},
		{[]byte{1, 0x10, 0, 0, 0, 2, 4}, 13, 7},
		{[]byte{1, 0x0F, 0, 0, 0, 9, 2}, 11, 7},
		{[]byte{1, 0x17}, 0, 11},
		{[]byte{1, 0x17, 0, 0, 0, 1, 0, 2, 0, 1, 2}, 15, 11},
		{[]byte{1, 0x14}, 0, 3},
		{[]byte{1, 0x14, 7}, 12, 3},
		{[]byte{1, 0x2B}, 0, 3},
		{[]byte{1, 0x2B, 0x0E}, 7, 3},
		{[]byte{1, 0x2B, 0x0D}, RTURequestLengthVariable, 2},
		{[]byte{1, 0x41}, RTURequestLengthVariable, 2},
		// Diagnostics: Return Query Data (00 00) carries any N x 2 bytes.
		{[]byte{1, 0x08}, 0, 4},
		{[]byte{1, 0x08, 0}, 0, 4},
		{[]byte{1, 0x08, 0, 0}, RTURequestLengthVariable, 4},
		{[]byte{1, 0x08, 0, 0x0B}, 8, 4},
		{[]byte{1, 0x08, 0, 0x01}, 8, 4},
		{[]byte{1, 0x08, 0, 0x04}, 8, 4},
		{[]byte{1, 0x08, 0, 0x0A}, 8, 4},
		{[]byte{1, 0x08, 0, 0x12}, 8, 4},
		{[]byte{1, 0x08, 0, 0x14}, 8, 4},
		// Reserved and vendor sub-functions: their data is unknown.
		{[]byte{1, 0x08, 0, 0x05}, RTURequestLengthVariable, 4},
		{[]byte{1, 0x08, 0, 0x13}, RTURequestLengthVariable, 4},
		{[]byte{1, 0x08, 0, 0x15}, RTURequestLengthVariable, 4},
		{[]byte{1, 0x08, 0x10, 0x01}, RTURequestLengthVariable, 4},
	} {
		if total, need := RTURequestLength(c.head); total != c.total || need != c.need {
			t.Errorf("% X: %d %d, want %d %d", c.head, total, need, c.total, c.need)
		}
	}
}
