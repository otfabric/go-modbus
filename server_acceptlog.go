// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"net"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-modbus/internal/callback"
)

// acceptLogDepth is the number of log entries of the accept loop that wait
// for the Logger at most; an entry beyond it is dropped and counted.
const acceptLogDepth = 64

// acceptReportDepth is the number of reports of the accept loop that wait for
// the application's metrics at most; a report beyond it is dropped and
// counted as a security event (Server.SecurityEventsDropped).
const acceptReportDepth = 64

// acceptLane is one of the two lanes that deliver what the accept loop of a
// run reports to the application, off the accept loop, so that admitting
// connections never waits for application code (since v1.34.0; up to
// v1.33.x one goroutine delivered both, each warning before its report):
//
//   - the report lane (serverRun.reports) carries the security reports: a
//     connection the accept loop refused (ConnectionMetrics.
//     OnConnectionRejected, then ServerConnectionMetrics) and an Accept that
//     failed (AcceptErrorMetrics.OnAcceptError). At most acceptReportDepth
//     wait; the others are dropped and counted in acceptReportsDropped, apart
//     from the log entries (Server.SecurityEventsDropped);
//   - the log lane (serverRun.log) carries the warnings of the same events
//     for the Logger, the count of the reports the report lane dropped, and
//     the failures of the report lane's callbacks. At most acceptLogDepth
//     wait; the others are dropped and counted in acceptLogDropped.
//
// Each lane has a goroutine of its own, started when there is something to
// deliver and ended when there is nothing, that delivers in order. Neither
// waits for the other: a Logger that blocks holds the log lane only, and the
// report lane never calls the Logger (a callback of it that does not return
// normally is logged on the log lane). The accept loop hands an event over
// without blocking. The count of what a lane dropped is logged after what it
// kept.
//
// A lane checks whether the run has stopped before it takes each event, and
// the report lane again between OnConnectionRejected and
// ServerConnectionMetrics: an event whose delivery began before a stop was
// seen is delivered, as a callback already running is.
//
// The goroutine of each lane is one of the run's (a share of its WaitGroup,
// registered as a connection's goroutine is): Stop and Shutdown wait for what
// was queued before them, and a Stop or Shutdown called from a callback of a
// lane does not wait for itself, after which nothing more is delivered for
// the run. Nothing is delivered either once a Shutdown has returned because
// its context ended: what is left is dropped and counted.
type acceptLane struct {
	mu     sync.Mutex
	events []acceptEvent
	// writing: the goroutine that delivers the events is running.
	writing bool
	// closed: nothing more is delivered for the run (see stopped).
	closed bool
	// dropped counts the events dropped since the last report of them.
	dropped uint64
}

// acceptEvent is one event of a lane: on the log lane, line, written at
// warning level (error level with isError); on the report lane, the report of
// kind.
type acceptEvent struct {
	line    string
	isError bool
	kind    acceptEventKind
	// rejected is the event of acceptRejected.
	rejected ServerConnectionEvent
	// err and retryIn are those of acceptFailed.
	err     error
	retryIn time.Duration
}

// acceptEventKind is the report of an event of the report lane; zero on the
// log lane.
type acceptEventKind uint8

const (
	// acceptRejected: ConnectionMetrics.OnConnectionRejected, then
	// ServerConnectionMetrics.
	acceptRejected acceptEventKind = iota + 1
	// acceptFailed: AcceptErrorMetrics.OnAcceptError.
	acceptFailed
)

// acceptRefused hands the refusal of sock, the connection id closed for
// reason, to the report lane of run, and its warning to the log lane. It
// never waits for the application.
func (ms *Server) acceptRefused(run *serverRun, sock net.Conn, id ConnectionID, reason RejectReason, format string, args ...any) {
	if ms.reportsRejections() {
		ms.queueAccept(run, true, acceptEvent{kind: acceptRejected, rejected: ServerConnectionEvent{
			Kind: ServerConnectionRejected, ConnectionID: id,
			RemoteAddr: addrString(sock.RemoteAddr()), LocalAddr: addrString(sock.LocalAddr()),
			RejectReason: reason,
		}})
	}
	ms.acceptLogf(run, format, args...)
}

// acceptFailedf hands err, an Accept that failed and is tried again in
// retryIn, to the report lane of run, and its warning to the log lane. It
// never waits for the application.
func (ms *Server) acceptFailedf(run *serverRun, err error, retryIn time.Duration, format string, args ...any) {
	if ms.acceptMetrics != nil {
		ms.queueAccept(run, true, acceptEvent{kind: acceptFailed, err: err, retryIn: retryIn})
	}
	ms.acceptLogf(run, format, args...)
}

// reportsRejections reports whether ServerConfig.Metrics takes the report
// of a refused connection.
func (ms *Server) reportsRejections() bool {
	_, ok := ms.metrics.(ConnectionMetrics)
	return ok || ms.connMetrics != nil
}

// acceptLogf hands the warning format, args to the log lane of run, when
// there is a Logger: without one nothing is allocated.
func (ms *Server) acceptLogf(run *serverRun, format string, args ...any) {
	if ms.conf.Logger == nil {
		return
	}
	ms.queueAccept(run, false, acceptEvent{line: fmt.Sprintf(format, args...)})
}

// acceptLogLine hands line to the log lane of run, at error level with
// isError, when there is a Logger.
func (ms *Server) acceptLogLine(run *serverRun, line string, isError bool) {
	if ms.conf.Logger == nil {
		return
	}
	ms.queueAccept(run, false, acceptEvent{line: line, isError: isError})
}

