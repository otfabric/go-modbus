// SPDX-License-Identifier: MIT

// Package apperr keeps the errors of the application's transport code (the
// methods of a Config.Dialer connection) from running the application's code
// where the client must not: while a request holds the single connection's
// turn or a pool slot.
//
// The methods of an error are the application's code: Error, Timeout, Is, As
// and Unwrap. Classify calls them once, on the goroutine that ran the method
// that returned the error, and returns an error that answers from what it
// found: its message, whether it is a timeout, whether it matches the
// sentinels the library looks for, and whether it is a net.Error. It does not
// unwrap to the application's error until Open is called on it, once the
// request has let its connection go; from then on errors.Is and errors.As
// reach the application's error as before.
package apperr

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// targets are the sentinels the library matches the errors of a transport
// against while a request holds its connection, or soon after.
var targets = [...]error{
	io.EOF,
	io.ErrUnexpectedEOF,
	net.ErrClosed,
	os.ErrDeadlineExceeded,
	context.Canceled,
	context.DeadlineExceeded,
	protocol.ErrRequestTimedOut,
	protocol.ErrClientNotOpen,
	protocol.ErrCallbackExited,
	protocol.ErrUnknownProtocolID,
	protocol.ErrInvalidMBAPLength,
	protocol.ErrProtocolError,
	protocol.ErrBadCRC,
	protocol.ErrBadLRC,
	protocol.ErrShortFrame,
	adu.ErrInvalidMBAPLength,
	adu.ErrUnknownProtocolID,
	adu.ErrASCIIFrameLRC,
}

// Error is an error of the application's transport code, classified. See the
// package documentation.
type Error struct {
	err     error
	msg     string
	timeout bool
	// is has bit i set when err matches targets[i].
	is uint32
	// netErr is set when err has a net.Error in its chain; netTimeout and
	// netTemporary are its answers.
	netErr, netTimeout, netTemporary bool
	open                             atomic.Bool
}

// NetError is an Error whose application error is itself a net.Error: it is
// one too, as code that asserts the type directly (crypto/tls) expects.
type NetError struct{ e *Error }

func (n NetError) Error() string        { return n.e.msg }
func (n NetError) Timeout() bool        { return n.e.timeout }
func (n NetError) Temporary() bool      { return n.e.netTemporary }
func (n NetError) Is(target error) bool { return n.e.Is(target) }
func (n NetError) As(target any) bool   { return n.e.As(target) }
func (n NetError) Unwrap() error        { return n.e.Unwrap() }

// temporary is the Temporary method of net.Error, which the classification
// keeps for the NetError and the view it answers with.
type temporary interface{ Temporary() bool }

// Classify returns err classified, or err itself when it is nil or already
// the library's. It calls the methods of err: call it where the application's
// code may run, and guard it as such.
func Classify(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*Error); ok {
		return err
	}
	if _, ok := err.(NetError); ok {
		return err
	}
	e := &Error{err: err, msg: err.Error(), timeout: os.IsTimeout(err)}
	for i, t := range targets {
		if errors.Is(err, t) {
			e.is |= 1 << i
		}
	}
	var ne net.Error
	if errors.As(err, &ne) {
		e.netErr, e.netTimeout = true, ne.Timeout()
		if t, ok := ne.(temporary); ok {
			e.netTemporary = t.Temporary()
		}
	}
	if direct, ok := err.(net.Error); ok && direct == ne {
		return NetError{e}
	}
	return e
}

// Error returns the application error's message.
func (e *Error) Error() string { return e.msg }

// Timeout reports what os.IsTimeout reported for the application's error.
func (e *Error) Timeout() bool { return e.timeout }

// Is reports whether the application's error matched target, for the
// sentinels the library looks for. For the others it reports false, and
// errors.Is goes on to the application's error once the Error is open.
func (e *Error) Is(target error) bool {
	for i, t := range targets {
		if t == target {
			return e.is&(1<<i) != 0
		}
	}
	return false
}

// As answers for a *net.Error target from the classification: the
// application's error had a net.Error in its chain.
func (e *Error) As(target any) bool {
	if p, ok := target.(*net.Error); ok && e.netErr {
		*p = netView{e}
		return true
	}
	return false
}

// Unwrap returns the application's error once the Error is open, nil before.
func (e *Error) Unwrap() error {
	if e.open.Load() {
		return e.err
	}
	return nil
}

// netView is the net.Error the classification found, answering from it.
type netView struct{ e *Error }

func (v netView) Error() string   { return v.e.msg }
func (v netView) Timeout() bool   { return v.e.netTimeout }
func (v netView) Temporary() bool { return v.e.netTemporary }
func (v netView) Unwrap() error   { return v.e.Unwrap() }

// maxDepth bounds the walk of Open through an error's chain.
const maxDepth = 64

// Open opens every Error in err's chain: from then on they unwrap to the
// application's error. Call it once the request that got err has let its
// connection go. It calls the Unwrap methods of the chain, the application's
// included; one that panics ends the walk.
func Open(err error) {
	defer func() { _ = recover() }()
	open(err, 0)
}

func open(err error, depth int) {
	if err == nil || depth > maxDepth {
		return
	}
	switch e := err.(type) {
	case *Error:
		e.open.Store(true)
		return
	case NetError:
		e.e.open.Store(true)
		return
	case interface{ Unwrap() []error }:
		for _, x := range e.Unwrap() {
			open(x, depth+1)
		}
	case interface{ Unwrap() error }:
		open(e.Unwrap(), depth+1)
	}
}
