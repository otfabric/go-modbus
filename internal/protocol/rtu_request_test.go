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
	} {
		if total, need := RTURequestLength(c.head); total != c.total || need != c.need {
			t.Errorf("% X: %d %d, want %d %d", c.head, total, need, c.total, c.need)
		}
	}
}
