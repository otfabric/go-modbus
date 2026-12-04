// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"net"
	"sync"
	"time"
)

// acceptLogDepth is the number of events of the accept loop that wait for
// the application at most; an event beyond it is dropped and counted.
const acceptLogDepth = 64

// acceptLog delivers what the accept loop of a run reports to the
// application off the accept loop, so that admitting connections never waits
// for application code. An event is a connection the accept loop refused
// (ConnectionMetrics.OnConnectionRejected, then ServerConnectionMetrics) or
// an Accept that failed (AcceptErrorMetrics.OnAcceptError), each with its
// warning for the Logger. The accept loop builds an event and hands it over
// without blocking; one goroutine of the run, started when there is an event
// and ended when there is none, delivers the events in order, the warning of
// each before its report. While the application is slow, at most
// acceptLogDepth events wait and the others are dropped and counted; the
// count is logged after the events that were kept.
//
// The goroutine that delivers is one of the run's (a share of its WaitGroup,
// registered as a connection's goroutine is): Stop and Shutdown wait for the
// events reported before them, and a Stop or Shutdown called from one of its
// callbacks does not wait for itself, after which nothing more is delivered
// for the run. Nothing is delivered either once a Shutdown has returned
// because its context ended: the events left are dropped and counted.
type acceptLog struct {
	mu     sync.Mutex
	events []acceptEvent
	// writing: the goroutine that delivers the events is running.
	writing bool
	// closed: nothing more is delivered for the run (see stopped).
	closed bool
	// dropped counts the events dropped since the last report of them.
	dropped uint64
}

// acceptEvent is one event of the accept loop: warning for the Logger (""
// for none), then the report of kind.
type acceptEvent struct {
	warning string
	kind    acceptEventKind
	// rejected is the event of acceptRejected.
	rejected ServerConnectionEvent
	// err and retryIn are those of acceptFailed.
	err     error
	retryIn time.Duration
}

type acceptEventKind uint8

const (
	// acceptLogOnly: the warning only.
	acceptLogOnly acceptEventKind = iota
	// acceptRejected: ConnectionMetrics.OnConnectionRejected, then
	// ServerConnectionMetrics.
	acceptRejected
	// acceptFailed: AcceptErrorMetrics.OnAcceptError.
	acceptFailed
)

// acceptRefused hands the refusal of sock, the connection id closed for
// reason, with its warning, to the goroutine that delivers the events of
// run. It never waits for the application.
func (ms *Server) acceptRefused(run *serverRun, sock net.Conn, id ConnectionID, reason RejectReason, format string, args ...any) {
	ev := acceptEvent{kind: acceptLogOnly}
	if ms.reportsRejections() {
		ev.kind = acceptRejected
		ev.rejected = ServerConnectionEvent{
			Kind: ServerConnectionRejected, ConnectionID: id,
			RemoteAddr: addrString(sock.RemoteAddr()), LocalAddr: addrString(sock.LocalAddr()),
			RejectReason: reason,
		}
	}
	ms.acceptEventf(run, ev, format, args...)
}

// acceptFailedf hands err, an Accept that failed and is tried again in
// retryIn, with its warning, to the goroutine that delivers the events of
// run. It never waits for the application.
func (ms *Server) acceptFailedf(run *serverRun, err error, retryIn time.Duration, format string, args ...any) {
	ev := acceptEvent{kind: acceptLogOnly}
	if ms.acceptMetrics != nil {
		ev = acceptEvent{kind: acceptFailed, err: err, retryIn: retryIn}
	}
	ms.acceptEventf(run, ev, format, args...)
}

// reportsRejections reports whether ServerConfig.Metrics takes the report
// of a refused connection.
func (ms *Server) reportsRejections() bool {
	_, ok := ms.metrics.(ConnectionMetrics)
	return ok || ms.connMetrics != nil
}

// acceptEventf completes ev with its warning, format and args, when there is
// a Logger, and queues it unless there is nothing to deliver: with neither a
// Logger nor a metric to report to, nothing is allocated.
func (ms *Server) acceptEventf(run *serverRun, ev acceptEvent, format string, args ...any) {
	if ms.conf.Logger != nil {
		ev.warning = fmt.Sprintf(format, args...)
	}
	if ev.warning == "" && ev.kind == acceptLogOnly {
		return
	}
	l := &run.log
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		ms.acceptLogDropped.Add(1)
		return
	}
	if len(l.events) >= acceptLogDepth {
		l.dropped++
		l.mu.Unlock()
		ms.acceptLogDropped.Add(1)
		return
	}
	l.events = append(l.events, ev)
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

// stopped reports whether nothing more is delivered for run on the goroutine
// of share: a Stop or Shutdown was called from it, or a Shutdown has returned
// because its context ended.
func (run *serverRun) stopped(share *runShare) bool {
	return share.released.Load() || run.abandoned.Load()
}

// writeAcceptLog delivers the events of run.log until there are none, as a
// goroutine of run. A callback that does not return normally ends the
// goroutine; the events left are then delivered by a new one.
func (ms *Server) writeAcceptLog(run *serverRun) {
	share := ms.join(run, nil)
	l := &run.log
	defer func() {
		ms.leave(run)
		stopped := run.stopped(share)
		l.mu.Lock()
		restart := !stopped && (len(l.events) > 0 || l.dropped > 0)
		if stopped {
			l.closed = true
			ms.acceptLogDropped.Add(uint64(len(l.events)))
		}
		if !restart {
			l.events, l.dropped = nil, 0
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
	for !run.stopped(share) {
		l.mu.Lock()
		var ev acceptEvent
		switch {
		case len(l.events) > 0:
			ev = l.events[0]
			l.events[0] = acceptEvent{}
			l.events = l.events[1:]
		case l.dropped > 0:
			// After the events that were kept, which came before them.
			ev.warning = fmt.Sprintf("%d events of the accept loop (refused connections, failed accepts) "+
				"were neither logged nor reported while the application was busy", l.dropped)
			l.dropped = 0
		default:
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		ms.deliverAcceptEvent(run, share, ev)
	}
}

// deliverAcceptEvent logs the warning of ev and then reports ev, on the
// goroutine of share, unless the run has stopped meanwhile.
func (ms *Server) deliverAcceptEvent(run *serverRun, share *runShare, ev acceptEvent) {
	if ev.warning != "" {
		ms.logger.Warning(ev.warning)
		if run.stopped(share) {
			return
		}
	}
	switch ev.kind {
	case acceptLogOnly:
	case acceptRejected:
		ms.reportRejectedAddr(ev.rejected.RemoteAddr, ev.rejected.RejectReason)
		if run.stopped(share) {
			return
		}
		ms.reportServerConn(ev.rejected)
	case acceptFailed:
		ms.reportAcceptError(ev.err, ev.retryIn)
	}
}
