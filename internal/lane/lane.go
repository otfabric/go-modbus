// SPDX-License-Identifier: MIT

// Package lane runs the application's code that the library reports to, or
// hands work to, on a goroutine of the library's own, so that the goroutine
// that has the work to give never waits for that code.
package lane

import (
	"sync"
	"sync/atomic"
)

// running counts the goroutines of all lanes, for Idle.
var running atomic.Int64

// Idle reports whether no lane of the process has a goroutine running. Tests
// use it to wait for what lanes deliver.
func Idle() bool { return running.Load() == 0 }

// Lane runs the functions given to Do one at a time, in the order they were
// given, on a goroutine of its own. The goroutine is started when a function
// is given and ends when none is left. At most limit functions wait; the
// others are dropped: each is counted in dropped at once, by Do (since
// v1.32.0; a count that does not wait for the function that blocks), and
// onDrop, when set, is called on the lane with their number once the lane
// has caught up (to log them). A function that ends the goroutine
// (runtime.Goexit) leaves the ones after it to a new goroutine.
//
// Do never waits for a function: one that blocks holds the lane, and the
// functions given meanwhile wait, up to limit, or are dropped.
//
// The owner's Close waits for what it queued before (Mark, Reached) within
// its bound, and counts a lane still busy then (Abandon). Every method is
// safe on a nil Lane, which has nothing queued.
type Lane struct {
	limit   int
	dropped *atomic.Uint64
	onDrop  func(n int)

	mu sync.Mutex
	// queue holds the functions waiting; unlogged counts the drops onDrop
	// has not been told of.
	queue    []func()
	unlogged int
	running  bool
	// queued counts the functions Do took, ended those that have run (or
	// ended the goroutine); waiters are told when ended reaches theirs.
	queued, ended uint64
	waiters       []waiter
	// gauge is the count Abandon added the lane to, nil when it did not:
	// the lane is taken off it once its goroutine ends.
	gauge *atomic.Int64
}

type waiter struct {
	mark uint64
	ch   chan struct{}
}

// New returns a Lane on which at most limit functions wait. dropped (nil:
// none) counts the functions dropped, onDrop (nil: none) is told of them on
// the lane.
func New(limit int, dropped *atomic.Uint64, onDrop func(n int)) *Lane {
	return &Lane{limit: max(limit, 1), dropped: dropped, onDrop: onDrop}
}

// Do queues fn and starts the lane's goroutine if it is not running. It
// reports whether fn was queued: false when limit functions were waiting, in
// which case fn is dropped and counted.
func (l *Lane) Do(fn func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue) >= l.limit {
		if l.dropped != nil {
			l.dropped.Add(1)
		}
		l.unlogged++
		return false
	}
	l.queue = append(l.queue, fn)
	l.queued++
	if !l.running {
		l.running = true
		running.Add(1)
		go l.run()
	}
	return true
}

// Busy reports whether the lane's goroutine is running: a function is
// waiting or running.
func (l *Lane) Busy() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

// Mark returns the number of functions queued so far, for Reached.
func (l *Lane) Mark() uint64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.queued
}

// closed is a channel that is always closed.
var closed = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Reached returns a channel that is closed once the functions queued before
// Mark returned mark have run.
func (l *Lane) Reached(mark uint64) <-chan struct{} {
	if l == nil {
		return closed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended >= mark {
		return closed
	}
	w := waiter{mark: mark, ch: make(chan struct{})}
	l.waiters = append(l.waiters, w)
	return w.ch
}

// Abandon counts the lane in gauge and total when its goroutine runs: its
// owner's Close leaves it running. It is taken off gauge once the goroutine
// ends; a lane already counted is not counted again. It reports whether it
// counted the lane.
func (l *Lane) Abandon(gauge *atomic.Int64, total *atomic.Uint64) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.running || l.gauge != nil {
		return false
	}
	l.gauge = gauge
	gauge.Add(1)
	total.Add(1)
	return true
}

// endedLocked counts a function that has run and tells the waiters it
// reached. l.mu is held.
func (l *Lane) endedLocked() {
	l.ended++
	kept := l.waiters[:0]
	for _, w := range l.waiters {
		if l.ended >= w.mark {
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	clear(l.waiters[len(kept):])
	l.waiters = kept
}

func (l *Lane) run() {
	// in says what the goroutine runs: a function of the queue (inFn) or
	// onDrop (inLog). One that ends the goroutine leaves the rest to a new
	// one; a function of the queue counts as run.
	const (
		idle = iota
		inFn
		inLog
	)
	in := idle
	defer func() {
		if in == idle {
			return
		}
		if in == inFn {
			l.mu.Lock()
			l.endedLocked()
			l.mu.Unlock()
		}
		go l.run()
	}()
	for {
		l.mu.Lock()
		if len(l.queue) == 0 {
			unlogged := l.unlogged
			l.unlogged = 0
			if unlogged == 0 || l.onDrop == nil {
				l.running = false
				running.Add(-1)
				if l.gauge != nil {
					l.gauge.Add(-1)
					l.gauge = nil
				}
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
			in = inLog
			l.onDrop(unlogged)
			in = idle
			continue
		}
		fn := l.queue[0]
		l.queue[0] = nil
		l.queue = l.queue[1:]
		l.mu.Unlock()
		in = inFn
		fn()
		in = idle
		l.mu.Lock()
		l.endedLocked()
		l.mu.Unlock()
	}
}
