// SPDX-License-Identifier: MIT

package deferred

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"sync/atomic"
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

// Security observations have capacity of their own (OBS-R03): ordinary ones
// beyond Limit never take their places, and those beyond SecurityLimit are
// dropped, counted at once in the counter of WithSecurity, and reported after
// the delivery apart from the ordinary drops. What is kept runs in the order
// it was recorded.
func TestSecurityCapacity(t *testing.T) {
	var reported, reportedSecurity []int
	var counted atomic.Uint64
	r := New(func(n int) { reported = append(reported, n) }).
		WithSecurity(&counted, func(n int) { reportedSecurity = append(reportedSecurity, n) })
	var got []string
	ctx := With(context.Background(), r)
	DoSecurity(ctx, func() { got = append(got, "s0") })
	for range Limit + 4 {
		r.Do(func() { got = append(got, "o") })
	}
	for i := range SecurityLimit + 2 {
		r.DoSecurity(func() { got = append(got, fmt.Sprintf("s%d", i+1)) })
	}
	if n, s := r.Len(); n != Limit || s != SecurityLimit {
		t.Fatalf("Len = %d, %d; want %d, %d", n, s, Limit, SecurityLimit)
	}
	if c := counted.Load(); c != 3 {
		t.Fatalf("security drops counted before the delivery = %d, want 3", c)
	}
	r.Flush()
	if len(got) != 1+Limit+SecurityLimit-1 || got[0] != "s0" || got[1] != "o" || got[Limit+1] != "s1" {
		t.Fatalf("ran %d, first %q, %q; want s0 first, then the ordinary ones, then s1…", len(got), got[0], got[1])
	}
	if !reflect.DeepEqual(reported, []int{4}) || !reflect.DeepEqual(reportedSecurity, []int{3}) {
		t.Fatalf("reported %v and %v, want [4] and [3]", reported, reportedSecurity)
	}
	if c := counted.Load(); c != 3 {
		t.Fatalf("security drops counted = %d after the delivery, want still 3", c)
	}
	var none *Recorder
	if n, s := none.Len(); n != 0 || s != 0 {
		t.Fatalf("nil Len = %d, %d", n, s)
	}
	// Without a counter or a function, a security drop is only not run.
	r = New(nil)
	for range SecurityLimit + 1 {
		r.DoSecurity(func() {})
	}
	r.Close()
}

// Append carries the kind of what it moves: in the target each kind is held
// up to its own limit, and the source's drops of both kinds are reported by
// the target; into a closed target they are handed back, with both reports.
func TestAppendSecurity(t *testing.T) {
	var reported, reportedSecurity []int
	var counted atomic.Uint64
	onDrop := func(n int) { reported = append(reported, n) }
	onSecDrop := func(n int) { reportedSecurity = append(reportedSecurity, n) }

	from := New(nil).WithSecurity(&counted, nil)
	for range SecurityLimit + 1 {
		from.DoSecurity(func() {})
	}
	to := New(onDrop).WithSecurity(&counted, onSecDrop)
	to.DoSecurity(func() {})
	if left := to.Append(from); left != nil {
		t.Fatalf("left %d", len(left))
	}
	if n, s := to.Len(); n != 0 || s != SecurityLimit {
		t.Fatalf("Len = %d, %d; want 0, %d", n, s, SecurityLimit)
	}
	if c := counted.Load(); c != 2 {
		t.Fatalf("counted %d, want 2: one dropped by the source, one by the target", c)
	}
	to.Flush()
	if len(reported) != 0 || !reflect.DeepEqual(reportedSecurity, []int{2}) {
		t.Fatalf("reported %v and %v, want none and [2]", reported, reportedSecurity)
	}

	reported, reportedSecurity = nil, nil
	for range Limit + 1 {
		from.Do(func() {})
	}
	for range SecurityLimit + 1 {
		from.DoSecurity(func() {})
	}
	to = New(onDrop).WithSecurity(&counted, onSecDrop)
	to.Close()
	left := to.Append(from)
	if len(left) != Limit+SecurityLimit+1 {
		t.Fatalf("left %d, want %d and the drop report", len(left), Limit+SecurityLimit+1)
	}
	for _, fn := range left {
		fn()
	}
	if !reflect.DeepEqual(reported, []int{1}) || !reflect.DeepEqual(reportedSecurity, []int{1}) {
		t.Fatalf("reported %v and %v, want [1] and [1]", reported, reportedSecurity)
	}
}

// A security observation that ends its goroutine during Flush leaves the
// ones after it in the Recorder with their kind; Discard counts the ordinary
// ones it returns, and the security ones in the counter of WithSecurity.
func TestFlushThatDoesNotReturnSecurity(t *testing.T) {
	var counted atomic.Uint64
	r := New(nil).WithSecurity(&counted, nil)
	r.DoSecurity(func() { runtime.Goexit() })
	r.DoSecurity(func() {})
	r.Do(func() {})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Flush()
	}()
	<-done
	if n, s := r.Len(); n != 1 || s != 1 {
		t.Fatalf("Len = %d, %d after the Goexit; want 1, 1", n, s)
	}
	if n := r.Discard(); n != 1 {
		t.Fatalf("Discard = %d, want the 1 ordinary", n)
	}
	if c := counted.Load(); c != 1 {
		t.Fatalf("counted %d, want the 1 security observation discarded", c)
	}
	// Without a counter, a security observation discarded is not counted.
	r = New(nil)
	r.DoSecurity(func() {})
	if n := r.Discard(); n != 0 {
		t.Fatalf("Discard = %d, want 0", n)
	}
}
