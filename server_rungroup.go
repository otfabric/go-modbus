// SPDX-License-Identifier: MIT

package modbus

import (
	"sync"
	"sync/atomic"
)

// runGroup counts the goroutines of one Start..Stop cycle (serverRun.wg),
// as a sync.WaitGroup does, and also gives Shutdown a channel that is closed
// once the count is zero: Shutdown selects on it together with its context,
// so no goroutine of the library is left waiting for the cycle when its
// context ends first.
//
// It also counts the shares (runShare) of the cycle that are still running
// once a Shutdown gave up on them: abandon adds them to the server's count of
// abandoned callbacks, and each share that ends after takes itself off it.
type runGroup struct {
	mu sync.Mutex
	n  int
	// zero is closed when n reaches zero; nil until someone waits.
	zero chan struct{}
	// shares is the number of the cycle's shares that have not ended;
	// abandoned is the server's count they were added to by abandon, nil
	// before.
	shares    int
	abandoned *atomic.Int64
}

// closedChan is a channel that is always closed.
var closedChan = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// Add adds delta to the count. The count must not go below zero.
func (g *runGroup) Add(delta int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n += delta
	if g.n < 0 {
		panic("modbus: negative runGroup count")
	}
	if g.n == 0 && g.zero != nil {
		close(g.zero)
		g.zero = nil
	}
}

// Done takes one off the count.
func (g *runGroup) Done() { g.Add(-1) }

// Zero returns a channel that is closed once the count is zero.
func (g *runGroup) Zero() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n == 0 {
		return closedChan
	}
	if g.zero == nil {
		g.zero = make(chan struct{})
	}
	return g.zero
}

// Wait waits until the count is zero.
func (g *runGroup) Wait() { <-g.Zero() }

// addShare counts a new share of the cycle.
func (g *runGroup) addShare() {
	g.mu.Lock()
	g.shares++
	g.mu.Unlock()
}

// doneShare takes an ended share off the count of shares, and off the
// abandoned callbacks when a Shutdown had given up on it, then off the
// count.
func (g *runGroup) doneShare() {
	g.mu.Lock()
	g.shares--
	if g.abandoned != nil {
		g.abandoned.Add(-1)
	}
	g.mu.Unlock()
	g.Done()
}

// abandon adds the shares still running to to, once: a Shutdown gave up on
// them.
func (g *runGroup) abandon(to *atomic.Int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.abandoned == nil {
		g.abandoned = to
		to.Add(int64(g.shares))
	}
}
