// SPDX-License-Identifier: MIT

package modbus

import (
	"sync"
	"sync/atomic"
)

// runGroup counts the goroutines of one Start..Stop cycle (serverRun.wg),
// as a sync.WaitGroup does, and also gives Shutdown a channel that is closed
// once the count is zero (or down to one share, see AtMostOneShare): Shutdown
// selects on it together with its context, so no goroutine of the library is
// left waiting for the cycle when its context ends first.
//
// It also counts the shares (runShare) of the cycle that are still running
// once a Shutdown gave up on them: abandon adds them to the server's count of
// abandoned callbacks (and to its cumulative total), and each share that ends
// after takes itself off the count.
type runGroup struct {
	mu sync.Mutex
	n  int
	// waiters are the channels of Zero and AtMostOneShare, closed once the
	// count allows it.
	waiters []runWaiter
	// live are the cycle's shares that have not ended, each counted in n;
	// abandoned is the server's count they were added to by abandon, nil
	// before.
	live      map[*runShare]struct{}
	abandoned *atomic.Int64
}

// runWaiter is a channel closed once n is at most shares and all of the
// count is shares (nothing else of the cycle, the accept loop, runs).
type runWaiter struct {
	shares int
	ch     chan struct{}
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
	g.wakeLocked()
}

// Done takes one off the count.
func (g *runGroup) Done() { g.Add(-1) }

// reachedLocked reports whether the count allows a waiter for shares.
func (g *runGroup) reachedLocked(shares int) bool {
	return g.n <= shares && g.n == len(g.live)
}

func (g *runGroup) wakeLocked() {
	kept := g.waiters[:0]
	for _, w := range g.waiters {
		if g.reachedLocked(w.shares) {
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	clear(g.waiters[len(kept):])
	g.waiters = kept
}

// wait returns a channel that is closed once nothing but at most shares of
// the cycle's shares run.
func (g *runGroup) wait(shares int) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reachedLocked(shares) {
		return closedChan
	}
	w := runWaiter{shares: shares, ch: make(chan struct{})}
	g.waiters = append(g.waiters, w)
	return w.ch
}

// Zero returns a channel that is closed once the count is zero.
func (g *runGroup) Zero() <-chan struct{} { return g.wait(0) }

// AtMostOneShare returns a channel that is closed once the count is at most
// one share: what a Shutdown called from a callback waits for (see
// Server.Shutdown).
func (g *runGroup) AtMostOneShare() <-chan struct{} { return g.wait(1) }

// Wait waits until the count is zero.
func (g *runGroup) Wait() { <-g.Zero() }

// newShare counts a new share of the cycle, in the count and among the
// shares, and returns it. The caller starts its goroutine.
func (g *runGroup) newShare() *runShare {
	s := &runShare{wg: g}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.live == nil {
		g.live = make(map[*runShare]struct{})
	}
	g.live[s] = struct{}{}
	g.n++
	return s
}

// doneShare takes an ended share off the shares, and off the abandoned
// callbacks when a Shutdown had given up on it (only a share that was
// running then is), then off the count.
func (g *runGroup) doneShare(s *runShare) {
	g.mu.Lock()
	delete(g.live, s)
	if s.abandoned {
		g.abandoned.Add(-1)
	}
	g.n--
	if g.n < 0 {
		panic("modbus: negative runGroup count")
	}
	g.wakeLocked()
	g.mu.Unlock()
}

// abandon adds the shares still running to to, and their number to total,
// once: a Shutdown gave up on them. With release, they are also released:
// they make no further callback (see runShare.released).
func (g *runGroup) abandon(to *atomic.Int64, total *atomic.Uint64, release bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.abandoned != nil {
		return
	}
	g.abandoned = to
	to.Add(int64(len(g.live)))
	total.Add(uint64(len(g.live)))
	for s := range g.live {
		s.abandoned = true
		if release {
			s.released.Store(true)
		}
	}
}
