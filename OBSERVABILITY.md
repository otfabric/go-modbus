# Observability: otfabric/go-modbus

Logging and metrics for the Modbus client and server.

Constructors, interfaces, and examples: [API.md § 5](API.md#5-logging) (logging),
[API.md § 6](API.md#6-metrics) (metrics).

## Logging (silent by default)

Both `Config.Logger` and `ServerConfig.Logger` are **nil by default** — logging is
disabled (no-op). Nothing is written unless you pass a logger explicitly.

```go
client, err := modbus.New(modbus.Config{
    URL:    "tcp://plc:502",
    Logger: modbus.NewSlogLogger(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
        Level: slog.LevelDebug,
    })),
})
```

Built-in constructors: `NewStdLogger`, `NewSlogLogger`, `NewSlogFieldLogger`,
`NopLogger()`. Optional extensions:

- **`FieldLogger`** — structured key-value methods (`With`, `DebugKV`, …)
- **`ContextLogger`** — context-aware methods for trace/span propagation

`NewSlogFieldLogger` implements `Logger`, `FieldLogger`, and `ContextLogger`.
`NewSlogLogger(nil)` / `NewSlogFieldLogger(nil)` return a no-op logger.

### Debug frame payloads

When a logger is set and debug is enabled, the transport may log raw TX/RX frames. Without a logger, or with a `NewSlogLogger` or `NewSlogFieldLogger` whose handler is not enabled for debug, these entries are not formatted. A `Logger` of your own receives every debug entry, and formats or drops it itself.
Useful for troubleshooting; high volume and potentially sensitive (register/coil
values). Prefer short diagnostic windows in production.

## Metrics

Pluggable synchronous callbacks via `Config.Metrics` / `ServerConfig.Metrics`:

| Interface | Scope |
|-----------|--------|
| `ClientMetrics` | Logical API outcome (`OnRequest`, `OnResponse`, `OnError`, `OnTimeout`) |
| `AttemptMetrics` | Optional; per transport attempt / re-dial (`OnAttempt`, `OnRetryDial`) |
| `ServerMetrics` | Per request the server read: `OnRequest` as soon as it is framed, before it is checked, authorized or handled; then one outcome, `OnResponse` or `OnError` |
| `ConnectionMetrics` | Optional, on the `ServerMetrics` value; connections the server closed to keep within `MaxClients` or refused through `AllowClient` (`OnConnectionRejected`) |
| `ConnectionLifecycleMetrics` | Optional, on the `ServerMetrics` value; connections the server starts and stops serving (`OnConnectionOpened`, `OnConnectionClosed`) |
| `ConnectionCloseMetrics` | Optional, on the `ServerMetrics` value; why the server stopped serving a connection (`OnConnectionCloseReason`) |
| `TLSHandshakeMetrics` | Optional, on the `ServerMetrics` or `ClientMetrics` value; the outcome of every TLS handshake, failed ones included, with the peer's certificates, the negotiated version and suite, and on the server the role and why a role was unusable (`OnTLSHandshake`). Since v1.21.0 |
| `AcceptErrorMetrics` | Optional, on the `ServerMetrics` value; a failed `Accept` and the wait before the next one (`OnAcceptError`). Since v1.21.0 |
| `ProtocolViolationMetrics` | Optional, on the `ServerMetrics` value; a request that breaks the framing or the structure of its function code, with its MBAP header and what the server did (`OnProtocolViolation`). Since v1.21.0 |
| `ResponseAnomalyMetrics` | Optional, on the `ClientMetrics` value; what the client skipped or discarded while waiting for a response (`OnResponseAnomaly`). Since v1.21.0 |
| `ServerConnectionMetrics` | Optional, on the `ServerMetrics` value; the lifecycle of each tcp / tcp+tls connection (rejected, opened, closed) as one typed event with its `ConnectionID` (`OnServerConnection`). Since v1.22.0 |
| `AuthorizationDecisionMetrics` | Optional, on the `ServerMetrics` value; every decision of `ServerConfig.Authorizer`, allowed or refused, with the request it was asked about (`ConnectionID`, `RequestSeq`, role, unit, function code, access, addresses), the refusal error, the exception decided and whether the authorizer failed (`OnAuthorizationDecision`). Since v1.23.0 |
| `ClientConnectionMetrics` | Optional, on the `ClientMetrics` value; every dial (with its origin, duration and error), discard (with its reason) and close of the client's connections, single or pooled, with their `ConnectionID` (`OnClientConnection`). Since v1.22.0 |

The optional interfaces are found by type assertion on the configured value,
once, in `New` and `NewServer`. A type that wraps a `ServerMetrics` or a
`ClientMetrics` (to add a label, to fan out, to count) hides the extensions of
the value it wraps unless it implements and forwards each of them; nothing
reports the loss. Assert the ones you rely on at compile time, as the examples
do, and check at start what the library found (since v1.24.0):

```go
var _ modbus.AuthorizationDecisionMetrics = (*auditMetrics)(nil)

srv, err := modbus.NewServer(&conf, h)
// ...
if !srv.MetricsExtensions().AuthorizationDecisionMetrics {
	return errors.New("audit metrics not found on ServerConfig.Metrics")
}
// Client: c.Info().MetricsExtensions
```

`ClientMetrics` reflects what the calling method returns (including exception and
protocol validation failures), **not** each internal retry. Implement
`AttemptMetrics` on the same value when you need per-attempt visibility.
Its `OnAttempt` reports the exchange on the link: an exception response is an
attempt with `err` nil, and the call's `OnError` carries the exception.

A request refused by `Config.AllowedFunctionCodes` is reported like any other
failure: `OnRequest`, then `OnError` with an error wrapping
`ErrFunctionCodeNotAllowed`. It is never sent, so `AttemptMetrics` is not called.

`OnRetryDial` reports every re-dial of a single connection: between retry
attempts and, with attempt 0, when a request starts without a usable connection
(the previous one was lost, or dropped after a timeout on `tcp`/`tcp+tls`). Its
`err` is the dial error, wrapped as described in [ERRORS.md](ERRORS.md) (it also
covers a `Config.Dialer` that failed or returned no connection); its duration
includes the TLS handshake. A
request cancelled through its context is an `OnError` with `context.Canceled`; an
expired deadline is an `OnTimeout`. On the server, a request for a function code
no handler serves is an `OnError` with `ErrIllegalFunction`, and a request a
handler leaves unanswered (`ErrNoResponse`, for example Force Listen Only Mode)
is an `OnError` with `ErrNoResponse`.

A `Diagnostics` call with more than 250 bytes of data is an `OnRequest`, then an
`OnError` with its `*ParameterError`; nothing is sent, so `AttemptMetrics` is not
called.

`ConnectionMetrics.OnConnectionRejected(addr, reason)` is called once for every
connection the server closes to keep within `ServerConfig.MaxClients`: one it
accepted when every slot was taken (`RejectMaxClients`), and on `tcp+tls` one
whose TLS handshake had not completed, closed to make room for a newer one
(`RejectTLSHandshakeEvicted`). It is also called for a connection
`ServerConfig.AllowClient` refused (`RejectNotAllowed`): that one is closed
before anything is read from it, and holds its `MaxClients` slot only while
`AllowClient` runs (since v1.27.0; before, it took none). `addr` is the remote
`host:port`. A connection accepted while the server is stopping is closed
without being reported. The method runs after the connection is closed:
`RejectNotAllowed` on the connection's goroutine; the refusals of the accept
loop (`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`), in
order, on the goroutine that delivers the accept loop's reports. The accept
loop does not wait for it: while it is slow at most 64 reports wait, the
others are dropped, counted in `Server.SecurityEventsDropped`, and their number
is logged at warning level (since v1.27.0; up to v1.26.0 it ran on the accept
loop and delayed the next `Accept`). These connections are also logged at
warning level, as before; since v1.34.0 the log entries wait in a queue of
their own, written by another goroutine, so a refusal is no longer logged
before it is reported, and a `Logger` that blocks holds no report
([Security-event capacity](#security-event-capacity-since-v1340)).

`ConnectionLifecycleMetrics.OnConnectionOpened(addr, role)` is called when the
server starts serving a `tcp` or `tcp+tls` connection (on `tcp+tls`, once its
TLS handshake has completed), with the remote `host:port` and the client's role
(empty on `tcp`); `OnConnectionClosed(addr)` is called once when it stops
serving it, after the socket is closed. Every connection reported opened is
reported closed exactly once, unless a `Shutdown` was called from one of that
connection's own callbacks: no callback runs on it after that. A callback that
calls `runtime.Goexit` does not change this (since v1.24.0): the socket is
closed first, and the close is reported with `CloseCallbackExited`. A connection the
server refused or closed to keep within `MaxClients` is never reported opened.
Both run on the connection's goroutine and must not block.

`ConnectionCloseMetrics.OnConnectionCloseReason(addr, reason, err)` is called
right after `OnConnectionClosed`, once for every connection the server served,
with why it ended and the error that ended it: the client closed it
(`CloseClientClosed`), no request within `ServerConfig.Timeout`
(`CloseIdleTimeout`), bytes the server cannot frame (`CloseMalformedFrame`), a
request PDU of the wrong length for its fields or byte count (since v1.20.0 after
answering it with exception 3), or a handler that returned `ErrProtocolError`
(`CloseProtocolError`), a response that could
not be written (`CloseWriteFailed`), another read error such as a reset
(`CloseReadFailed`), or `Shutdown` (`CloseServerStopped`); with the opt-in
limits set, no complete first request within `ServerConfig.FirstRequestTimeout`
(`CloseFirstRequestTimeout`) or a request not complete within
`ServerConfig.FrameTimeout` of its first byte (`CloseFrameTimeout`); since
v1.24.0 a connection the application closed with `Server.CloseConnection`
(`CloseByApplication`, `ErrConnectionClosed`) and one whose callback called
`runtime.Goexit` (`CloseCallbackExited`, `ErrCallbackExited`). A response
the client did not read in time is `CloseWriteFailed` with an error matching
`os.ErrDeadlineExceeded`. These causes were only logged up to v1.18.0. A
`tcp+tls` connection whose handshake failed was never served and is reported
neither opened nor closed; the failure is logged at warning level and, since
v1.21.0, reported to `TLSHandshakeMetrics`.

### When the client calls your code (since v1.29.0)

A request of a single-connection client holds the connection's turn while it
dials and exchanges, and a request of a pool holds its slot; the client's other
requests wait for them. Since v1.29.0 none of the client's observers, its
`Logger` or its `RetryPolicy` runs while a request holds either: what a
request reports while it holds them is kept, in order, and delivered on the
request's own goroutine once it has let them go, before the method returns.
An observer that blocks holds its own request, nothing else; one that makes a
request on the same client gets it served.

Up to v1.30.0 this held for the observers, the `Logger` and the
`RetryPolicy`, but not for all of the application's code: the error methods
of a `Config.Dialer` connection's errors, and on `tcp+tls` the
`ClientSessionCache` of `ConfigureTLS` (with `Renegotiation`, every handshake
callback), ran under the turn; a pool's dial held its slot without a bound
of the library; and `ClientConnectionMetrics` events could be delivered by a
request other than the one that caused them. Since v1.31.0 none of these
does (table below).

| Your code | Goroutine | Runs while the request holds the connection? | Calls into the client |
|---|---|---|---|
| `ClientMetrics` (`OnRequest`, `OnResponse`, `OnError`, `OnTimeout`), `PDUTap.OnPDU` | the caller's, before and after the request | no (as before) | any method, `Close` included |
| `AttemptMetrics.OnAttempt` | the caller's, after each attempt | no (up to v1.28.0: yes) | any method; a request is served on another turn |
| `RetryPolicy.ShouldRetry` of the application | a goroutine of the library's, after each attempt, waited for at most `Config.RetryDecisionTimeout` (default 5 s; since v1.32.0, up to v1.31.0 the caller's without a bound); past it the request fails closed with `ErrDecisionTimedOut`, counted in `ClientInfo.RetryDecisions` | no (up to v1.28.0: yes) | any method |
| `ResponseAnomalyMetrics`, `TLSHandshakeMetrics` (handshakes during a request), the `Logger` entries of a request | the caller's, after the attempt that made them | no (up to v1.28.0: yes) | any method |
| `ClientConnectionMetrics` (every event: dials, discards, closes, also for `Open` and `Close`) | the client's delivery goroutine, one event at a time, in the order they happened, the same across `Open` and `Close` (since v1.32.0; v1.31.0 started one per `Open`; up to v1.30.0 whichever request or `Close` delivered first) | no; no request waits for it; `Close` waits within its bound and counts it in `AbandonedDeliveries` (since v1.32.0) | any method |
| `AttemptMetrics.OnRetryDial`, and the events of a re-dial | the caller's, after its attempt; when the request stopped waiting for the dial, the dial's goroutine, once the dial has ended | no (up to v1.28.0: yes) | any method |
| `TLSHandshakeMetrics` for `Open`; the `Logger` entries for the failures of a `Dialer` connection's methods | the goroutine of `Open`; a goroutine of the library's for the failures (since v1.31.0; up to v1.30.0 the goroutine of `Close` or of the next request) | no | any method |
| `Config.Dialer`, `ConfigureTLS`'s callbacks and the key of `TLSClientCert`, for a re-dial of the single connection | a goroutine of the dial's own; the request waits for it within its context and `DialTimeout` | the dial holds no turn; at most one runs per client | a request with the dial's context fails at once with `ErrReentrantRequest`; one with another context waits within it (since v1.32.0; up to v1.31.0 it failed at once on the dial's goroutine) |
| the same, for a connection of a pool, and for `Open` and its `MinConns` | a goroutine of the dial's own; the request or `Open` waits for it within its context and `DialTimeout` (since v1.31.0; up to v1.30.0 their own goroutine, without a bound of the library). A pool request that stops waiting gives its slot back | the slot, at most `DialTimeout` | as above |
| the methods of a `Config.Dialer` connection, and the methods of the errors they return (`Error`, `Timeout`, `Is`, `As`, `Unwrap`; since v1.31.0) | goroutines of the connection's own, one for `Read`, one for `Write` and one for the others (since v1.30.0; up to v1.29.0 the request's); the request waits for them until its deadline plus 100 ms | yes: it is the connection | a request made there waits for the turn within its context; the request that holds it gives the turn up at its deadline plus 100 ms (since v1.32.0; up to v1.31.0 it failed at once with `ErrReentrantRequest`) |
| `ClientSessionCache.Put` of `ConfigureTLS` (`tcp+tls`) | a goroutine of the client's, in order; a ticket beyond 16 waiting is dropped and counted in `ClientInfo.EventsDropped` (since v1.31.0; up to v1.30.0 the request that read the ticket, under the turn) | no; `Close` waits within its bound and counts it in `AbandonedDeliveries` (since v1.32.0) | any method |

Calls of one callback overlap when requests run at the same time (a pool,
or a request and an abandoned re-dial); the events of one request reach it in
the order the request made them. `ClientConnectionMetrics` is the exception:
its events are delivered one at a time, in the order they happened across the
client, so that the end of a connection is never reported before its dial.
Since v1.31.0 a goroutine of the client's delivers them, since v1.32.0 the
same one across `Open` and `Close`: no request waits for that delivery, and
an observer that blocks holds only the events after it. At most 256 wait; the
others are dropped, counted in `ClientInfo.EventsDropped` when they are
dropped (since v1.32.0; up to v1.31.0 once the observer returned), since
v1.34.0 also in `ClientInfo.SecurityEventsDropped`, and the loss logged: since
v1.34.0 on the failure lane, never on the goroutine that delivers these
events, which calls no `Logger` (a `ClientConnectionMetrics` that does not
return normally is logged there too). Events can therefore arrive after the request that caused them
has returned. `Close` waits for the client's lanes (these events, the failure
log, `ClientSessionCache.Put`) within its bound, its own closes included, and
counts a lane still in the application's code then in
`ClientInfo.AbandonedDeliveries` until it is idle, and in
`AbandonedDeliveriesTotal` (since v1.32.0). Up to v1.30.0
the first goroutine that delivered also delivered the events the others
caused meanwhile, so a blocking observer could hold an unrelated request.

