// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"sync"
)

// acceptLogDepth is the number of log entries of the accept loop that wait
// for the Logger at most; an entry beyond it is dropped and counted.
const acceptLogDepth = 64

// acceptLog delivers the log entries of a run's accept loop to the Logger
// off the accept loop, so that admitting connections never waits for the
// Logger. The accept loop formats an entry and hands it over without
// blocking; one goroutine of the run, started when there is an entry and
// ended when there is none, writes the entries in order. While the Logger
// is slow, at most acceptLogDepth entries wait and the others are dropped
// and counted; the count is logged after the entries that were kept.
//
// The goroutine that writes is one of the run's (a share of its WaitGroup,
// registered as the accept loop's goroutines are): Stop and Shutdown wait for
// the entries logged before them, and a Stop or Shutdown called from the
// Logger does not wait for itself, after which nothing more is written.
type acceptLog struct {
	mu      sync.Mutex
	entries []string
	// writing: the goroutine that writes the entries is running.
	writing bool
	// dropped counts the entries dropped since the last report of them.
	dropped uint64
}

// acceptWarningf formats a warning of the accept loop of run, whose share of
// the run is share, and hands it to the goroutine that writes it, which it
// starts if none runs. It never waits for the Logger.
func (ms *Server) acceptWarningf(run *serverRun, share *runShare, format string, args ...any) {
	if ms.conf.Logger == nil || share.released.Load() {
		// No Logger; or a Shutdown called on the accept loop gave its count
		// back, and nothing more is logged for this run.
		return
	}
	l := &run.log
	msg := fmt.Sprintf(format, args...)
	l.mu.Lock()
	if len(l.entries) >= acceptLogDepth {
		l.dropped++
		ms.acceptLogDropped.Add(1)
		l.mu.Unlock()
		return
	}
	l.entries = append(l.entries, msg)
	start := !l.writing
	l.writing = true
	l.mu.Unlock()
	if start {
		// The accept loop holds a count of run.wg: this Add cannot race
		// with a Wait that has seen it at zero.
		run.wg.Add(1)
		go ms.writeAcceptLog(run)
	}
}

// writeAcceptLog writes the entries of run.log until there are none, as a
// goroutine of run. A Logger call that does not return normally ends the
// goroutine; the entries left are then written by a new one.
func (ms *Server) writeAcceptLog(run *serverRun) {
	share := ms.join(run, nil)
	l := &run.log
	defer func() {
		ms.leave(run)
		l.mu.Lock()
		restart := !share.released.Load() && (len(l.entries) > 0 || l.dropped > 0)
		if !restart {
			l.entries, l.dropped = nil, 0
		}
		l.writing = restart
		l.mu.Unlock()
		if restart {
			// This goroutine still holds its count of run.wg.
			run.wg.Add(1)
			go ms.writeAcceptLog(run)
		}
		share.done()
	}()
	for !share.released.Load() {
		l.mu.Lock()
		var msg string
		switch {
		case len(l.entries) > 0:
			msg = l.entries[0]
			l.entries[0] = ""
			l.entries = l.entries[1:]
		case l.dropped > 0:
			// After the entries that were kept, which came before them.
			msg = fmt.Sprintf("%d log entries of the accept loop were dropped while the logger was busy", l.dropped)
			l.dropped = 0
		default:
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		ms.logger.Warning(msg)
	}
}
