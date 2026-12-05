// SPDX-License-Identifier: MIT

// Package appframe tells whether the calling goroutine runs application code
// that the library called, by the frame the library calls it through, not by
// an identifier of the goroutine: the library calls the application's code
// through Call (package callback, the guarded Logger), and Inside reports
// whether Call's frame is on the calling goroutine's stack. It is the only
// place of the module that reads a stack (TestOneStackReader).
//
// The server's Shutdown and Stop use it: called from a callback, they must
// not wait for the goroutine they run on. Inside cannot say which callback,
// nor of which server or client: Shutdown then waits for all but one of its
// connections, and counts the one it leaves running as abandoned, whether it
// is its caller's or one it skipped for a callback of another instance.
//
// Inside may say false for a goroutine Call did call (a false negative, for
// example code that a callback runs on a goroutine of its own and waits
// for): Shutdown then waits for that goroutine as for any other, within
// ServerConfig.StopTimeout, and counts what it leaves. It never says true
// for a goroutine that is not in code Call called.
package appframe

import (
	"reflect"
	"runtime"
)

// Call calls f, the application's code. Its frame is what Inside looks
// for, so it is never inlined (TestCallNotInlined).
//
//go:noinline
func Call(f func()) {
	f()
}

// callEntry is the entry address of Call.
var callEntry = reflect.ValueOf(Call).Pointer()

// Inside reports whether the calling goroutine runs, at any depth, a
// function that Call called. It walks the whole stack, however deep: it is
// meant for Shutdown, not for a hot path.
func Inside() bool {
	pcs := make([]uintptr, 64)
	for {
		n := runtime.Callers(1, pcs)
		if n < len(pcs) {
			pcs = pcs[:n]
			break
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
	frames := runtime.CallersFrames(pcs)
	for {
		f, more := frames.Next()
		if f.Entry == callEntry {
			return true
		}
		if !more {
			return false
		}
	}
}
