// SPDX-License-Identifier: MIT

package modbus

import (
	"log"
	"log/slog"

	intlog "github.com/otfabric/go-modbus/internal/logging"
)

// Logger is the logging interface accepted by Config and ServerConfig.
// Implement this interface to integrate any structured or levelled logging library
// (e.g. zap, zerolog, slog, logrus).
//
// The methods are called synchronously: on a client from the goroutine of the
// method that logs, on a server from the server's own goroutines (two per
// connection). A client request that logs while it holds its connection (the
// turn of the single connection, or its pool slot) keeps the entries and
// writes them, in order, once it has let the connection go, before it
// returns (since v1.29.0; see ClientInfo.EventsDropped for the bound); those
// of a re-dial it stopped waiting for are written on the dial's goroutine. The entries of a server's accept loop (refused connections,
// failed accepts) are written by a goroutine of the server instead, in order,
// so that admitting connections never waits for the application: while the
// Logger is busy at most 64 of these entries wait and the others are dropped,
// counted in Server.EventsDropped, and their number is logged once it takes
// them again. Since v1.34.0 that goroutine writes only log entries: the
// metrics reports of the same events are delivered by another goroutine,
// which never waits for the Logger, so an entry is no longer written before
// the report of its event and a Logger that blocks no longer holds the
// reports (see Server.SecurityEventsDropped). Stop and Shutdown wait for that goroutine
// as for the server's others; after a Shutdown that returned because its
// context ended, the entries still waiting are dropped. A method that does not return normally is
// stopped there: the library goes on as if it had returned, and reports it
// once, at error level with the stack, through the same Logger's Errorf (on
// the formatted path, whatever the Logger implements); if that call does not
// return normally either, the entry is lost. This holds for the FieldLogger
// methods too, With included.
type Logger interface {
	Debugf(format string, args ...any)
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
	Errorf(format string, args ...any)
}

// NewStdLogger wraps a stdlib *log.Logger so it satisfies the Logger interface.
// If l is nil, output is written to os.Stdout with no flags.
func NewStdLogger(l *log.Logger) Logger {
	return intlog.NewStdLogger(l)
}

// NewSlogLogger wraps a slog.Handler so it satisfies the Logger interface.
// Use slog.NewJSONHandler, slog.NewTextHandler, or any third-party handler.
func NewSlogLogger(h slog.Handler) Logger {
	return intlog.NewSlogLogger(h)
}

// NopLogger returns a Logger that discards all log output.
// Useful in tests or when logging is intentionally disabled.
func NopLogger() Logger {
	return intlog.NopLogger()
}

// FieldLogger extends Logger with structured key-value logging. If the value
// assigned to Config.Logger also implements FieldLogger, the library uses the
// structured methods for internal log entries, providing richer observability
// with tools like slog, zap, or zerolog.
//
// When a FieldLogger is provided, PrefixedLogger automatically adds the component
// name as a "component" structured field instead of string-prepending it.
type FieldLogger = intlog.FieldLogger

// NewSlogFieldLogger wraps a slog.Handler as a FieldLogger with full structured
// key-value support. Use with slog.NewJSONHandler or slog.NewTextHandler for
// rich structured output (e.g. JSON logs with "component", "unit", "fc" fields).
// The returned value also implements ContextLogger.
func NewSlogFieldLogger(h slog.Handler) FieldLogger {
	return intlog.NewSlogFieldLogger(h)
}

// ContextLogger extends Logger with context-aware logging methods. If the
// Logger assigned to Config.Logger also implements ContextLogger, the library
// can propagate trace/span context and request-scoped fields through log
// entries. NewSlogFieldLogger returns a logger that implements ContextLogger.
type ContextLogger = intlog.ContextLogger

// logger is the internal prefixing adapter used by transports, client, and server.
// It wraps the internal logging.PrefixedLogger; kept as a type alias for compatibility.
type logger = intlog.PrefixedLogger

// newLogger creates a prefixing logger for internal use.
func newLogger(prefix string, l Logger) *logger {
	return intlog.NewPrefixedLogger(prefix, l)
}
