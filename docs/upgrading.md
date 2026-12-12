# Upgrading go-modbus

Behaviour changes that a minor release makes, and what an application does about them. Each release's full notes are in [RELEASE.md](../RELEASE.md).

## v1.35.0: the `rtu://` server reports like the others and opens 8N2

What changed, on `rtu://` servers only (the other new server schemes are new):

- `ServerConfig.PDUTap` is called for every request the server serves (up to v1.34.x it was not called on `rtu`, contrary to its doc), a broadcast with a nil `Response`.
- The requests of one `Start` carry a `ConnectionID` of their own in `ServerPDUExchange`, `AuthorizationRequest`, `ProtocolViolation` and the handler's request (up to v1.34.x 0, which the doc reserves for "no connection").
- Without parity and with `StopBits` 0 the port opens with 2 stop bits, as MODBUS over Serial Line V1.02 section 2.5.1 requires and the client does (up to v1.34.x the port's default, 1).
- A reserved or vendor Diagnostics (FC08) sub-function ends at the line's silence instead of after 8 bytes; a two-byte one is read as before.
- `ProtocolViolation.Closed` is false for a malformed PDU: nothing is closed on a serial line.
- A frame dropped for a bad CRC (and the other frames the line drops) is counted in the new `Server.FramesDropped`, and still logged.
- A `Stop` or `Shutdown` called from one of the server's callbacks returns at once, as on `tcp`; up to v1.34.x it waited for `StopTimeout` (10 s by default) and then returned an error matching `context.DeadlineExceeded`.
- New, opt-in: `ServerConfig.UnitIDs`. Without it the server still serves every unit, which on a line shared with other slaves answers their requests too.

What to do:

- A device that expects 8N1 without parity: set `StopBits: 1`.
- A tap that should not see the serial line: skip the exchanges whose `ClientAddr` is the device path.
- Code that took `ConnectionID` 0 for "the serial line" compares `ClientAddr` instead.
- On a shared line, set `UnitIDs: modbus.MustUnitIDSet(<address>)`.

## v1.34.0: security reports have capacity of their own

What changed (otfabric/engineering OBS-R03):

- **Server.** The reports of the accept loop (`ConnectionMetrics.OnConnectionRejected` and `ServerConnectionMetrics` for a refusal of the accept loop, `AcceptErrorMetrics`) and the log entries of the same events are delivered by two goroutines, each with a queue of 64. Up to v1.33.x one goroutine wrote each warning and then made its report, and the two shared the 64 places. A refusal is therefore no longer logged before it is reported: the two arrive in no fixed order. A `Logger` that blocks no longer holds the reports, and metrics that block no longer hold the log entries. A report dropped is counted in the new `Server.SecurityEventsDropped`; `EventsDropped` stays the total, and now counts a refusal whose report and log entry were both dropped twice. A `Stop` or `Shutdown` called from one of these callbacks waits for the other goroutine within `StopTimeout`, and `AbandonedCallbacks` counts each of the two. The count of dropped events is logged in two lines: "N log entries of the accept loop (refused connections, failed accepts) were not written: the Logger had 64 waiting" and "N reports of the accept loop (refused connections, failed accepts) were not made: the application's metrics had 64 waiting"; the v1.27.0 line "N events of the accept loop … were neither logged nor reported" is gone.
- **Client.** The goroutine that delivers `ClientConnectionMetrics` events no longer calls the `Logger`: the line that counts the events it dropped, and the failure of a `ClientConnectionMetrics` that does not return normally, are logged on the client's failure lane. A request keeps at most 64 `TLSHandshakeMetrics` and `ResponseAnomalyMetrics` reports apart from its 256 log entries and ordinary observations. Dropped connection events and dropped reports are counted in the new `ClientInfo.SecurityEventsDropped`; `ClientInfo.EventsDropped` stays the total. A failure of `ClientConnectionMetrics` beyond the 16 the failure log keeps is counted in `EventsDropped` and logged as "N more calls of ClientConnectionMetrics did not return normally".

What to do:

- Nothing, for callbacks that return at once and a `Logger` that does not block.
- Code that relied on a refusal's warning reaching the `Logger` before its `OnConnectionRejected` (to join the two, for example) joins them by the remote address and the `RejectReason` instead, or uses `ServerConnectionMetrics`, whose event carries the `ConnectionID`.
- Alerting on lost security reports reads the new counters rather than `EventsDropped` or the log lines:

```go
if n := srv.SecurityEventsDropped(); n > lastSecurityDrops {
	log.Printf("%d refusals or accept failures not reported", n-lastSecurityDrops)
	lastSecurityDrops = n
}
if n := client.Info().SecurityEventsDropped; n > lastClientSecurityDrops {
	log.Printf("%d connection events or TLS and response anomaly reports not made", n-lastClientSecurityDrops)
	lastClientSecurityDrops = n
}
```

- Alerting that matched the v1.27.0 line "events of the accept loop (refused connections, failed accepts) were neither logged nor reported" matches the two lines above.

No option restores the shared queue: it would let ordinary traffic take the places of security reports again.

## v1.33.0: caps on `DialTimeout` and `TLSHandshakeTimeout`

What changed: `Config.DialTimeout` and `ServerConfig.TLSHandshakeTimeout` above `MaxTimeout` (10 min) are configuration errors: `New`, `NewServer` and the `Validate` functions return a `*ConfigurationError` naming the field. Up to v1.32.0 they took any value.

What to do: nothing, unless a dial or a TLS handshake is given more than 10 minutes. A value passed through from a user or a file needs a check:

```go
if d > modbus.MaxTimeout {
	return fmt.Errorf("dial timeout %v: at most %v", d, modbus.MaxTimeout)
}
conf.DialTimeout = d
```

## v1.33.0: at most MaxConns+1 `ShouldRetry` calls run at once

What changed: the limit of `RetryPolicy.ShouldRetry` calls of the application counts every call that runs, abandoned or not. When MaxConns+1 calls (2 for a single connection) still run, a request whose attempt failed does not call it: it fails closed with its attempt's error and `ErrDecisionTimedOut`, counted in `ClientInfo.RetryDecisions.NotCalled`. Up to v1.32.0 only the calls already abandoned counted, so requests that failed at the same time could each start one.

What to do: nothing for a `ShouldRetry` that returns at once. One that takes a while, under many concurrent requests: expect `NotCalled` to grow, and those requests not to be retried; return a delay instead of waiting in `ShouldRetry`.

## v1.32.0: decision hooks run with a bound and fail closed

What changed: `ServerConfig.AllowClient`, `Authorizer` and `ConnectionAuthorizer`, and the `ShouldRetry` of a `RetryPolicy` of the application, run on a goroutine of the library's. The connection or the request waits for each call at most its timeout (`AllowClientTimeout`, `AuthorizerTimeout`, `ConnectionAuthorizerTimeout`, `Config.RetryDecisionTimeout`; default `DefaultDecisionTimeout`, 5 s, at most `MaxDecisionTimeout`, 1 min). A call that does not return in time, that panics or exits, or that is not made because an earlier call of it still runs, fails closed: the connection is refused, the request answered with Server Device Failure, or the request not retried, with an error matching `ErrDecisionTimedOut`. The call goes on; its late decision is discarded and counted (`Server.DecisionStats`, `ClientInfo.RetryDecisions`). A server connection keeps its slot until the call returns.

What to do:

- Nothing, for hooks that return within a few seconds.
- A hook that consults something slow (a directory, a revocation service): give it a bound of its own, at most a minute, and watch `DecisionStats` for `Abandoned` and `Late`.

```go
srv, err := modbus.NewServer(&modbus.ServerConfig{
	URL:                         url,
	ConnectionAuthorizer:        authz,
	ConnectionAuthorizerTimeout: 30 * time.Second,
}, h)
if st := srv.DecisionStats().ConnectionAuthorizer; st.Abandoned > 0 {
	log.Printf("%d connection decisions still running past their bound", st.Abandoned)
}
```

- A `ShouldRetry` that waited on purpose to pace retries: return the delay instead (`return true, d`); the library waits it out without holding anything.

## v1.32.0: an unknown outcome is never retried

What changed: an attempt that failed with `ErrOutcomeUnknown` (its write may still be delivered) is returned to the caller; no `RetryPolicy` is asked, `RetryOnTimeout` included. Up to v1.31.0 `NewExponentialBackoff` with `RetryOnTimeout` retried it, and the request could return nil while the abandoned write landed after a later one.

What to do:

```go
err := client.WriteRegister(ctx, unit, addr, v)
if errors.Is(err, modbus.ErrOutcomeUnknown) {
	got, rerr := client.ReadHoldingRegister(ctx, unit, addr)
	if rerr == nil && got == v {
		err = nil // it was applied
	}
}
```

## v1.32.0: `MaxAttempts` zero means three retries

What changed: `ExponentialBackoff(base, max, 0)` and `NewExponentialBackoff` with a `MaxAttempts` of zero (or negative) retry `DefaultMaxAttempts` (3) times. Up to v1.31.0 they retried without limit.

What to do: pass the number you want.

```go
policy := modbus.NewExponentialBackoff(modbus.ExponentialBackoffConfig{
	BaseDelay:   100 * time.Millisecond,
	MaxDelay:    5 * time.Second,
	MaxAttempts: 20,
})
```

## v1.32.0: caps on `Timeout`, `StopTimeout` and `Rand`

What changed: `New` refuses a `Config.Timeout` above `MaxTimeout` (10 min); `NewServer` refuses a `StopTimeout` above `MaxStopTimeout` (10 min), a decision timeout above 1 min or negative, and a server `ConfigureTLS` that sets `Rand` (crypto/tls read it on the connection's reader). Each is a `*ConfigurationError`.

What to do: bound a timeout that comes from a user before passing it on; leave `Rand` unset (crypto/rand is used).

```go
d := min(flagTimeout, modbus.MaxTimeout)
client, err := modbus.New(modbus.Config{URL: url, Timeout: d})
```

## v1.32.0: no goroutine identity

What changed: the library no longer reads goroutine IDs. A request made from a re-dial's `Dialer`, or from a `Dialer` connection's method, with a context of its own (not the dial's) is no longer refused with `ErrReentrantRequest`: it waits within its context, and gets its answer once the request it runs in has ended at its bound. A request with the dial's context still fails at once. A `Stop` or `Shutdown` from a server callback waits until at most one share of the server's goroutines runs, within `StopTimeout`, and counts that one, the calling callback included, in `AbandonedCallbacks` until it returns and in `AbandonedCallbacksTotal`; from a callback of another server or client it does not wait for that server's last share.

What to do:

- Make requests from a `Dialer` with the context it was given, or not at all.
- After a `Stop` from a handler, expect `AbandonedCallbacks()` to count that handler until it returns.

## v1.32.0: `Close` accounts for the client's lanes

What changed: `ClientConnectionMetrics`, the failure log of `Dialer` connections and `ClientSessionCache.Put` run on lanes that belong to the client, the same across `Open` and `Close`: an observer that blocks is never called again before it returns. `Close` waits for what they have queued, its own closes included, within its bound (twice `Config.Timeout`), and counts a lane still in the application's code in `ClientInfo.AbandonedDeliveries` and `AbandonedDeliveriesTotal`. `EventsDropped` counts a drop when it happens, and the failure log's drops too. A request counted in `AbandonedRequests` now always fails with `ErrClientNotOpen`.

What to do:

- An observer or `Logger` that blocks during `Close` makes `Close` take up to its bound; return quickly, and watch `AbandonedDeliveries`.
- Totals stay when the gauges fall back: `AbandonedConnsTotal`, `AbandonedDialsTotal`, `AbandonedDeliveriesTotal`, `Server.AbandonedCallbacksTotal`.

## v1.31.0: `Client.Close` drains, then aborts

What changed: `Close` lets the requests in flight finish within `Config.Timeout`, then closes the connections under the ones still running, which fail with `ErrClientNotOpen` and are counted in `ClientInfo.AbandonedRequests`. Requests waiting for the connection, a slot of the pool or a retry fail at once with `ErrClientNotOpen`, as before. The connections then have another `Config.Timeout` to close, so `Close` returns within twice `Config.Timeout`. The closes are reported to `ClientConnectionMetrics`, and the failures of a `Dialer` connection's methods logged, on goroutines of the library, after `Close` may have returned. Up to v1.30.0 `Close` closed the connections under the requests in flight at once.

What to do:

- A shutdown path that closes a client while requests run: expect `Close` to take up to `Config.Timeout` longer, and the requests to return their own outcome when they finish in that time. To cut them short, cancel their contexts before `Close`.
- Code that read `ClientConnectionMetrics` close events right after `Close`: wait for them.
- Watch `Info().AbandonedRequests`: a request it counts may have reached the device.
- There is no option that restores the v1.30.0 behaviour.

## v1.31.0: `Server.Stop` and `Shutdown` are bounded by `StopTimeout`

What changed: `Stop`, and `Shutdown` whatever its context, wait at most `ServerConfig.StopTimeout` (default 10 s) for the server's goroutines. A handler or another callback that ignores the stop is then abandoned and counted in `AbandonedCallbacks`, and the call returns an error matching `context.DeadlineExceeded`. Up to v1.30.0 `Stop`, and a `Shutdown` whose context did not end, waited without a bound.

What to do:

- Nothing, for handlers that honour their context or return quickly.
- A `Stop` whose error was ignored or treated as fatal: it can now be a timeout; check `errors.Is(err, context.DeadlineExceeded)` and `AbandonedCallbacks()`.
- Handlers that legitimately run longer than 10 s at shutdown: raise `StopTimeout`. Any value is a bound; none waits without one.

## v1.31.0: a request abandoned while writing reports an unknown outcome

What changed: a request whose `Config.Dialer` connection is abandoned while its `Write` still runs fails with an error that matches `ErrOutcomeUnknown` as well as `ErrRequestTimedOut`. The abandoned write may still complete, and the device may then receive that request after requests the client sent later.

What to do:

- Code that checks `ErrRequestTimedOut` keeps working.
- A write that fails with `ErrOutcomeUnknown` may have been applied, possibly after a later write to the same register: read the value back before relying on it, and do not resend it blindly.

## v1.31.0: the client runs no application code under a request's turn

What changed: the error methods of a `Dialer` connection's errors run on the connection's goroutine; `ClientConnectionMetrics` events are delivered on a goroutine of the client's; `Open`, the `MinConns` pre-warm and the pool's dials wait for a `Dialer` at most `DialTimeout`, and a pool request that stops waiting gives its slot back; a `Dialer` that calls `runtime.Goexit` during a dial fails it with `ErrCallbackExited`; at most `MaxConns`+1 `Dialer` connections are kept abandoned, with a pool too. On `tcp+tls`, `New` refuses a `ConfigureTLS` result with `Renegotiation` other than `tls.RenegotiateNever`, with `Rand` set, or with `Time` set together with a `ClientSessionCache`; a `ClientSessionCache`'s `Put` runs on a goroutine of the client's, and a ticket that arrives while 16 wait is dropped and counted in `ClientInfo.EventsDropped`.

What to do:

- A `ConfigureTLS` that sets `Renegotiation`, `Rand`, or `Time` with a session cache: remove it; `New` returns a configuration error otherwise. A device that requires renegotiation can no longer be reached with this client.
- A `Dialer` that ignores its context: `Open` now fails at `DialTimeout` with an error matching `ErrRequestTimedOut` and `context.DeadlineExceeded`; the connection it returns later is closed.
- Code that read `ClientConnectionMetrics` events right after a request: wait for them.
- There is no option that restores the v1.30.0 behaviour.

## v1.30.0: the server's reader no longer writes `Logger` entries

What changed: the entries the goroutine reading a connection's requests used to write itself (each received frame at debug level, the warnings for a header it could not frame) are kept, at most 256, and written by the connection's goroutine, in order, before the request they precede is served and when the connection ends. A `Logger` that blocks no longer stops the reader, so a client that leaves cancels the handler's context at once. A `Logger` that calls `runtime.Goexit` on such an entry now closes the connection with `CloseCallbackExited` and `ErrCallbackExited`; up to v1.29.0 the connection was reported closed with `CloseReason(0)`. Entries beyond 256 waiting are dropped and counted in `Server.EventsDropped`.

What to do:

- Nothing, for a `Logger` that writes to a stream and returns. The `RX` entry of a pipelined request now appears after the previous request's handler returned, not while it ran.
- A `Logger` that may block for long: watch `Server.EventsDropped`, and make the sink asynchronous.
- There is no option that restores the v1.29.0 behaviour.

## v1.30.0: the client bounds the methods of a `Dialer` connection

What changed: the methods of a `Config.Dialer` connection run on goroutines of the connection's own. The request passes its deadline (`Config.Timeout`, or its context's) to `SetDeadline` and waits for `Read` and `Write` at most until that deadline plus 100 ms; the other methods, at most `Config.Timeout` plus 100 ms. A connection that has not returned by then is abandoned: the request fails with `ErrRequestTimedOut`, the connection's `Close` runs on a goroutine of its own, and the next request dials a new connection. `ClientInfo.AbandonedConns` counts the abandoned connections still in a method; while `MaxConns`+1 of them (2 for a single connection) remain, a request that needs a new connection fails at once with `ErrRequestTimedOut`. A method that calls `runtime.Goexit` fails with `ErrCallbackExited` instead of ending the caller's goroutine.

What to do:

- Nothing, for a `Dialer` that returns connections honouring their deadlines (a `net.Dialer`'s, a TLS or SOCKS5 connection over one): their requests end at the same deadline as before.
- A connection that ignored its deadlines and relied on the request's context to end the call: the client now ends the request; watch `Info().AbandonedConns` for connections that never return, and fix the connection.
- A connection that keeps state per goroutine, or expects its methods on the goroutine that called the client: it no longer gets that goroutine.
- There is no option that restores the v1.29.0 behaviour.

## v1.29.0: the client runs no callback while a request holds its connection

What changed: the client's observers (`AttemptMetrics`, `ResponseAnomalyMetrics`, `ClientConnectionMetrics`, `TLSHandshakeMetrics`), its `Logger` and its `RetryPolicy` no longer run while a request holds its connection (the single connection's turn, or its pool slot). What a request reports meanwhile is kept, in order, and delivered on its goroutine once it has let the connection go, before it returns; at most 256 events between two deliveries, the rest dropped and counted in `ClientInfo.EventsDropped`. A retried request holds the single connection for one attempt at a time. The re-dial of the single connection runs on a goroutine of its own: the request waits for it within its context and `DialTimeout`, one that stops waiting leaves it running as the client's one re-dial (`ClientInfo.AbandonedDial`), and `Close` cancels it without waiting for it. A request made from the client's own `Dialer`, its connection or `GetClientCertificate` fails at once with `ErrReentrantRequest`.

What to do:

- Observers that handed requests to a goroutine of their own to avoid a deadlock: they may call the client directly.
- Code or tests that read `OnRetryDial`, `ClientConnectionMetrics` or `TLSHandshakeMetrics` reports right after a request: the reports of a re-dial the request stopped waiting for, and connection events another goroutine is delivering, can arrive after it returned. Wait for them (for example until `Info().AbandonedDial` is false).
- Sequences of requests on a shared single-connection client that relied on a retried request keeping the connection across its attempts: serialise them with a lock of your own.
- A `Dialer` that does not honour its context: the request now fails at `DialTimeout` with `ErrRequestTimedOut` while the dial goes on; make the `Dialer` honour `ctx` so that `Close` ends it.
- A `Dialer` or a connection method that makes requests on the client it dials for: use another client; such a request now fails with `ErrReentrantRequest` instead of waiting until its context ended.
- There is no option that restores the v1.28.0 behaviour.

## v1.29.0: a server Shutdown that gives up leaves only the abandoned callbacks

What changed: when the context of `Server.Shutdown` ends before the server's goroutines do, the application's callbacks that ignored the stop are all that is left running; no goroutine of the library waits for them, and the reader of a connection ends even when the connection's request queue is full. `Server.AbandonedCallbacks` counts them until they return. What the server dispatches, reports and answers is unchanged.

What to do:

- Nothing is required. Code that waited for the goroutines of a stopped server by other means (a goroutine leak check that allowed for the library's waiter) can wait until `AbandonedCallbacks()` is zero instead.

## v1.28.0: each source gets a share of admission

What changed: a source (an IPv4 address, an IPv4-mapped IPv6 address counting as it, or an IPv6 /64) runs at most its share of admissions at once: `AllowClient` and, on `tcp+tls`, the TLS handshake. The share is `ServerConfig.MaxPendingPerHost`, by default max(1, MaxClients/8): 1 with the default `MaxClients` of 10. The source's further connections wait for their turn in their slot. While a slot is free every connection is admitted. When every slot is taken, a connection from a source at its share is refused (`RejectPerHostLimit`), and one from a source below its share replaces a waiting connection of the source most above its share (`RejectAdmissionEvicted` on `tcp`, `RejectTLSHandshakeEvicted` on `tcp+tls`). An explicit `MaxClientsPerHost` now counts IPv6 clients by /64.

What to do:

- A client that opens several `tcp+tls` connections at once from one source (a pool, a SCADA master with one connection per polling group, a gateway): its handshakes run a share at a time. Where that delays it, raise `MaxPendingPerHost` to the number of handshakes it needs at once, or raise `MaxClients`.
- An `AllowClient` that is slow for some clients: the other connections of the same source wait behind it. Keep it fast.
- Counting refusals by reason: expect `RejectPerHostLimit` on servers that did not set `MaxClientsPerHost`, when every slot is taken, and the new `RejectAdmissionEvicted` on `tcp`. A `switch` over `RejectReason` needs a case or a default for it.
- `MaxClientsPerHost` with IPv6 clients in one /64 (one LAN segment): size it for all of them together.
- Metrics that pair every replaced `tcp+tls` connection with an `OnTLSHandshake` call: a connection replaced while it waited for its turn has none.
- To keep the behaviour of v1.27.0: `MaxPendingPerHost: modbus.UnlimitedPendingPerHost` (the /64 grouping of an explicit `MaxClientsPerHost` stays).

## v1.27.0: `AllowClient` runs on the connection's goroutine, after the connection is counted

What changed: `ServerConfig.AllowClient` is asked on the goroutine of the connection, before anything is read from it, after the connection took its `MaxClients` slot and its `MaxClientsPerHost` count. A connection it refuses holds the slot until it returns. When the slots are all taken, a new connection is refused (`RejectMaxClients`, `RejectPerHostLimit`) without asking `AllowClient`. Calls for different connections can run at the same time. A connection closed while `AllowClient` is asked (the server stopped, replaced on `tcp+tls`) is not reported `RejectNotAllowed`, whatever it answers.

What to do:

- An `AllowClient` that keeps state (a counter, a cache): make it safe for concurrent calls.
- `MaxClients` sized to the expected clients only: leave room for the connections `AllowClient` is still deciding on, in particular when it consults something remote. One that blocks now holds a slot each, not the accept loop.
- Counting refusals by reason: a connection from a denied address that arrives while every slot is taken is now reported `RejectMaxClients`, not `RejectNotAllowed`.

## v1.27.0: refusals and failed accepts are reported off the accept loop

What changed: `ConnectionMetrics.OnConnectionRejected` and `ServerConnectionMetrics` for a connection the accept loop refused (`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`), and `AcceptErrorMetrics.OnAcceptError`, are called by the goroutine that writes the accept loop's log entries, after the log entry of the same event and in order, not on the accept loop. While the application is slow, at most 64 such events wait; the rest are neither logged nor reported, and their number is logged at warning level afterwards. After a `Shutdown` that returned because its context ended, the events still waiting are not delivered.

What to do:

- Code or tests that read a refusal's report right after the connection was refused: wait for it (it arrives before `Stop` returns).
- Counters of refusals that must be exact under a flood: the count of dropped events is in the log line "N events of the accept loop (refused connections, failed accepts) were neither logged nor reported"; alerting that matched the v1.26.0 line ("log entries of the accept loop were dropped") must match this one.
- A `Stop` or `Shutdown` called from one of these callbacks no longer runs on the accept loop: it waits for the accept loop to end and does not wait for itself, as before.

## v1.26.0: the accept loop's log entries are written off the accept loop

What changed: a server writes the log entries of its accept loop (a refused or replaced connection, a failed `Accept`) on a goroutine of its own, after the connection was refused. While the `Logger` is busy, at most 64 such entries wait; the rest are dropped, and their number is logged at warning level afterwards.

What to do:

- Code or tests that read a refusal's log line right after the connection was refused: wait for it, or count refusals with `ConnectionMetrics.OnConnectionRejected` or `ServerConnectionMetrics`, which are still called on the accept loop, before the next `Accept`.
- Alerting on the refusal lines: also match "log entries of the accept loop were dropped".

## v1.26.0: `Client.Close` is bounded by `Config.Timeout`

What changed: `Close` closes the client at once and closes its connections on a goroutine of the library. It waits for them at most `Config.Timeout`.

- If the connections are still closing then, `Close` returns an error matching `os.ErrDeadlineExceeded`. The close goes on, and the connections it closes are reported to `ClientConnectionMetrics` when it ends, from that goroutine, possibly after a new `Open`. Up to v1.25.0 `Close` waited without a bound.
- A `Close` called while another one is closing returns nil when that close ends, or at the same deadline.
- A `Close` called from the `Close` of a `Config.Dialer` connection now returns; up to v1.25.0 it deadlocked with the `Close` that closed the connection.

What to do:

- Code that treats any error of `Close` as fatal: `errors.Is(err, os.ErrDeadlineExceeded)` means the client is closed and its connections are still closing; the client can be opened again.
- A `Dialer` connection whose `Close` waits for something (a tunnel, a remote release): give it a bound of its own, shorter than `Config.Timeout`, if its end must be observed by the caller of `Client.Close`.
- `ClientConnectionMetrics` that counts open connections: a `Closed` event can arrive after `Close` has returned.
