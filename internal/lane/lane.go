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
// others are dropped and counted, and onDrop, when set, is called on the
// lane with their number once the lane has caught up. A function that ends
// the goroutine (runtime.Goexit) leaves the ones after it to a new goroutine.
//
// Do never waits for a function: one that blocks holds the lane, and the
// functions given meanwhile wait, up to limit, or are dropped.
type Lane struct {
	limit  int
	onDrop func(n int)

	mu      sync.Mutex
	queue   []func()
	dropped int
	running bool
}

// New returns a Lane on which at most limit functions wait.
func New(limit int, onDrop func(n int)) *Lane {
	return &Lane{limit: max(limit, 1), onDrop: onDrop}
}

// Do queues fn and starts the lane's goroutine if it is not running. It
// reports whether fn was queued: false when limit functions were waiting, in
// which case fn is dropped and counted.
func (l *Lane) Do(fn func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.queue) >= l.limit {
		l.dropped++
		return false
	}
	l.queue = append(l.queue, fn)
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
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

func (l *Lane) run() {
	returned := false
	defer func() {
		if !returned {
			// A function ended the goroutine: a new one goes on.
			go l.run()
		}
	}()
	for {
		l.mu.Lock()
		if len(l.queue) == 0 {
			dropped := l.dropped
			l.dropped = 0
			if dropped == 0 || l.onDrop == nil {
				l.running = false
				running.Add(-1)
				l.mu.Unlock()
				returned = true
				return
			}
			l.mu.Unlock()
			l.onDrop(dropped)
			continue
		}
		fn := l.queue[0]
		l.queue[0] = nil
		l.queue = l.queue[1:]
		l.mu.Unlock()
		fn()
	}
}
