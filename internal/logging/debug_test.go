// SPDX-License-Identifier: MIT

package logging

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"strings"
	"testing"
)

// noTime drops the time of a record, so that its text is fixed.
func noTime(level slog.Leveler) *slog.HandlerOptions {
	return &slog.HandlerOptions{Level: level, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
}

// plainLogger and plainFields are an application's own loggers: they say
// nothing about their level, so they get every entry.
type plainLogger struct{ w io.Writer }

func (p plainLogger) Debugf(f string, a ...any) { _, _ = fmt.Fprintf(p.w, "D "+f+"\n", a...) }
func (p plainLogger) Infof(f string, a ...any)  { _, _ = fmt.Fprintf(p.w, "I "+f+"\n", a...) }
func (p plainLogger) Warnf(f string, a ...any)  { _, _ = fmt.Fprintf(p.w, "W "+f+"\n", a...) }
func (p plainLogger) Errorf(f string, a ...any) { _, _ = fmt.Fprintf(p.w, "E "+f+"\n", a...) }

type plainFields struct{ plainLogger }

func (p plainFields) With(kv ...any) FieldLogger {
	_, _ = fmt.Fprintln(p.w, "With", kv)
	return p
}
func (p plainFields) DebugKV(m string, kv ...any) { _, _ = fmt.Fprintln(p.w, "DKV", m, kv) }
func (p plainFields) InfoKV(m string, kv ...any)  { _, _ = fmt.Fprintln(p.w, "IKV", m, kv) }
func (p plainFields) WarnKV(m string, kv ...any)  { _, _ = fmt.Fprintln(p.w, "WKV", m, kv) }
func (p plainFields) ErrorKV(m string, kv ...any) { _, _ = fmt.Fprintln(p.w, "EKV", m, kv) }

// The debug entries of a logger that takes them, as v1.35.1 wrote them.
func TestPrefixedLogger_DebugEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		mk   func(io.Writer) Logger
		want string
	}{
		{"std", func(w io.Writer) Logger { return NewStdLogger(log.New(w, "", 0)) },
			"tcp [debug]: TX: 01 AB fc=0x03\ntcp [debug]: 100% plain\n"},
		{"slog", func(w io.Writer) Logger { return NewSlogLogger(slog.NewTextHandler(w, noTime(slog.LevelDebug))) },
			"level=DEBUG msg=\"tcp [debug]: TX: 01 AB fc=0x03\"\nlevel=DEBUG msg=\"tcp [debug]: 100% plain\"\n"},
		{"slog fields", func(w io.Writer) Logger { return NewSlogFieldLogger(slog.NewTextHandler(w, noTime(slog.LevelDebug))) },
			"level=DEBUG msg=\"TX: 01 AB fc=0x03\" component=tcp\nlevel=DEBUG msg=\"100% plain\" component=tcp\n"},
		{"application", func(w io.Writer) Logger { return plainLogger{w} },
			"D tcp [debug]: TX: 01 AB fc=0x03\nD tcp [debug]: 100% plain\n"},
		{"application fields", func(w io.Writer) Logger { return plainFields{plainLogger{w}} },
			"With [component tcp]\nDKV TX: 01 AB fc=0x03 []\nDKV 100% plain []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			l := NewPrefixedLogger("tcp", tc.mk(&b))
			l.Debugf("TX: % X fc=0x%02x", []byte{0x01, 0xAB}, 3)
			l.Debug("100% plain")
			if b.String() != tc.want {
				t.Errorf("got\n%s\nwant\n%s", b.String(), tc.want)
			}
		})
	}
}

// counted counts how often it is formatted.
type counted struct{ n *int }

func (c counted) String() string { *c.n++; return "x" }

// A debug entry nobody takes is not formatted, and the other levels are not
// affected.
func TestPrefixedLogger_DebugNotFormatted(t *testing.T) {
	var b bytes.Buffer
	info := slog.NewTextHandler(&b, noTime(slog.LevelInfo))
	for _, tc := range []struct {
		name   string
		l      Logger
		silent bool
	}{
		{"nil", nil, true},
		{"nop", NopLogger(), true},
		{"slog without a handler", NewSlogLogger(nil), true},
		{"slog fields without a handler", NewSlogFieldLogger(nil), true},
		{"slog at info", NewSlogLogger(info), false},
		{"slog fields at info", NewSlogFieldLogger(info), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.Reset()
			n := 0
			l := NewPrefixedLogger("tcp", tc.l)
			l.Debugf("%v", counted{&n})
			l.Debug("no")
			if n != 0 || b.Len() != 0 {
				t.Errorf("formatted %d times, wrote %q", n, b.String())
			}
			l.Infof("%v", counted{&n})
			if got := strings.Count(b.String(), "level=INFO"); !tc.silent && (got != 1 || n != 1) {
				t.Errorf("info: formatted %d times, wrote %q", n, b.String())
			}
		})
	}
}

// The level is asked for each entry: one that is changed while the library
// runs takes effect at the next entry, in both directions.
func TestPrefixedLogger_DebugLevelChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		mk   func(slog.Handler) Logger
	}{
		{"slog", NewSlogLogger},
		{"slog fields", func(h slog.Handler) Logger { return NewSlogFieldLogger(h) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			var level slog.LevelVar
			l := NewPrefixedLogger("tcp", tc.mk(slog.NewTextHandler(&b, noTime(&level))))
			l.Debugf("entry %d", 1)
			level.Set(slog.LevelDebug)
			l.Debugf("entry %d", 2)
			level.Set(slog.LevelInfo)
			l.Debugf("entry %d", 3)
			if s := b.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, "entry 2") {
				t.Errorf("wrote %q, want entry 2 alone", s)
			}
		})
	}
}

// panicEnabled is a handler whose Enabled panics below the error level.
type panicEnabled struct{ slog.Handler }

func (h panicEnabled) Enabled(_ context.Context, l slog.Level) bool {
	if l < slog.LevelError {
		panic("level")
	}
	return true
}
func (h panicEnabled) WithAttrs(a []slog.Attr) slog.Handler {
	return panicEnabled{h.Handler.WithAttrs(a)}
}

// Enabled is the application's code: one that panics is reported as before.
func TestPrefixedLogger_DebugEnabledPanics(t *testing.T) {
	for _, tc := range []struct {
		method string
		mk     func(slog.Handler) Logger
	}{
		{"Debugf", NewSlogLogger},
		{"DebugKV", func(h slog.Handler) Logger { return NewSlogFieldLogger(h) }},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var b bytes.Buffer
			l := NewPrefixedLogger("tcp", tc.mk(panicEnabled{slog.NewTextHandler(&b, noTime(slog.LevelDebug))}))
			l.Debugf("entry %d", 1)
			if want := "tcp [error]: Logger." + tc.method + " did not return normally: level"; !strings.Contains(b.String(), want) {
				t.Errorf("wrote %q, want %q", b.String(), want)
			}
		})
	}
}
