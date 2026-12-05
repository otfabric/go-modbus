// SPDX-License-Identifier: MIT

package apperr

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
)

// appNetErr is an application error that is a net.Error.
type appNetErr struct{ timeout bool }

func (e *appNetErr) Error() string   { return "app net error" }
func (e *appNetErr) Timeout() bool   { return e.timeout }
func (e *appNetErr) Temporary() bool { return true }

// errApp is a sentinel of the application's, not one of targets.
var errApp = errors.New("app sentinel")

func TestClassify_NilAndLibraryErrors(t *testing.T) {
	if Classify(nil) != nil {
		t.Error("Classify(nil) is not nil")
	}
	e := Classify(io.EOF)
	if Classify(e) != e {
		t.Error("an Error is classified again")
	}
	n := Classify(&appNetErr{})
	if _, ok := n.(NetError); !ok {
		t.Fatalf("a net.Error is classified as %T, want NetError", n)
	}
	if Classify(n) != n {
		t.Error("a NetError is classified again")
	}
}

// The classification answers for the sentinels the library looks for, and
// for nothing else until it is open: it does not unwrap to the application's
// error before.
func TestError_ClosedThenOpen(t *testing.T) {
	app := fmt.Errorf("read: %w: %w", io.ErrUnexpectedEOF, errApp)
	err := Classify(app)
	if err.Error() != app.Error() {
		t.Errorf("Error() = %q, want %q", err.Error(), app.Error())
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("the classification lost io.ErrUnexpectedEOF")
	}
	if errors.Is(err, io.EOF) {
		t.Error("the classification matches io.EOF, which the error does not")
	}
	if errors.Is(err, errApp) {
		t.Error("the application's sentinel is reachable before Open")
	}
	var ne net.Error
	if errors.As(err, &ne) {
		t.Error("an error without a net.Error in its chain is one")
	}
	if os.IsTimeout(err) {
		t.Error("the error is a timeout")
	}

	wrapped := errors.Join(errors.New("other"), fmt.Errorf("attempt: %w", err))
	Open(wrapped)
	if !errors.Is(err, errApp) {
		t.Error("the application's sentinel is not reachable after Open")
	}
	if errors.Unwrap(err) != app {
		t.Error("Unwrap does not return the application's error after Open")
	}
}

// A net.Error deeper in the chain is answered for by a view of the
// classification; one that is the error itself makes the result a NetError,
// as crypto/tls asserts the type directly.
func TestError_NetErrors(t *testing.T) {
	inner := &appNetErr{timeout: true}
	app := fmt.Errorf("wrapped: %w", inner)
	err := Classify(app)
	if _, ok := err.(*Error); !ok {
		t.Fatalf("Classify = %T, want *Error", err)
	}
	if os.IsTimeout(err) != os.IsTimeout(app) {
		t.Error("os.IsTimeout answers otherwise than for the application's error")
	}
	var ne net.Error
	if !errors.As(err, &ne) {
		t.Fatal("the net.Error in the chain was lost")
	}
	if !ne.Timeout() || !ne.(temporary).Temporary() || ne.Error() != "wrapped: app net error" {
		t.Errorf("view: timeout %v, %q", ne.Timeout(), ne.Error())
	}
	if errors.Unwrap(ne) != nil {
		t.Error("the view unwraps before Open")
	}
	var other *os.PathError
	if errors.As(err, &other) {
		t.Error("As answers for a target that is not *net.Error")
	}

	direct := Classify(inner)
	n, ok := direct.(NetError)
	if !ok {
		t.Fatalf("Classify = %T, want NetError", direct)
	}
	if !n.Timeout() || !n.Temporary() || n.Error() != "app net error" {
		t.Errorf("NetError: timeout %v, %q", n.Timeout(), n.Error())
	}
	if !errors.As(n, &ne) || errors.Is(n, io.EOF) || n.Unwrap() != nil {
		t.Error("NetError does not answer as its classification")
	}
	Open(n)
	if n.Unwrap() != inner || !errors.As(direct, new(*appNetErr)) {
		t.Error("NetError does not unwrap to the application's error after Open")
	}
}

// panicUnwrap is an error whose Unwrap panics.
type panicUnwrap struct{}

func (panicUnwrap) Error() string { return "panics" }
func (panicUnwrap) Unwrap() error { panic("unwrap") }

// deep is an error chain of n levels around err.
type deep struct {
	n   int
	err error
}

func (d deep) Error() string { return "deep" }
func (d deep) Unwrap() error {
	if d.n == 0 {
		return d.err
	}
	return deep{n: d.n - 1, err: d.err}
}

// Open survives an Unwrap that panics, and stops at maxDepth.
func TestOpen_Bounded(t *testing.T) {
	Open(nil)
	Open(panicUnwrap{})

	err := Classify(io.EOF)
	Open(deep{n: maxDepth + 1, err: err})
	if errors.Unwrap(err) != nil {
		t.Error("Open went past maxDepth")
	}
	Open(deep{n: maxDepth - 2, err: err})
	if errors.Unwrap(err) != io.EOF {
		t.Error("Open did not reach an Error within maxDepth")
	}
}
