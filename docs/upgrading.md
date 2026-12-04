# Upgrading go-modbus

Behaviour changes that a minor release makes, and what an application does about them. Each release's full notes are in [RELEASE.md](../RELEASE.md).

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
