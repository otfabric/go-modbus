// SPDX-License-Identifier: MIT

package modbus

import (
	"errors"
	"net"
	"sync"
	"time"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/connid"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// datagramWorkers is the number of requests a datagram server (udp,
// rtuoverudp) serves at once, and datagramQueue the number that wait for one
// of them: a request that finds datagramQueue waiting is dropped and counted
// (Server.FramesDropped).
const (
	datagramWorkers = 16
	datagramQueue   = 16
)

// datagramServer is one run of a datagram server: its socket, the requests
// read and not yet served, and how its framing reads and writes them.
type datagramServer struct {
	pc net.PacketConn
	// id is the ConnectionID of the run's requests, seq the RequestSeq of
	// the last one read.
	id  ConnectionID
	seq uint64
	// serial: the requests are RTU frames, which carry the unit id of a
	// serial line: a broadcast (unit id 0) is not answered.
	serial bool
	// max is the largest request datagram.
	max   int
	queue chan datagram
	// wmu serializes the writes of the answers, each under its own deadline
	// (ServerConfig.Timeout).
	wmu sync.Mutex
}

// datagram is one request a datagram server read: from is its sender, to
// which the answer goes.
type datagram struct {
	req      *adu.Request
	from     net.Addr
	received time.Time
}

// startDatagrams starts the goroutines of a datagram server's run on pc: the
// one that reads the datagrams, which runs none of the application's code,
// and datagramWorkers that serve them.
func (ms *Server) startDatagrams(run *serverRun, pc net.PacketConn) {
	ds := &datagramServer{
		pc:     pc,
		id:     ConnectionID(connid.Next()),
		serial: ms.transportType == modbusRTUOverUDP,
		max:    inttrans.MaxMBAPDatagram,
		queue:  make(chan datagram, datagramQueue),
	}
	if ds.serial {
		ds.max = inttrans.MaxRTUDatagram
	}
	run.wg.Add(1)
	go ms.readDatagrams(run, ds)
	for range datagramWorkers {
		run.wg.Add(1)
		go ms.serveDatagrams(run, ds)
	}
}

// readDatagrams reads the datagrams of ds until its socket is closed (Stop,
// Shutdown). Each one that holds one well-formed request is queued for the
// workers; the others, and those that find the queue full, are dropped,
// counted and logged through the run's log lane, which never waits for the
// Logger. A read that fails for another reason is tried again after a
// growing pause, as a failed Accept is.
func (ms *Server) readDatagrams(run *serverRun, ds *datagramServer) {
	defer run.wg.Done()
	defer close(ds.queue)
	var backoff time.Duration
	for {
		// One byte more than the largest request: a datagram that fills it
		// is too large.
		b := make([]byte, ds.max+1)
		n, from, err := ds.pc.ReadFrom(b)
		if err != nil && run.ctx.Err() == nil && !errors.Is(err, net.ErrClosed) && (n == len(b) || isMessageTooLarge(err)) {
			// A datagram larger than b: Windows fails the read
			// (WSAEMSGSIZE) and returns its first len(b) bytes. It is a
			// datagram too large, not a failing socket.
			ms.frameDropped(errDatagramTooLarge)
			ms.acceptLogf(run, "datagram from %v dropped: %v (%v)", from, errDatagramTooLarge, err)
			continue
		}
		if err != nil {
			if errors.Is(err, net.ErrClosed) || run.ctx.Err() != nil {
				return
			}
			backoff = nextAcceptBackoff(backoff)
			ms.acceptLogf(run, "failed to read a datagram (next attempt in %v): %v", backoff, err)
			timer := time.NewTimer(backoff)
			select {
			case <-timer.C:
			case <-run.ctx.Done():
				timer.Stop()
				return
			}
			continue
		}
		backoff = 0
		var received time.Time
		if ms.conf.PDUTap != nil {
			received = time.Now()
		}
		req, perr := ds.parse(b[:n])
		if perr != nil {
			ms.frameDropped(perr)
			ms.acceptLogf(run, "datagram of %d bytes from %v dropped: %v", n, from, perr)
			continue
		}
		if ms.otherUnit(req.UnitID) {
			// Another unit's request (ServerConfig.UnitIDs): not served.
			ms.frameDropped(nil)
			continue
		}
		ds.seq++
		req.Seq = ds.seq
		select {
		case ds.queue <- datagram{req: req, from: from, received: received}:
		default:
			ms.frameDropped(nil)
			ms.acceptLogf(run, "request from %v dropped: %d requests wait for a handler", from, datagramQueue)
		}
	}
}

// errDatagramTooLarge is the error of a datagram larger than the largest
// request.
var errDatagramTooLarge = errors.New("modbus: the datagram is larger than the largest request")

// parse frames b, one datagram, as one request.
func (ds *datagramServer) parse(b []byte) (*adu.Request, error) {
	if len(b) > ds.max {
		return nil, errDatagramTooLarge
	}
	if ds.serial {
		return inttrans.ParseRTUDatagram(b)
	}
	req, txnID, err := inttrans.ParseMBAPDatagram(b)
	if err != nil {
		return nil, err
	}
	req.TransactionID = txnID
	return req, nil
}

// serveDatagrams is one worker of a datagram server: it serves the requests
// of the queue, one at a time, and sends each answer to the request's sender
// in one datagram, except for a handler that stays silent and, on
// rtuoverudp, a broadcast. It ends when the queue is closed (the socket was)
// or the server stops.
//
// The caller added one to run.wg for the goroutine, which turns it into the
// goroutine's share (see serveLine). A callback that calls runtime.Goexit
// ends the worker before its request is answered: unless the server is
// stopping, or a Shutdown called from the callback released it, a new worker
// takes its place.
func (ms *Server) serveDatagrams(run *serverRun, ds *datagramServer) {
	share := run.wg.newShare()
	run.wg.Done()
	ended := false
	defer func() {
		if !ended && run.ctx.Err() == nil && !share.released.Load() {
			run.wg.Add(1)
			go ms.serveDatagrams(run, ds)
		}
		run.wg.doneShare(share)
	}()
	ctx := withConn(run.ctx, connState{id: ds.id, run: run, share: share, localAddr: addrString(ds.pc.LocalAddr())})
	for d := range ds.queue {
		if run.ctx.Err() != nil || share.released.Load() {
			// A request read before the server stopped is not dispatched
			// after.
			break
		}
		clientAddr := d.from.String()
		res, _ := ms.serveRequest(ctx, d.req, d.req.TransactionID, clientAddr, "")
		if ds.serial && d.req.UnitID == 0 {
			// A broadcast is not answered (MODBUS over Serial Line V1.02,
			// 2.1).
			res = nil
		}
		if !share.released.Load() {
			ms.tapServerExchange(ctx, d.req, res, clientAddr, "", d.received)
		}
		if res == nil || share.released.Load() || run.ctx.Err() != nil {
			continue
		}
		if err := ds.write(ms.conf.Timeout, d.req.TransactionID, res, d.from); err != nil {
			ms.logger.Warningf("answer to %s not sent: %v", clientAddr, err)
		}
	}
	ended = true
}

// write sends res, the answer to the request read with txnID, to to in one
// datagram, under a write deadline of timeout.
func (ds *datagramServer) write(timeout time.Duration, txnID uint16, res *adu.Response, to net.Addr) error {
	var frame []byte
	if ds.serial {
		frame = adu.AssembleRTUFrame(res.UnitID, res.FunctionCode, res.Payload)
	} else {
		frame = adu.AssembleMBAP(txnID, res.UnitID, res.FunctionCode, res.Payload)
	}
	ds.wmu.Lock()
	defer ds.wmu.Unlock()
	if err := ds.pc.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	_, err := ds.pc.WriteTo(frame, to)
	return err
}
