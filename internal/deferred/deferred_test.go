// SPDX-License-Identifier: MIT

package deferred

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"testing"
)

// A nil Recorder, and a closed one, run what they are given at once.
func TestDoWithoutRecording(t *testing.T) {
	var ran int
	var r *Recorder
	r.Do(func() { ran++ })
	Do(context.Background(), func() { ran++ })
	r.Flush()
	r.Close()

	r = New(nil)
	r.Close()
	r.Do(func() { ran++ })
	if ran != 3 {
		t.Fatalf("ran %d, want 3", ran)
	}
}

// What is recorded runs at Flush, in order, on the caller's goroutine, and
// only once.
func TestFlushRunsInOrder(t *testing.T) {
	r := New(nil)
	ctx := With(context.Background(), r)
	if From(ctx) != r {
		t.Fatal("From does not return the Recorder With stored")
	}
	if From(context.Background()) != nil {
		t.Fatal("From returns a Recorder for a context without one")
	}
	var got []int
	for i := range 3 {
		Do(ctx, func() { got = append(got, i) })
	}
	if len(got) != 0 {
		t.Fatalf("ran %v before Flush", got)
	}
	r.Flush()
	r.Flush()
	if !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Fatalf("ran %v, want [0 1 2] once", got)
	}
}

// Beyond Limit, what is recorded is dropped and counted; the count is
// reported once, after the delivery.
func TestLimitDropsAndCounts(t *testing.T) {
	var reported []int
	var ran int
	r := New(func(n int) { reported = append(reported, n) })
	for range Limit + 5 {
		r.Do(func() { ran++ })
	}
	r.Flush()
	if ran != Limit || !reflect.DeepEqual(reported, []int{5}) {
		t.Fatalf("ran %d, reported %v, want %d and [5]", ran, reported, Limit)
	}
	r.Flush()
	if len(reported) != 1 {
		t.Fatalf("reported %v, want the drop once", reported)
	}
	// Without onDrop the drop is only not run.
	r = New(nil)
	for range Limit + 1 {
		r.Do(func() {})
	}
	r.Flush()
}

// Close delivers until nothing is left, also what the delivered functions
// record meanwhile, and runs what is recorded afterwards at once.
func TestCloseDeliversWhatDeliveryRecords(t *testing.T) {
	r := New(nil)
	var got []string
	r.Do(func() {
		got = append(got, "first")
		r.Do(func() { got = append(got, "recorded during delivery") })
	})
	r.Close()
	r.Do(func() { got = append(got, "after close") })
	want := []string{"first", "recorded during delivery", "after close"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Append moves what one Recorder holds, drop count included, into another,
// up to Limit; into a nil or closed one it hands it back to run.
func TestAppend(t *testing.T) {
	var got []string
	var reported []int
	onDrop := func(n int) { reported = append(reported, n) }

	from := New(nil)
	from.Do(func() { got = append(got, "a") })
	to := New(onDrop)
	if left := to.Append(from); left != nil {
		t.Fatalf("Append into an open Recorder left %d", len(left))
	}
	to.Flush()
	if !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("got %q after Flush, want [a]", got)
	}

	// Into a nil Recorder: everything is handed back.
	got = nil
	from.Do(func() { got = append(got, "b") })
	var none *Recorder
	for _, fn := range none.Append(from) {
		fn()
	}
	if !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("got %q from a nil Recorder, want [b]", got)
	}

	// Beyond Limit in the target, and the source's own drops, are counted.
	for range Limit + 2 {
		from.Do(func() {})
	}
	to = New(onDrop)
	to.Do(func() {})
	if left := to.Append(from); left != nil {
		t.Fatalf("left %d", len(left))
	}
	reported = nil
	to.Flush()
	if !reflect.DeepEqual(reported, []int{3}) {
		t.Fatalf("reported %v, want [3]: two dropped by the source, one by the target", reported)
	}

	// Into a closed Recorder: handed back, with the drop report last.
	for range Limit + 1 {
		from.Do(func() {})
	}
	to = New(onDrop)
	to.Close()
	reported = nil
	left := to.Append(from)
	if len(left) != Limit+1 {
		t.Fatalf("left %d, want %d and the drop report", len(left), Limit+1)
	}
	for _, fn := range left {
		fn()
	}
	if !reflect.DeepEqual(reported, []int{1}) {
		t.Fatalf("reported %v, want [1]", reported)
	}

	// Into a closed Recorder without onDrop, or with nothing dropped.
	from.Do(func() {})
	closed := New(nil)
	closed.Close()
	if left := closed.Append(from); len(left) != 1 {
		t.Fatalf("left %d, want 1", len(left))
	}
}

type lines []string

func (l *lines) Debugf(f string, a ...any) { *l = append(*l, "D "+fmt.Sprintf(f, a...)) }
func (l *lines) Infof(f string, a ...any)  { *l = append(*l, "I "+fmt.Sprintf(f, a...)) }
func (l *lines) Warnf(f string, a ...any)  { *l = append(*l, "W "+fmt.Sprintf(f, a...)) }
func (l *lines) Errorf(f string, a ...any) { *l = append(*l, "E "+fmt.Sprintf(f, a...)) }

// Logger records every entry; the byte slices among its arguments are copied
// when the entry is made, the other arguments are kept.
func TestLogger(t *testing.T) {
	var out lines
	if Logger(nil, &out) != &out {
		t.Fatal("Logger(nil, l) is not l")
	}
	r := New(nil)
	if Logger(r, nil) != nil {
		t.Fatal("Logger(r, nil) is not nil")
	}
	l := Logger(r, &out)
	frame := []byte{1, 2}
	l.Debugf("d %x %d", frame, 1)
	frame[0] = 9 // the buffer is reused before the entry is written
	l.Infof("i")
	l.Warnf("w %s", "x")
	l.Errorf("e")
	if len(out) != 0 {
		t.Fatalf("written before delivery: %q", out)
	}
	r.Flush()
	want := lines{"D d 0102 1", "I i", "W w x", "E e"}
	if !reflect.DeepEqual(out, want) {
		t.Fatalf("got %q, want %q", out, want)
	}
}

// A function that ends its goroutine during Flush leaves the ones after it,
// and the drop count, in the Recorder; Discard drops and counts them.
func TestFlushThatDoesNotReturnAndDiscard(t *testing.T) {
	var reported []int
	r := New(func(n int) { reported = append(reported, n) })
	var ran []int
	for i := range Limit + 1 {
		r.Do(func() {
			ran = append(ran, i)
			if i == 1 {
				runtime.Goexit()
			}
		})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Flush()
	}()
	<-done
	if !reflect.DeepEqual(ran, []int{0, 1}) || len(reported) != 0 {
		t.Fatalf("ran %v, reported %v: want [0 1] and no report", ran, reported)
	}
	if n := r.Discard(); n != Limit-2+1 {
		t.Fatalf("Discard = %d, want %d: the %d not run and the one dropped", n, Limit-1, Limit-2)
	}
	if n := r.Discard(); n != 0 {
		t.Fatalf("Discard = %d after Discard", n)
	}
	var none *Recorder
	if n := none.Discard(); n != 0 {
		t.Fatalf("nil Discard = %d", n)
	}
}
