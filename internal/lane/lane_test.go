// SPDX-License-Identifier: MIT

package lane

import (
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
)

// A lane runs its functions in order on a goroutine of its own, which ends
// when none is left; Do never waits; a function that ends the goroutine
// leaves the rest to a new one; beyond the limit, functions are dropped and
// counted, and onDrop is called once the lane catches up.
func TestLane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got []int
		var dropped []int
		l := New(2, func(n int) { dropped = append(dropped, n) })
		if l.Busy() || !Idle() {
			t.Fatal("busy before anything was given")
		}
		block := make(chan struct{})
		l.Do(func() { <-block; got = append(got, 1) })
		synctest.Wait()
		if !l.Busy() || Idle() {
			t.Fatal("not busy while a function blocks")
		}
		if !l.Do(func() { got = append(got, 2) }) || !l.Do(func() { runtime.Goexit() }) {
			t.Fatal("a function within the limit was dropped")
		}
		if l.Do(func() { got = append(got, 99) }) {
			t.Fatal("a function beyond the limit was queued")
		}
		close(block)
		synctest.Wait()
		l.Do(func() { got = append(got, 3) })
		synctest.Wait()
		if want := []int{1, 2, 3}; !slices.Equal(got, want) {
			t.Fatalf("ran %v, want %v", got, want)
		}
		if !slices.Equal(dropped, []int{1}) {
			t.Fatalf("dropped %v, want [1]", dropped)
		}
		if l.Busy() || !Idle() {
			t.Fatal("busy once everything ran")
		}

		// Without onDrop, a drop is only counted away.
		quiet := New(0, nil)
		block = make(chan struct{})
		quiet.Do(func() { <-block })
		synctest.Wait()
		quiet.Do(func() {})
		quiet.Do(func() {})
		close(block)
		synctest.Wait()
		if quiet.Busy() {
			t.Fatal("busy once everything ran")
		}
	})
}
