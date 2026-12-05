// SPDX-License-Identifier: MIT

package lane

import (
	"runtime"
	"slices"
	"sync/atomic"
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
		var count atomic.Uint64
		l := New(2, &count, func(n int) { dropped = append(dropped, n) })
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
		// Counted at once, while the function that blocks still runs
		// (since v1.32.0).
		if n := count.Load(); n != 1 {
			t.Fatalf("dropped count %d while the lane blocks, want 1", n)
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
		quiet := New(0, nil, nil)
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

// Reached tells when what was queued before a Mark has run, also through a
// function that ends the goroutine; Abandon counts a busy lane once, until
// its goroutine ends; a nil lane has nothing queued.
func TestLaneMarkReachedAbandon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var nilLane *Lane
		select {
		case <-nilLane.Reached(nilLane.Mark()):
		default:
			t.Fatal("a nil lane has something queued")
		}
		var gauge atomic.Int64
		var total atomic.Uint64
		if nilLane.Busy() || nilLane.Abandon(&gauge, &total) {
			t.Fatal("a nil lane is busy")
		}

		l := New(4, nil, func(int) {})
		if l.Abandon(&gauge, &total) {
			t.Fatal("an idle lane was counted")
		}
		block := make(chan struct{})
		l.Do(func() { <-block })
		l.Do(func() { runtime.Goexit() })
		mark := l.Mark()
		if mark != 2 {
			t.Fatalf("Mark = %d, want 2", mark)
		}
		reached := l.Reached(mark)
		before := l.Reached(0)
		select {
		case <-before:
		default:
			t.Fatal("Reached(0) not closed")
		}
		synctest.Wait()
		select {
		case <-reached:
			t.Fatal("reached while the first function blocks")
		default:
		}
		if !l.Abandon(&gauge, &total) || l.Abandon(&gauge, &total) {
			t.Fatal("a busy lane is counted once")
		}
		if gauge.Load() != 1 || total.Load() != 1 {
			t.Fatalf("gauge %d, total %d, want 1, 1", gauge.Load(), total.Load())
		}
		// A drop while it blocks is logged once the lane catches up.
		l.Do(func() { <-block })
		l.Do(func() {})
		l.Do(func() {})
		if l.Do(func() {}) {
			t.Fatal("queued beyond the limit")
		}
		close(block)
		synctest.Wait()
		select {
		case <-reached:
		default:
			t.Fatal("not reached once the functions ran")
		}
		if gauge.Load() != 0 || total.Load() != 1 {
			t.Fatalf("gauge %d, total %d once the lane ended, want 0, 1", gauge.Load(), total.Load())
		}
		if l.Busy() {
			t.Fatal("busy once everything ran")
		}
	})
}

// An onDrop that ends the goroutine leaves the lane to a new one, which
// runs what is queued after.
func TestLaneOnDropExits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		l := New(1, nil, func(int) { calls++; runtime.Goexit() })
		block := make(chan struct{})
		l.Do(func() { <-block })
		l.Do(func() {})
		l.Do(func() {}) // dropped
		close(block)
		synctest.Wait()
		ran := false
		l.Do(func() { ran = true })
		synctest.Wait()
		if calls != 1 || !ran || l.Busy() {
			t.Fatalf("onDrop calls %d, ran %v, busy %v; want 1, true, false", calls, ran, l.Busy())
		}
	})
}
