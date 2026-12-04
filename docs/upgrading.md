# Upgrading go-modbus

Behaviour changes that a minor release makes, and what an application does about them. Each release's full notes are in [RELEASE.md](../RELEASE.md).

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