// lane returns the report lane of run (reports) or its log lane.
func (run *serverRun) lane(reports bool) *acceptLane {
	if reports {
		return &run.reports
	}
	return &run.log
}

// laneDropped returns the counter of the events the report lane (reports) or
// the log lane drops, and how many of them wait at most.
func (ms *Server) laneDropped(reports bool) (*atomic.Uint64, int) {
	if reports {
		return &ms.acceptReportsDropped, acceptReportDepth
	}
	return &ms.acceptLogDropped, acceptLogDepth
}

// queueAccept queues ev on the report lane of run (reports) or on its log
// lane, and starts the lane's goroutine if it is not running. An event that
// finds the lane full, or closed, is dropped and counted.
func (ms *Server) queueAccept(run *serverRun, reports bool, ev acceptEvent) {
	l := run.lane(reports)
	dropped, depth := ms.laneDropped(reports)
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		dropped.Add(1)
		return
	}
	if len(l.events) >= depth {
		l.dropped++
		l.mu.Unlock()
		dropped.Add(1)
		return
	}
	l.events = append(l.events, ev)
	start := !l.writing
	l.writing = true
	l.mu.Unlock()
	if start {
		// The caller, the accept loop or the goroutine of the other lane,
		// holds a count of run.wg: this Add cannot race with a Wait that has
		// seen it at zero.
		go ms.writeAcceptLane(run, reports, run.wg.newShare())
	}
}

// stopped reports whether nothing more is delivered for run on the goroutine
// of share: a Stop or Shutdown was called from it, or a Shutdown has returned
// because its context ended.
func (run *serverRun) stopped(share *runShare) bool {
	return share.released.Load() || run.abandoned.Load()
}

// writeAcceptLane delivers the events of the report lane of run (reports) or
// of its log lane until there are none, as a goroutine of run. A callback
// that does not return normally ends the goroutine; the events left are then
// delivered by a new one.
func (ms *Server) writeAcceptLane(run *serverRun, reports bool, share *runShare) {
	l := run.lane(reports)
	dropped, depth := ms.laneDropped(reports)
	defer func() {
		stopped := run.stopped(share)
		l.mu.Lock()
		restart := !stopped && (len(l.events) > 0 || l.dropped > 0)
		if stopped {
			l.closed = true
			dropped.Add(uint64(len(l.events)))
		}
		if !restart {
			l.events, l.dropped = nil, 0
		}
		l.writing = restart
		l.mu.Unlock()
		if restart {
			// This goroutine still holds its count of run.wg.
			go ms.writeAcceptLane(run, reports, run.wg.newShare())
		}
		share.done()
	}()
	for !run.stopped(share) {
		l.mu.Lock()
		var ev acceptEvent
		var lost uint64
		switch {
		case len(l.events) > 0:
			ev = l.events[0]
			l.events[0] = acceptEvent{}
			l.events = l.events[1:]
		case l.dropped > 0:
			// After the events that were kept, which came before them.
			lost = l.dropped
			l.dropped = 0
		default:
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		switch {
		case lost > 0 && reports:
			ms.acceptLogLine(run, fmt.Sprintf("%d reports of the accept loop (refused connections, failed accepts) "+
				"were not made: the application's metrics had %d waiting", lost, depth), false)
		case lost > 0:
			ms.logger.Warning(fmt.Sprintf("%d log entries of the accept loop (refused connections, failed accepts) "+
				"were not written: the Logger had %d waiting", lost, depth))
		case reports:
			ms.deliverAcceptReport(run, share, ev)
		case ev.isError:
			ms.logger.Error(ev.line)
		default:
			ms.logger.Warning(ev.line)
		}
	}
}

// deliverAcceptReport makes the report of ev, on the goroutine of share,
// unless the run has stopped meanwhile. A callback that does not return
// normally is logged on the log lane of run. When the run stops during
// OnConnectionRejected, the ServerConnectionMetrics report of the same
// refusal is not made and counted in acceptReportsDropped.
func (ms *Server) deliverAcceptReport(run *serverRun, share *runShare, ev acceptEvent) {
	logFail := func(line string) { ms.acceptLogLine(run, line, true) }
	switch ev.kind {
	case acceptRejected:
		ms.reportRejectedAddr(logFail, ev.rejected.RemoteAddr, ev.rejected.RejectReason)
		if run.stopped(share) {
			// The ServerConnectionMetrics half of the refusal is not made:
			// it is counted as a report dropped.
			if ms.connMetrics != nil {
				ms.acceptReportsDropped.Add(1)
			}
			return
		}
		ms.reportServerConn(logFail, ev.rejected)
	case acceptFailed:
		ms.reportAcceptError(logFail, ev.err, ev.retryIn)
	}
}

// callTo is call with the failure of fn handed to logFail, as the line call
// would log, instead of the Logger; with a nil logFail it is call. The report
// lane of the accept loop logs through its log lane (see acceptLane).
func (ms *Server) callTo(logFail func(string), name string, line func() string, fn func() error) error {
	if logFail == nil {
		return ms.call(name, line, fn)
	}
	returned := false
	defer func() {
		if !returned {
			logFail(fmt.Sprintf("%s: runtime.Goexit\n%s", line(), debug.Stack()))
		}
	}()
	fail, err := callback.Run(name, fn)
	returned = true
	if fail != nil {
		logFail(fmt.Sprintf("%s: %v\n%s", line(), fail.Value, fail.Stack))
	}
	return err
}
