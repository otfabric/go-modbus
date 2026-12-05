// SPDX-License-Identifier: MIT

package modbus

import (
	"time"

	intsession "github.com/otfabric/go-modbus/internal/session"
)

// RetryPolicy is the public alias for the internal/session.RetryPolicy.
// It is accepted by Config and implemented by NoRetry and
// the ExponentialBackoff helpers.
//
// ShouldRetry runs on the goroutine executing the request, after each failed
// attempt, without the request holding its connection (since v1.29.0; up to
// v1.28.0 the single connection's turn was held): the delay it returns is
// waited for without it too, and it may make requests on the same client.
//
// Built-in policies classify by error only (not function code). Retries apply
// equally to reads and writes; after a request may have been written to the
// wire, a retry can deliver a write at least once. Prefer NoRetry for
// non-idempotent writes, or use application-level idempotency.
//
// An attempt whose outcome is unknown (an error that matches
// ErrOutcomeUnknown: its write may still be delivered, after a retry's) is
// never retried: the client does not call ShouldRetry for it, and the
// request returns that error (since v1.32.0; up to v1.31.0 a policy that
// retried ErrRequestTimedOut retried it).
//
// ShouldRetry is a decision of the application: the client waits for it at
// most Config.RetryDecisionTimeout, and fails closed (no retry) when it does
// not return by then, does not return normally, or cannot be called (see
// Config.RetryDecisionTimeout). The policies of this package are the
// library's code and are called directly.
type RetryPolicy = intsession.RetryPolicy

// ExponentialBackoffConfig is the public alias for the internal/session.ExponentialBackoffConfig.
type ExponentialBackoffConfig = intsession.ExponentialBackoffConfig

// Jitter selects how a policy of NewExponentialBackoff spreads its waits, so
// that clients that fail at the same moment do not retry in step (see
// ExponentialBackoffConfig.Jitter). The zero value, JitterNone, keeps the
// exact schedule.
type Jitter = intsession.Jitter

const (
	// JitterNone waits exactly BaseDelay × 2^attempt, capped at MaxDelay.
	JitterNone = intsession.JitterNone
	// JitterFull waits a duration drawn uniformly from zero to that delay.
	JitterFull = intsession.JitterFull
	// JitterEqual waits at least half of that delay and at most all of it.
	JitterEqual = intsession.JitterEqual
)

// DefaultMaxAttempts is the number of retries of an exponential back-off
// whose MaxAttempts is zero or negative (ExponentialBackoffConfig.MaxAttempts,
// ExponentialBackoff). Since v1.32.0; up to v1.31.0 zero meant unlimited
// retries.
const DefaultMaxAttempts = intsession.DefaultMaxAttempts

// NoRetry returns a RetryPolicy that never retries; requests fail on the first error.
// This is the default behaviour when Config.RetryPolicy is nil.
func NoRetry() RetryPolicy { return intsession.NoRetry() }

// ExponentialBackoff returns an exponential back-off RetryPolicy with common defaults.
// delay grows as base × 2^attempt, capped at maxDelay; retries stop after maxAttempts.
// Passing maxAttempts = 0 (or a negative value) means DefaultMaxAttempts, 3
// (since v1.32.0; up to v1.31.0 it meant unlimited retries).
func ExponentialBackoff(base, maxDelay time.Duration, maxAttempts int) RetryPolicy {
	return intsession.ExponentialBackoff(base, maxDelay, maxAttempts)
}

// NewExponentialBackoff constructs an exponential back-off RetryPolicy from a
// full ExponentialBackoffConfig, allowing control over RetryOnTimeout, Jitter
// and the number of attempts (MaxAttempts; zero means DefaultMaxAttempts). With Jitter set it draws each wait from a source of
// its own that is safe for concurrent use.
func NewExponentialBackoff(cfg ExponentialBackoffConfig) RetryPolicy {
	return intsession.NewExponentialBackoff(cfg)
}