What a request keeps is bounded: at most 256 log entries and ordinary
observations between two deliveries, and apart from them at most 64
`TLSHandshakeMetrics` and `ResponseAnomalyMetrics` reports (since v1.34.0; up
to v1.33.x the two shared the 256). The others are dropped, counted in
`ClientInfo.EventsDropped` (the reports also in `SecurityEventsDropped`, when
they are dropped), and the loss is logged at warning level. A request makes a
few dozen per attempt at most (the skipped frames of an attempt are capped at
10, `TestTCPAttemptRecordsBoundedVolume`), so neither bound is reached in
normal operation.

A re-dial that does not return stays the client's one re-dial: requests that
need a connection wait for it within their own context and `DialTimeout`
rather than start another, also after `Close` and a new `Open`, and use the
connection it brings. `Close` cancels its context and does not wait for it; a
connection it brings after `Close` is closed and reported closed.
`ClientInfo.AbandonedDial` is true while it runs with no request waiting;
`ClientInfo.AbandonedDials` counts such dials (pool and `Open` dials
included) and `AbandonedDialsTotal` every one ever left (since v1.32.0).

A `Config.Dialer` connection is bound by the library (since v1.30.0). The
request passes its deadline (`Config.Timeout`, or its context's) to the
connection's `SetDeadline`, and waits for `Read` and `Write` until that
deadline plus 100 ms; for the other methods, `Config.Timeout` plus 100 ms. A
connection whose method has not returned by then is abandoned: the request
fails with `ErrRequestTimedOut`, the connection's `Close` runs on a goroutine
of its own, and the next request dials a new one. `ClientInfo.AbandonedConns` counts the abandoned
connections whose `Read`, `Write` or `Close` has not returned yet, and
`AbandonedConnsTotal` every one ever abandoned (since v1.32.0). While
`MaxConns`+1 of them (2 for a single connection) remain, a request that needs
a new connection fails at once with `ErrRequestTimedOut` instead of dialling,
so a device path that never returns costs a bounded number of goroutines.
A `Close` of the client while a connection's `Read` or `Write` runs makes the
request stop waiting for it at once. A request abandoned while its `Write`
still ran fails with an error matching `ErrOutcomeUnknown` as well (since
v1.31.0): the write may still be delivered, after later requests.

`Close` (since v1.31.0) lets the requests in flight finish within
`Config.Timeout`, then closes the connections under the ones still running
and counts them in `ClientInfo.AbandonedRequests` (each of them fails with
`ErrClientNotOpen`, since v1.32.0 also one whose response arrived before its
connection was closed); requests waiting for the connection fail at once. A value above zero means requests were cut off by
`Close`, and their effect on the device is unknown.
`ClientInfo.AbandonedCloses` counts the `Close` calls that returned with
`os.ErrDeadlineExceeded` because their connections were still closing (since
v1.33.0).

### When the server calls your code (since v1.29.0)

Each connection has a goroutine of its own, which serves its requests one at
a time, in the order they were read, and a goroutine that reads them ahead,
up to 16. Every callback for a connection runs on that connection's goroutine,
the `Logger` included: since v1.30.0 the entries of the reader are kept and
written on the connection's goroutine, before the request they precede is
served (up to v1.29.0 the reader wrote them itself, so a `Logger` that
blocked stopped the reader, and with it the cancellation of the handler's
context when the client left). The events of the accept loop are
delivered off it, its reports and its log entries by a goroutine each (since
v1.34.0; up to v1.33.x one goroutine delivered both). The server holds none of its locks
while your code runs. A callback that blocks therefore holds its own
connection, or the delivery of the accept loop's events, and nothing else.
These are the existing execution model, written down; v1.29.0 changes only
what a `Shutdown` that gives up leaves behind, and v1.30.0 only where the
reader's `Logger` entries are written.

| Your code | Goroutine | Calls overlap? | Context |
|---|---|---|---|
| `ServerConfig.AllowClient` | a goroutine of the library's that the connection waits for at most `AllowClientTimeout` (since v1.32.0; up to v1.31.0 the connection's), before anything is read, holding its `MaxClients` slot | across connections; at most `MaxPendingPerHost` per source | none: it gets the remote address |
| TLS: the callbacks `ConfigureTLS` installs, the key of `TLSServerCert` | the connection's, during the handshake | across connections | `tls.ClientHelloInfo.Context()`: the connection's, bounded by `TLSHandshakeTimeout`; a handshake one of them keeps running more than 100 ms past it is counted in `TLSHandshakesPastDeadline` (and its total) until it returns, since v1.33.0 |
| `ServerConfig.ConnectionAuthorizer` | a goroutine of the library's that the connection waits for at most `ConnectionAuthorizerTimeout` (since v1.32.0; up to v1.31.0 the connection's), after the handshake | across connections | the connection's |
| `TLSHandshakeMetrics` | the connection's, after the handshake | across connections | the connection's |
| `ConnectionLifecycleMetrics`, `ConnectionCloseMetrics`, `ServerConnectionMetrics` for a served connection | the connection's, at its start and end | across connections | none |
| `ServerConfig.Authorizer` | a goroutine of the library's that the connection waits for at most `AuthorizerTimeout` (since v1.32.0; up to v1.31.0 the connection's), one request at a time | across connections; one call of it may still run, abandoned, while the connection refuses its further requests without calling it | the connection's; past the bound the request is refused with Server Device Failure (`ErrDecisionTimedOut`) |
| `RequestHandler`, `ServerMetrics`, `AuthorizationDecisionMetrics`, `ServerPDUTap`, `ProtocolViolationMetrics` | the connection's, one request at a time | across connections; never for two requests of one connection | the connection's: cancelled by `Stop`, `Shutdown`, `CloseConnection` and when the client leaves, with the cause in `context.Cause` ([API.md § 3.3](API.md#33-requesthandler-interface)). The library sets no deadline |
| the `Logger`, for a connection | the connection's (since v1.30.0; up to v1.29.0 also its reader) | across connections; never with that connection's other callbacks | none |
| `ConnectionMetrics.OnConnectionRejected`, `AcceptErrorMetrics`, `ServerConnectionMetrics` for a refusal | the goroutine that delivers the accept loop's reports, one at a time, in order | no | none |
| the `Logger` for the accept loop | the goroutine that writes the accept loop's log entries, one at a time, in order (since v1.34.0; up to v1.33.x the goroutine of the reports, each entry before its report) | no | none |

**Calls into the server.** Any callback may call any method of the server:
`Addr`, `MetricsExtensions`, `AbandonedCallbacks`, `CloseConnection` of any
connection (its own included), and `Stop` or `Shutdown`. A `Stop` or
`Shutdown` from a callback does not wait for the goroutine it was called on
([API.md § 3.2](API.md#32-lifecycle), row L10 in [TESTING.md](TESTING.md)).
Since v1.32.0 the server tells that it is called from a callback of the
library by the entry PC of the library's frame on the caller's stack, not by
goroutine ID, and not which callback: it waits until at most one share of its
goroutines runs, within `StopTimeout`, and leaves that one running, counted
in `AbandonedCallbacks` until it returns and in `AbandonedCallbacksTotal`.

**Decision hooks (since v1.32.0).** `AllowClient`, `ConnectionAuthorizer` and
`Authorizer` each run with a bound (`AllowClientTimeout`,
`ConnectionAuthorizerTimeout`, `AuthorizerTimeout`, default
`DefaultDecisionTimeout`, 5 s, at most `MaxDecisionTimeout`, 1 min). A call
that does not return in time fails closed and goes on running; the connection
keeps its slot until it returns, and its late decision is discarded.
`Server.DecisionStats()` reports, per hook, the calls running, the ones
abandoned that still run, the ones ever abandoned, the late ones, and the
decisions made without calling the hook.

**When capacity is exhausted.** A connection whose callback blocks keeps its
`MaxClients` slot. When every slot is taken, a new connection is refused at
once (`RejectMaxClients`, or `RejectPerHostLimit` for a source at its
share). The refusal is reported on the accept loop's delivery goroutine. A
connection's reader stops reading once 16 requests wait, which leaves the
client to TCP flow control. At most 64 accept-loop reports wait for delivery,
at most 64 of its log entries wait for the `Logger` (since v1.34.0 apart; up
to v1.33.x 64 events for both), and at most 256 log entries of a
connection's reader wait for its goroutine. The others are dropped, counted
in `Server.EventsDropped` (since v1.30.0; the reports also in
`Server.SecurityEventsDropped`, since v1.34.0), and their number is logged at
warning level once delivery catches up.

**What `Shutdown` waits for and what it abandons.** `Shutdown(ctx)` waits for
every goroutine of the server until `ctx` ends or `ServerConfig.StopTimeout`
passes (default 10 s; since v1.31.0 `Stop` and a `Shutdown` whose context
does not end are bounded too). The callbacks still running then are
abandoned: they keep running on their own goroutines, with their
contexts cancelled, and nothing of the library waits beside them
([Callbacks a Shutdown gave up on](#callbacks-a-shutdown-gave-up-on-since-v1290)).

**Abandoned execution across restarts.** `AbandonedCallbacks` counts the
abandoned callbacks until they return, also after `Start`;
`AbandonedCallbacksTotal` counts every one ever abandoned (since v1.32.0). A connection whose
callback was abandoned keeps its `MaxClients` slot until the callback returns,
so a restarted server starts with the slots that remain, not with fresh ones.

**Servers without connections (since v1.35.0).** The table above is for the
schemes with connections: `tcp`, `tcp+tls` and, the same way, `rtuovertcp`
and `asciiovertcp`. A serial line (`rtu`, `ascii`) has one goroutine per
`Start` that reads, serves and answers each request in turn: every callback
runs on it, one request at a time, with a context that `Stop` and `Shutdown`
cancel. A datagram server (`udp`, `rtuoverudp`) has one goroutine that reads
the socket and runs no application code, and 16 workers that serve the
requests: the callbacks of up to 16 requests run at once, each on its
worker, with the context of the run. Neither has connections:
`ConnectionMetrics`, `ConnectionLifecycleMetrics`, `ConnectionCloseMetrics`,
`ServerConnectionMetrics`, `TLSHandshakeMetrics` and `CloseConnection` see
nothing of them, and the requests of a `Start` share one `ConnectionID`.
`ServerMetrics`, `Authorizer`, `AuthorizationDecisionMetrics`,
`ProtocolViolationMetrics` (requests framed; `Closed` is false: the end of
each frame is known) and
`PDUTap` (since v1.35.0 also on `rtu`) report their requests as on `tcp`. The
log entries of a datagram server's reader (a failed read, a dropped
datagram) go through the accept loop's log lane: at most 64 wait, more are
dropped and counted in `EventsDropped`. A failed read is logged and retried
after a wait that grows as for `Accept`; it is not reported to
`AcceptErrorMetrics`.

**Frames dropped (since v1.35.0).** `Server.FramesDropped` counts the frames
a server dropped without answering them and without closing a connection: on
`rtu`, `ascii` and `asciiovertcp` a frame whose CRC or LRC does not match or
that is malformed, too long or cut short (each also logged at warning level);
on `udp` and `rtuoverudp` a datagram that is not one well-formed request and
a request that found the queue full; and, with `ServerConfig.UnitIDs`, a frame
for another unit (not logged: on a shared line it is ordinary traffic). A frame that closes a connection
(`rtuovertcp` with a bad CRC, a malformed MBAP header) is not counted there:
`ConnectionCloseMetrics` (`CloseMalformedFrame`) and
`ProtocolViolationMetrics` report it.

### Security-relevant facts (since v1.21.0)

The library reports what it observes; it does not decide what is an attack.
There are no severities, no event schema, no detection rules and no sinks: an
application that wants them builds them on these callbacks, with whatever
monitoring product it uses.

| Fact | Where it is reported |
|---|---|
| Connection refused at accept (`AllowClient`, `MaxClients`, `MaxClientsPerHost`) or evicted mid-handshake | `ConnectionMetrics.OnConnectionRejected` |
| Verified tcp+tls client refused by `ServerConfig.ConnectionAuthorizer` after its handshake (since v1.23.0) | `ConnectionMetrics.OnConnectionRejected` (`RejectNotAuthorized`), `ServerConnectionMetrics` with `Err` and the role |
| TLS handshake completed or failed: version, suite, SNI, peer chain, role, unusable role | `TLSHandshakeMetrics.OnTLSHandshake` (server and client) |
| Connection opened, with the client's role; closed, and why (idle, first-request and frame timeouts, malformed frame, protocol error, write failure, reset, stop) | `ConnectionLifecycleMetrics`, `ConnectionCloseMetrics` |
| Framing or structure violation: bad MBAP length or protocol ID, bad CRC on `rtuovertcp` (since v1.35.0), wrong PDU length, contradicting fields, exception function code; the answer and close the server decided on (delivery: `ConnectionCloseMetrics`) | `ProtocolViolationMetrics.OnProtocolViolation` |
| Frame dropped without an answer: bad CRC or LRC on a serial line or `asciiovertcp`, malformed or oversized datagram, datagram queue full (since v1.35.0) | `Server.FramesDropped`, a warning in the log |
| Request refused by `ServerConfig.Authorizer` | `ServerMetrics.OnError` with an error matching `ErrNotAuthorized` (no `ConnectionID`, no inputs) |
| Every decision of `ServerConfig.Authorizer`, with its inputs (since v1.23.0) | `AuthorizationDecisionMetrics.OnAuthorizationDecision` |
| Function code not served, value out of range, handler error | `ServerMetrics.OnError`, `ServerConfig.PDUTap` |
| Every request and answer, raw | `ServerConfig.PDUTap` (server), `Config.PDUTap` (client) |
| Accept failure | `AcceptErrorMetrics.OnAcceptError` |
| Client: frame with another transaction ID or a non-zero protocol ID skipped; stale serial bytes discarded | `ResponseAnomalyMetrics.OnResponseAnomaly` |

**Correlation.** Every server callback about a connection carries its remote
`host:port`, which identifies the connection while it is open; the client's role
is in `OnConnectionOpened`, `TLSHandshakeInfo.Role`, `ProtocolViolation.ClientRole`
and `ServerPDUTap`. Since v1.22.0 the structured reports also carry a
`ConnectionID` (below), which stays unique after the connection closed and its
address is reused.

**Order on one connection (server).** `OnTLSHandshake` (tcp+tls), then
`ConnectionAuthorizer.AuthorizeConnection` (tcp+tls, when set; a refusal ends
here with `OnConnectionRejected` and `ServerConnectionRejected`), then
`OnConnectionOpened`; per request `OnRequest`, then
`OnAuthorizationDecision` (when `Authorizer` is set and the request reaches
it), then `OnResponse` or `OnError`, then `OnProtocolViolation` for a
violation, then `ServerPDUTap.OnServerPDU`; then `OnConnectionClosed` and
`OnConnectionCloseReason`. A malformed MBAP header, which never becomes a
request, is reported to `OnProtocolViolation` right before the close.

### Security-event capacity (since v1.34.0)

Review rule OBS-R03 of otfabric/engineering policy 1.11: where a queue or
another delivery mechanism of the library carries security-relevant facts
together with ordinary observations (metrics, frames, log records), ordinary
traffic cannot take the capacity those facts need. The security facts below
are those of the table above that the library delivers through a mechanism of
its own; every other one is made synchronously on the goroutine of the
connection or request it belongs to, without a queue, and is never dropped by
one. The Modbus specification mandates no event delivery to the application:
every callback here is an optional observer, and none is lossless.

| Mechanism | Security facts | Ordinary traffic | Admission | Saturation | Delivery | Shutdown or `Close` |
|---|---|---|---|---|---|---|
| Server: reports of the accept loop | `OnConnectionRejected` and `ServerConnectionMetrics` for a refusal of the accept loop (`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`, `RejectAdmissionEvicted`), `AcceptErrorMetrics` | none: the log entries of the same events wait in a queue of their own (the next row) | the accept loop queues each report without waiting; at most 64 wait | a report beyond is dropped, counted in `Server.SecurityEventsDropped` at once (and in `EventsDropped`), and the count logged through the log lane once the reports catch up | one goroutine of the run, in order; it never calls the `Logger`: a report that does not return normally is logged through the log lane | `Stop` and `Shutdown` wait for it within `StopTimeout`; after one that gave up, the reports left are dropped and counted in `SecurityEventsDropped`, and so is the `ServerConnectionMetrics` report of a refusal whose `OnConnectionRejected` was running |
| Server: log entries of the accept loop | none | the warnings of refusals and failed accepts, the count of dropped reports, the failures of the reports | queued without waiting; at most 64 wait | an entry beyond is dropped, counted in `Server.EventsDropped` only, and the count logged once the `Logger` takes entries again | another goroutine of the run, in order | as above; the entries left are counted in `EventsDropped` |
| Client: connection events | every `ClientConnectionMetrics` event (dials, their failures and TLS errors included, discards, closes) | none: the loss of events and the failures of the observer are logged on the failure lane | queued without waiting by the goroutine that caused the event; at most 256 wait | an event beyond is dropped, counted in `ClientInfo.SecurityEventsDropped` at once (and in `EventsDropped`), and the count logged on the failure lane | the client's delivery goroutine, in order; it never calls the `Logger` | `Close` waits within its bound for this lane, then for the failure lane, and counts a lane still in the application's code in `AbandonedDeliveries` |
| Client: what a request keeps while it holds its connection | `TLSHandshakeMetrics` and `ResponseAnomalyMetrics` reports | the request's `Logger` entries, `AttemptMetrics.OnRetryDial`, the failures of callbacks | at most 64 reports and, apart, at most 256 ordinary entries between two deliveries: neither takes the other's places | a report beyond is dropped, counted in `ClientInfo.SecurityEventsDropped` at once (and in `EventsDropped`), and logged after the delivery; an ordinary entry beyond is counted in `EventsDropped` only | on the request's own goroutine, in the order recorded, once it has let its connection go, before it returns: a `Logger` that blocks there holds its own request, as every synchronous callback does | delivered before the request returns; the reports of a re-dial that ends its goroutine are counted as dropped |

The ordinary losses (log entries, the failures of a `Dialer` connection, TLS
session tickets) are counted in `EventsDropped` only. `EventsDropped` stays the
total of every loss, `SecurityEventsDropped` is the part of it that was
security facts. Both are read without any callback of the application, while
the callbacks block. Under a sustained flood of security facts (a peer that
connects and is refused, again and again) memory stays at the queue bounds,
no goroutine is added per fact, and the accept loop and the requests never
wait for a consumer: `TestServerOBSR03_SecurityFloodBounded`,
`TestServerOBSR03_BlockedLoggerDoesNotHoldReports`,
`TestServerOBSR03_BlockedReportsDoNotHoldLogger`,
`TestClientOBSR03_LoggerDoesNotHoldConnectionEvents` and the other
`OBSR03` tests ([TESTING.md](TESTING.md)).

Up to v1.33.x the server delivered each refusal's warning and then its
report on one goroutine, so a `Logger` that blocked held every later report,
and the reports beyond 64 were dropped in one count with the log entries; the
client's delivery goroutine for connection events logged their loss itself,
so a `Logger` that blocked there held the events after it, and a request's
security reports shared its 256 places with its log entries. No option brings
that back ([docs/upgrading.md](docs/upgrading.md)).

### Connection identity and lifecycle (since v1.22.0)

Every transport connection of a client or a server has a `ConnectionID`,
allocated before it is dialled or when it is accepted, and the same in every
structured report about it: `TLSHandshakeInfo`, `ProtocolViolation`,
`AuthorizationRequest`, `ServerPDUExchange` and `ServerConnectionEvent` on the
server; `TLSHandshakeInfo`, `ResponseAnomaly`, `PDUExchange` and
`ClientConnectionEvent` on the client. Identifiers come from one counter per
process, starting at 1, and are never reused while the process runs; they mean
nothing across processes or restarts. The positional callbacks
(`OnConnectionOpened(addr, role)` and the others) are unchanged.

`ServerConnectionMetrics` reports each server connection rejected, opened and
closed as one event, with addresses, role, reject or close reason, error and
age. `ClientConnectionMetrics` reports each client connection dialled (Open and
pre-warm, on demand, re-dial; with the dial's duration and error), discarded
after a failure (transport error, suspect response, before a retry, failed
pre-warm) and closed by `Close`. A normal shutdown is `Closed`, never
`Discarded`. No event links a discarded connection with the one dialled after
it: the pool has no such relationship to report.

**Do not use `ConnectionID` as a metric label.** It has a new value for every
connection, so a label made from it creates series without bound. Use it in
logs, traces and audit records; count by the event's kind and reason.

| Fact | Where it is reported |
|---|---|
| Server connection rejected, opened, closed, with its ID | `ServerConnectionMetrics.OnServerConnection` |
| Client dial (origin, duration, error), discard (reason, error), close, with its ID | `ClientConnectionMetrics.OnClientConnection` |

### Per-request correlation (since v1.23.0)

Within a server connection every request the server read has a `RequestSeq`:
1 for the first, counting served, refused and malformed requests alike. The
same `ConnectionID` and `RequestSeq`, and the request's MBAP `TransactionID`,
are in its `AuthorizationRequest`, `AuthorizationDecisionEvent.Request`,
`ServerPDUExchange` and `ProtocolViolation`, so that an audit consumer can join
a decision to the exact PDU record it was made on. An MBAP header the server
could not frame is not a request: its `ProtocolViolation.RequestSeq` is 0.

Scope, as for `ConnectionID`: `RequestSeq` is per connection, and only the pair
(`ConnectionID`, `RequestSeq`) identifies a request in the process.
`TransactionID` is chosen by the client and may repeat, so it is not a key on
its own. Neither is a metric label.

| Fact | Where it is reported |
|---|---|
| A decision, joined to its PDU record | `AuthorizationDecisionEvent.Request.{ConnectionID,RequestSeq}` = `ServerPDUExchange.{ConnectionID,RequestSeq}` |
| A violation, joined to its PDU record | `ProtocolViolation.{ConnectionID,RequestSeq}` = `ServerPDUExchange.{ConnectionID,RequestSeq}` |
| A fact of the application's own (a handler's), joined to the server's reports of the request (since v1.25.0) | the request struct's `ConnectionID` and `RequestSeq` (`HoldingRegistersRequest` and every other) = `ServerPDUExchange.{ConnectionID,RequestSeq}` = `AuthorizationDecisionEvent.Request.{ConnectionID,RequestSeq}` |

Since v1.25.0 a handler method receives the same pair in its request struct,
so that a layer built on the server (an information model, an audit log)
keys what it reports by the request it concerns, and invents no identifier of
its own. Filling them costs no allocation: the request path with nothing
configured allocates what it did in v1.24.0
(`TestServeRequest_AllocationBudgetUnset`). Why a handler's context ended is
its cause (`context.Cause`: `ErrServerStopped`, `ErrConnectionClosed`,
`ErrConnectionEnded`, [API.md § 3.3](API.md#33-requesthandler-interface)); the
close itself, with its reason, is what `ConnectionCloseMetrics` and
`ServerConnectionMetrics` report.

**Cost.** The interfaces are found once, by type assertion, in `New` and
`NewServer`. The `ConnectionID` is allocated whether or not they are
implemented: one atomic increment per connection, carried in the dial's and
the connection's context, and copied into the reports above. Beyond that, a
value that implements none of the interfaces costs nothing more than before; `BenchmarkSecurityHooks` (`go test -run '^$' -bench SecurityHooks .`)
measures a loopback round trip with them absent and present, and
`TestServeRequest_AllocationBudgetUnset` pins the allocations of the request
path with nothing configured.

A consumer that forwards these facts elsewhere must not block: hand them to a
buffered channel with a non-blocking send, and count what it drops.
[examples/security_hooks/security_hooks.go](examples/security_hooks/security_hooks.go)
does that.

A `batch` plan executed on a client makes one ordinary request per window, so
each window is one `OnRequest` and one outcome; windows a stopped batch did not
attempt are never requested and not reported. `Plan.Stats` gives the requests a
plan makes, and every `WindowResult` its `Started` and `Finished` time.

`Config.PDUTap` is not a metric: it receives the raw request and response PDUs of
every answered request (exception responses included, before the calling method
validates them) with the time the response was received, for recording what a
device answered. `ServerConfig.PDUTap` is its server counterpart: the raw
request and response PDUs of every request a server dispatches, the server's
own exception answers included, with the client's address and role, the time
the request was read and the time its answer was decided, for an audit trail or
a recording of a client. Details: [API.md § 6](API.md#6-metrics).

Callbacks run on the request path: one that blocks delays its own request (see
[When the client calls your code](#when-the-client-calls-your-code-since-v1290);
on the server, the connection or the accept loop the section of each names).
Return at once, and hand slow work to a goroutine of your own. Absence of a metrics
implementation is intentional for simple apps — attach one only when you have a
concrete consumer (Prometheus, statsd, …).

Runnable examples, each with a test: [examples/client_metrics](examples/client_metrics/client_metrics.go)
(every client interface and `Config.PDUTap`),
[examples/server_metrics](examples/server_metrics/server_metrics.go) (`ServerMetrics`, the
connection interfaces and `ServerConfig.PDUTap`) and
[examples/security_hooks](examples/security_hooks/security_hooks.go) (one tcp+tls flow from
the verified identity through the connection authorizer, the request decisions,
the PDU and violation records and the close to an application-owned audit
event, delivered without blocking and with a drop count).

### Callbacks that do not return normally

Every call of the application's code is guarded where the library makes it. A
call that does not return normally is stopped there, logged at error level with
the value it ended with and its stack, and handled as an error of that call; the
goroutine, and with it the process, goes on. The library holds none of its
locks when it logs.

| Callback | Logged as | Handled as |
|---|---|---|
| `RequestHandler` method | `panic in handler for FC 0x.. from <client>` (the v1.15.3 text, kept for log filters) | the client gets a Server Device Failure exception |
| `ServerMetrics` method | `panic in ServerMetrics.OnRequest for FC 0x.. from <client>` (the v1.15.3 text) | the request is answered as if the method had returned |
| `Is` or `Unwrap` of a handler's error | `the error of the handler for FC 0x.. from <client> did not return normally` | the client gets a Server Device Failure exception |
| `ConnectionMetrics.OnConnectionRejected` | `ConnectionMetrics.OnConnectionRejected for <addr> did not return normally` | the server goes on as if it had returned |
| `ConnectionLifecycleMetrics` method | `ConnectionLifecycleMetrics.OnConnectionOpened for <addr> did not return normally` (or `OnConnectionClosed`) | the server goes on as if it had returned: the connection is served |
| `ConnectionCloseMetrics.OnConnectionCloseReason` | `ConnectionCloseMetrics.OnConnectionCloseReason for <addr> did not return normally` | the server goes on as if it had returned |
| `ServerPDUTap.OnServerPDU` | `ServerPDUTap.OnServerPDU for <addr> did not return normally` | the response is sent as if it had returned |
| `ServerConfig.AllowClient` | `ServerConfig.AllowClient for <addr> did not return normally` | the connection is refused (`RejectNotAllowed`) |
| `ServerConfig.Authorizer` | `RequestAuthorizer.AuthorizeRequest for FC 0x.. from <client> did not return normally` | the request is refused with Server Device Failure; the handler is not called |
| `ServerConfig.ConnectionAuthorizer` | `ConnectionAuthorizer.AuthorizeConnection for <addr> did not return normally` | the connection is refused (`RejectNotAuthorized`): it fails closed |
| `AuthorizationDecisionMetrics.OnAuthorizationDecision` | `AuthorizationDecisionMetrics.OnAuthorizationDecision for FC 0x.. from <client> did not return normally` | the request is served or refused as decided |
| `Is` or `Unwrap` of the authorizer's error | `the error of the authorizer for FC 0x.. from <client> did not return normally` | the request is refused with Server Device Failure |
| `TLSHandshakeMetrics.OnTLSHandshake` (server) | `TLSHandshakeMetrics.OnTLSHandshake for <addr> did not return normally` | the server goes on as if it had returned |
| `ProtocolViolationMetrics.OnProtocolViolation` | `ProtocolViolationMetrics.OnProtocolViolation for <addr> did not return normally` | the server goes on as if it had returned |
| `AcceptErrorMetrics.OnAcceptError` | `AcceptErrorMetrics.OnAcceptError did not return normally` | the server goes on as if it had returned; the accept loop never waited for it (since v1.27.0) |
| private key of `TLSServerCert` (a `crypto.Signer`) | `TLS handshake with <client> did not return normally` | the handshake fails and the connection is closed |
| `ServerConnectionMetrics.OnServerConnection` | `ServerConnectionMetrics.OnServerConnection (<kind>) for <addr> did not return normally` | the server goes on as if it had returned |
| `ClientMetrics`, `AttemptMetrics`, `TLSHandshakeMetrics`, `ResponseAnomalyMetrics`, `ClientConnectionMetrics` method | `ClientMetrics.OnResponse did not return normally: …` | the request goes on as if it had returned; its result is unchanged |
| `PDUTap.OnPDU` | `PDUTap.OnPDU did not return normally: …` | the call goes on as if it had returned; its result is unchanged |
| `RetryPolicy.ShouldRetry` | `RetryPolicy.ShouldRetry did not return normally: …` | no retry: the call returns the error of its attempt |
| `Config.Dialer` | `Config.Dialer did not return normally: …` | the dial fails with an error that says so (`Open` returns it, or the request that dialled) |
| method of a `Config.Dialer` connection | `net.Conn.Read (Config.Dialer) did not return normally: …` | that method fails with an error that says so: the request fails and the connection is not used again; `RemoteAddr`, `LocalAddr` return nil; `Close` returns the error |
| private key of `TLSClientCert` | `TLS handshake did not return normally: …` | the dial fails |
| `Logger` method (and `FieldLogger.With`) | `<component> [error]: Logger.Debugf did not return normally: …`, through the same Logger's `Errorf` | the entry is lost; if `Errorf` does not return normally either, so is the report. A `FieldLogger` whose `With` fails is used through its plain methods |

On v1.15.3 only the first two rows were guarded: a client callback that did not
return normally reached the caller of the client method, and on the server, and
on the client's own goroutines (the interrupt of a cancelled request), it ended
the process.

Not guarded: the methods of an error a `Config.Dialer` or its connection returns
(`errors.Is` and `errors.As` call them on the caller's goroutine), and the
interfaces of `batch`, `sunspec` and `codec`, which run synchronously on the
caller's goroutine. A call that ends its goroutine with `runtime.Goexit` cannot
be stopped: on the server (since v1.24.0) its goroutine ends, and the server
closes the connection and reports what ended, with `ErrCallbackExited`:

| Callback that called `runtime.Goexit` | What the server does |
|---|---|
| `RequestHandler` method, `ServerMetrics` method, `ServerPDUTap`, a connection's `Logger` entry | the request is not answered; `OnError` with `ErrCallbackExited` if its outcome was not reported yet; the connection is closed with `CloseCallbackExited` |
| `ServerConfig.Authorizer` | the request is refused and not answered; `OnAuthorizationDecision` with `Failed` and `ErrCallbackExited`; the connection is closed with `CloseCallbackExited` |
| `ServerConfig.ConnectionAuthorizer` | the connection is refused: `RejectNotAuthorized`, `ServerConnectionEvent.Err` wrapping `ErrCallbackExited` |
| `ServerConfig.AllowClient` | the connection is closed and reported as `RejectNotAllowed`; its slot is given back (since v1.27.0 it runs on the connection's goroutine; before, a new goroutine took over the accept loop) |
| `ConnectionMetrics`, `ServerConnectionMetrics` or `AcceptErrorMetrics` method, or a `Logger` entry, for an event of the accept loop | that event's remaining report is lost; a new goroutine delivers the events still waiting |
| `ConnectionLifecycleMetrics.OnConnectionOpened` | the connection is closed and reported closed (`CloseCallbackExited`) |

Up to v1.23.1 such a connection kept its socket and its `MaxClients` slot until
`Stop`, and was reported closed with `CloseReason(0)`. Up to v1.29.0 a `Logger`
entry written by the connection's reader (a received frame, a malformed
header) that called `runtime.Goexit` ended the reader instead, and the
connection was reported closed with `CloseReason(0)` and no error; since
v1.30.0 the connection's goroutine writes those entries, and the row above
applies.

On the client, a method of a `Config.Dialer` connection that calls
`runtime.Goexit` ends a goroutine of the connection's own (since v1.30.0):
the method fails at once with `ErrCallbackExited`, so does the request, and
the next request dials a new connection. Up to v1.29.0 it ended the goroutine
of the request's caller.

`ServerMetrics.OnRequest` sees the function code before the server has checked
it, so a table indexed by function code needs room for all 256 values. It is
called for every request read, also for one the server then answers itself or
the authorizer refuses: it is not a record that a handler ran.

### Callbacks a Shutdown gave up on (since v1.29.0)

A `Server.Shutdown` whose context ends before the server's goroutines do
returns `ctx.Err()`, and a `Shutdown` or `Stop` that reaches
`ServerConfig.StopTimeout` first (since v1.31.0) an error matching
`context.DeadlineExceeded`; either leaves the application's callbacks that ignored the
stop running, each on the goroutine it was called on (its connection's, or
one that delivers the accept loop's events); no goroutine of the library runs
beside them. `Server.AbandonedCallbacks()` reports how many there are: one per
connection, one for the accept loop's reports and one for its log entries
(since v1.34.0), each taken off when it returns, also after the server was
started again. The accept loop's events still waiting when the `Shutdown`
returns are not delivered: they are dropped and counted, the reports in
`SecurityEventsDropped`. A handler that
returns afterwards has its outcome reported as it happened
(`ServerMetrics.OnResponse` or `OnError`), its answer is not written, and its
connection is reported closed with `CloseServerStopped`. A value that stays
above zero is code of the application that does not honour its context.

### Accept errors

A server whose `Accept` fails (other than because it is stopping) logs a warning
with the error and the wait before the next attempt, `failed to accept client
connection (next attempt in 5ms): …`: 5 ms after the first failure, doubling to
at most 1 s, so a listener that keeps failing produces about one line a second.
Since v1.21.0 a `ServerMetrics` value that implements `AcceptErrorMetrics` is
also told of each, with the same error and wait.

## Related

- Retry classification and write at-least-once: [API.md § 7](API.md#7-retry-policy)
- Error taxonomy: [ERRORS.md](ERRORS.md)
