# go-modbus Releases

## v1.35.5

**Date:** 2027-01-02
**Previous release:** v1.35.4

Patch release of the `modbus-cli` binaries: the nested module `cmd/modbus-cli` is built on go-modbus v1.35.4. The library is unchanged.

### Changed

- `modbus-cli` is built on go-modbus v1.35.4 (was v1.35.2) (RELEASE.md, v1.35.3..v1.35.4). v1.35.4 changes only the `rtu://` server, and the CLI is a client, so it behaves as before.

---

## v1.35.4

**Date:** 2027-01-02
**Previous release:** v1.35.3

Patch release: an `rtu://` server on a loaded host no longer drops valid requests whose end is the line's silence. Exported API and wire format are unchanged.

### Fixed

- **`rtu://` server:** a request whose length the frame does not say (Return Query Data, FC08 sub-function 00 00, and function codes the library does not know) could be dropped when the server's goroutine was held up for more than 20 ms while it read the frame: the read reported a timeout although the rest of the frame was waiting, and the server took that for the line's silence. The client then timed out. A timeout now ends the request only when its CRC matches or a second read times out too, as the client has read such responses already. A complete request is answered as soon as before; a frame that was cut short is dropped 20 ms later. The `rtu://` server has had this since v1.34.0, its first release. The other server schemes do not use the silence.

---

## v1.35.3

**Date:** 2027-01-01
**Previous release:** v1.35.2

Patch release of the `modbus-cli` binaries: the nested module `cmd/modbus-cli` is built on go-modbus v1.35.2. The library is unchanged.

### Changed

- `modbus-cli` is built on go-modbus v1.35.2 (was v1.35.0) (RELEASE.md, v1.35.1..v1.35.2). The CLI sets no `Logger` and closes its client after its command has returned, so it behaves as before.

---

## v1.35.2

**Date:** 2027-01-01
**Previous release:** v1.35.1

Patch release: a request that finished while `Client.Close` was draining keeps its response, and debug log entries that nobody receives are no longer formatted. Exported API, wire format and the entries that are written are unchanged.

### Fixed

- A request whose response had arrived within the drain of `Client.Close` could fail with `ErrClientNotOpen` when `Close` went on before the request had returned. It now returns its response, as the documentation of `Close` says since v1.31.0. A write reported as failed this way had been carried out by the device. A request whose own `AttemptMetrics.OnAttempt` calls `Close` reports `ErrClientNotOpen` as before. Requests that the drain abandoned still fail with `ErrClientNotOpen` and are counted in `ClientInfo.AbandonedRequests`.

### Changed

- Without a `Logger` (the default), and with a `NewSlogLogger` or `NewSlogFieldLogger` whose `slog.Handler` is not enabled for debug, the debug entry of each frame is not formatted. A client request of 125 registers makes 15 allocations instead of 23 without a logger, and 29 instead of 39 with `NewSlogLogger` at info (`BenchmarkClientLogging`, tcp, 2027-01-01, Apple M1, go1.27.5); no gain in processor time is claimed, as it was within the spread of the measurement. The handler's `Enabled` is asked once more for each debug entry, at the point where the logger was called already, so a level that changes at run time takes effect as before. A `Logger` of the application's own still receives every debug entry.

---

## v1.35.1

**Date:** 2026-12-12
**Previous release:** v1.35.0

Patch release of the `modbus-cli` binaries: the nested module `cmd/modbus-cli` is built on go-modbus v1.35.0. The library is unchanged.

### Changed

- `modbus-cli` is built on go-modbus v1.35.0 (was v1.34.0) (RELEASE.md, v1.34.1..v1.35.0). v1.35.0 changes only the server, and the CLI is a client: its client is unchanged from v1.34.x, so the CLI behaves as before.

---

## v1.35.0

**Date:** 2026-12-12
**Previous release:** v1.34.1

Minor release: the server serves every framing the client has (#109). Beside `tcp`, `tcp+tls` and `rtu`, `NewServer` takes `udp://` (one Modbus/TCP request per datagram), `ascii://` (one slave on a serial line), `rtuovertcp://` and `asciiovertcp://` (RTU and ASCII frames on accepted TCP connections) and `rtuoverudp://` (one RTU frame per datagram). `ServerConfig.UnitIDs` makes a server on a serial framing answer only its own slave addresses. The handler, `Authorizer`, metrics, `PDUTap` and the lifecycle are the same on each. No specification defines MBAP over UDP or RTU or ASCII frames over TCP or UDP: those servers read what this library's client writes. The new server framings are tested against this library's client only, not against an independent stack. Nothing changes on the wire of the client or of the `tcp` and `tcp+tls` servers. The `rtu://` server changes in ways listed under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

### Added

- `udp://` server: each datagram is one request, answered to its source. A datagram larger than the largest request (also one the system fails to read for its size, as Windows does), shorter than a header, whose MBAP length is not the rest of the datagram or whose protocol ID is not 0 is dropped and counted, never answered. One goroutine reads the socket and runs no application code; 16 workers serve the requests, with 16 more waiting, beyond which a request is dropped and counted. The source address of a datagram is not authenticated, so the server admits no source and keeps no per-source state; the connection, TLS and serial settings and `UnitIDs` are configuration errors. `Timeout` (default 1 s) is the deadline of each answer. A UDP server can amplify traffic to a forged source, up to about 32 times on `udp` and 64 times on `rtuoverudp` (Report Server ID), and an `Authorizer` decision on `ClientAddr` can refuse sources but never grant them: SECURITY.md says how to deploy it.
- `rtuoverudp://` server: the same, with one RTU frame per datagram (a bad CRC drops it), `UnitIDs`, and no answer to a broadcast (unit id 0), this library's choice, as gateways do.
- `rtuovertcp://` server: RTU frames on each accepted connection, with the defaults, limits and admission of `tcp`. A request ends at the length its function code and byte count give; a Return Query Data request (FC08 sub-function 00 00, any N x 2 bytes, Modbus Application Protocol V1.1b3 section 6.8.1), a reserved or vendor FC08 sub-function or a function code the server does not frame ends at the first length, up to 256 bytes, at which the CRC matches. A frame whose CRC does not match closes the connection (`CloseMalformedFrame`, and `ProtocolViolationMetrics` with the unit id and function code), as a stream has no silence to resynchronise on. Broadcasts are served and not answered.
- `asciiovertcp://` server: ASCII frames (`:` … CR LF, MODBUS over Serial Line V1.02 section 2.5.2.1) on each accepted connection, with the defaults, limits and admission of `tcp`; `FrameTimeout` runs from each `:`. A frame with a bad LRC, malformed or too long is dropped and counted, and the connection kept. Broadcasts are not answered.
- `ascii://` server: one slave on a serial line, with the serial settings of `rtu` and the client's ASCII defaults (7 data bits, 2 stop bits without parity, 1 with); `Timeout` (default 1 s) is the inter-character timeout; `UnitIDs` is required. Frames it cannot use are dropped and counted; broadcasts are not answered (section 2.1). The end of frame is always LF: Change ASCII Input Delimiter (FC08 00 03) is not honoured.
- `ServerConfig.UnitIDs`, `UnitIDSet`, `NewUnitIDSet`, `MustUnitIDSet`: the slave addresses (1 to 247, each once; section 2.2) a server on `rtu`, `ascii`, `rtuovertcp`, `rtuoverudp` or `asciiovertcp` is. A frame for another unit is dropped before it is served (no answer, no handler, no report) and counted in `FramesDropped`. Required on `ascii`; without it `rtu` and the tunnels serve every unit; refused on `tcp`, `tcp+tls` and `udp`. A set, not a slice, so that `ServerConfig` stays comparable with `==`.
- `Server.FramesDropped`: the frames a server dropped without answering them and without closing a connection (bad CRC or LRC, malformed, too long or cut short frames on `rtu`, `ascii` and `asciiovertcp`; malformed or oversized datagrams and requests beyond the queue on `udp` and `rtuoverudp`; frames for another unit).
- API.md § 3.1.1 "Server transports": the framing, settings, units, broadcast rule and handling of bad frames of each scheme. The schemes new in this release refuse every setting that does not apply to them; `tcp` and `rtu` ignore them, as before.

### Changed

- `ProtocolViolationMetrics`, `ServerPDUTap`, `ConnectionCloseMetrics` (`CloseMalformedFrame`), `ConnectionID` and the `ServerConfig` field docs describe each scheme; the doc of `ServerConfig.Parity` now says what the `rtu` server does: no parity by default (the doc said even; `ParityNone` is the zero value, and the behaviour is unchanged).

### Breaking

Behaviour changes of the `rtu://` server (relative to v1.34.x) in a minor, under the otfabric/engineering API design standard (behaviour that contradicts the specification or the library's documentation is corrected in a minor, with an option that restores the old behaviour where that is safe). Exported API is unchanged apart from the additions above.

- **`PDUTap` is called on `rtu`.** The `ServerPDUTap` doc said it receives "every request a server dispatches"; up to v1.34.x an `rtu` server called it for none. Now it is called for each, a broadcast with a nil `Response`. Restore: a tap skips the exchanges whose `ClientAddr` is the device path (`ServerConfig.URL` without its scheme).
- **A `ConnectionID` per `Start` on `rtu`.** The `ConnectionID` doc says a serial link has one and that 0 means no connection; up to v1.34.x the requests of an `rtu` server carried 0. They now carry one identifier per `Start`. Restore: none needed; code that took 0 for "the serial line" compares `ClientAddr` instead.
- **2 stop bits without parity on `rtu`.** MODBUS over Serial Line V1.02 section 2.5.1 requires 2 stop bits when no parity is used, as the client and the `ascii` server default to; up to v1.34.x an `rtu` server with `StopBits` 0 left the port's default, 1 (8N1). It now opens 8N2 without parity and 8x1 with it. Restore: `StopBits: 1`.
- **Reserved and vendor Diagnostics sub-functions end at the line's silence on `rtu`.** Their data is not two bytes by the specification (section 6.8.1); up to v1.34.x such a request was read as 8 bytes, which cut a longer one short (CRC mismatch, dropped). A two-byte request is read the same. No option: a frame longer than 8 bytes was never served.
- **`ProtocolViolation.Closed` is false on `rtu`.** A PDU whose length disagrees with its function code was reported with `Closed` true although a serial line closes nothing. Restore: none needed.

**Consumer assessment.** The otfabric modules that require go-modbus (go-modbus-identity, go-modbus-trace, go-sunspec, modbus-gateway, modbus-interop, modbus-simulator, modbusctl, sunspec-explorer, sunspec-interop, sunspecctl) were searched in their local checkouts on 2026-12-12 for `NewServer`, `ServerConfig` and `rtu://`. Every server they start is `tcp://`; none starts an `rtu://` server. go-sunspec's `Server.Serve` passes an application's `ServerConfig` through, so an application that serves SunSpec over `rtu://` sees the changes above. No consumer needs a change.

### Fixed

- A `Stop` or `Shutdown` called from a callback of an `rtu://` server (its handler, `ServerMetrics`, the `Logger`) waited for `StopTimeout` and returned an error matching `context.DeadlineExceeded`, because the serial line's goroutine was counted twice. It now returns at once, as on `tcp`.

### Tests

- `e2e_server_transports_test.go`: every client function over `udp`, `rtuovertcp`, `rtuoverudp` and `asciiovertcp` on loopback and over `rtu` and `ascii` on an in-memory serial line, with the request identity, `PDUTap`, `ServerMetrics` and broadcasts on each.
- `server_transports_test.go`: configuration refused per scheme and field group, and defaults (`rtu` stop bits included); malformed, oversized and short datagrams, and oversized reads that fail as on Windows; bad CRC and LRC per framing; pipelined requests with Return Query Data and a vendor Diagnostics sub-function; a malformed PDU on `asciiovertcp` that keeps the connection; the bounded datagram queue; callbacks that exit or panic, and datagram workers replaced after every one exited; `Stop` from a handler on each new scheme; concurrent `Stop` calls, the port released by `Stop`, and goroutine leaks; socket faults; `FirstRequestTimeout`, idle `Timeout` and `FrameTimeout` on `rtuovertcp` and `asciiovertcp`.
- `server_units_test.go`: `UnitIDSet`; the frames of another slave (its answer, a request with a function the handler lacks) unanswered on `rtu`, `ascii`, `rtuovertcp`, `asciiovertcp` and `rtuoverudp` with `UnitIDs`, and answered on `rtu` without it.
- `internal/transport/server_readers_test.go`: the readers of each framing. New fuzz targets `FuzzHostileRTUStreamRequest`, `FuzzHostileASCIIRequest` and `FuzzHostileDatagramRequest`, with seed corpora, in `make fuzz`.

---

## v1.34.1

**Date:** 2026-12-12
**Previous release:** v1.34.0

Patch release of the `modbus-cli` binaries: the nested module `cmd/modbus-cli` is built on go-modbus v1.34.0. The library is unchanged. The binaries of v1.34.0 and earlier were built on go-modbus v1.24.0, because the nested module requires a published go-modbus.

### Changed

- `modbus-cli` is built on go-modbus v1.34.0 (was v1.24.0) (RELEASE.md, v1.25.0..v1.34.0). The CLI is a client that sets only the URL, the serial line settings and `Timeout`, with no `RetryPolicy`, `Dialer`, TLS hooks or server, so of the behaviour changes in these releases one reaches it: a `--timeout` above 10 minutes (`MaxTimeout`, since v1.32.0) is refused with exit code 2 (usage) and the message `Timeout: must not exceed MaxTimeout (10m0s)`, where it used to be accepted.

### Tests

- `cmd/modbus-cli` `TestCLI_ArgumentErrors/timeout_above_cap`: `--timeout 11m` exits 2. Built on go-modbus v1.24.0 it fails: the CLI tried to connect and exited 4.

---

## v1.34.0

**Date:** 2026-12-12
**Previous release:** v1.33.2

Minor release: an `rtu://` server (one slave on a serial line), the serial line's flow control and RS-485 mode for the serial transports, and `Client.SerialPort` (#110, #111, #112); and the adoption of otfabric/engineering policy 1.11 and its review rule OBS-R03: the security reports the library delivers through a queue of its own have capacity that log entries and ordinary observations cannot take, and their losses are counted apart. Nothing changes on the wire of the client. The behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

### Added

- `Config.SerialFlowControl` and `Config.SerialRS485` (and the same fields of `TransportConfig`): go-serial's `Config.FlowControl` and `Config.RS485` for the port of `rtu` and `ascii`. `New` refuses a flow control go-serial does not name, RTS/CTS on an RS-485 line and an RTS delay out of go-serial's range with a `*ConfigurationError`. See API.md "Serial line".
- An `rtu://` server (`NewServer` with `URL: "rtu:///dev/ttyUSB0"`): one slave on a serial line, with the new `ServerConfig` fields `Speed`, `DataBits`, `Parity`, `StopBits`, `SerialFlowControl`, `SerialRS485` and `SerialVerifySettings`. It reads requests by their frame's length, drops frames with a bad CRC, and answers no broadcast (unit id 0); a handler returns `ErrNoResponse` for a unit it does not serve. A Diagnostics Return Query Data request (FC08, sub-function 00 00) carries any N x 2 bytes and ends at the line's silence (Modbus Application Protocol V1.1b3 section 6.8.1). What the port received before `Start` is discarded in `Start`, so a request sent once `Start` returned is served. A callback that calls `runtime.Goexit` leaves its request unanswered (`ServerMetrics.OnError` sees `ErrCallbackExited`) and the server goes on serving the line. See API.md.
- `Client.SerialPort`: the go-serial port of an `rtu` or `ascii` client while it is open, to read its modem lines or its receiver's state when a request failed.
- `Server.SecurityEventsDropped`: the reports of the accept loop (`ConnectionMetrics.OnConnectionRejected` and `ServerConnectionMetrics` for a refusal, `AcceptErrorMetrics`) dropped because 64 were waiting, or left when a `Shutdown` gave up. `EventsDropped` includes them.
- `ClientInfo.SecurityEventsDropped`: the `ClientConnectionMetrics` events dropped because 256 were waiting, and the `TLSHandshakeMetrics` and `ResponseAnomalyMetrics` reports a request dropped beyond 64. `EventsDropped` includes them.
- [OBSERVABILITY.md](OBSERVABILITY.md#security-event-capacity-since-v1340), "Security-event capacity": admission, saturation, delivery and shutdown of each delivery mechanism of the library that carries security facts. [TESTING.md](TESTING.md) lists the tests per requirement.

### Changed

- The repository follows otfabric/engineering policy 1.11 (was 1.10): `.otfabric/policy.yaml`, AGENTS.md, and the docs check of `docs.yml` at engineering v1.11.2.
- Server: the reports of the accept loop and its log entries are delivered by two goroutines of the run, each in order with a queue of 64. The reports never wait for the `Logger`: a report callback that does not return normally is logged through the log entries' queue. The drop of reports and the drop of log entries are logged in separate lines. When the run stops while `OnConnectionRejected` runs, the `ServerConnectionMetrics` report of the same refusal, which is not made, is counted in `SecurityEventsDropped` (up to v1.33.x not counted).
- Client: the goroutine that delivers `ClientConnectionMetrics` events calls no `Logger`. The count of the events it dropped, and the failure of a `ClientConnectionMetrics` that does not return normally, are logged on the client's failure lane; a failure beyond the 16 that lane keeps is counted in `EventsDropped` and logged as "N more calls of ClientConnectionMetrics did not return normally". `Close` waits for the connection events first and only then for the failure lane, so the failure of an observer that runs while `Close` waits is logged within `Close`'s bound, or counted in `AbandonedDeliveries`.
- Client: a request keeps at most 64 `TLSHandshakeMetrics` and `ResponseAnomalyMetrics` reports apart from its 256 log entries and ordinary observations, in the order they were made. The security reports it drops are counted when they are dropped and logged after the delivery. A TLS handshake report of a re-dial whose `Dialer` or handshake ends its goroutine (`runtime.Goexit`) is counted as dropped (up to v1.33.x lost without a count).

### Breaking

Behaviour changes in a minor, as remediation of a resource-bounding defect under ADR-0021 of otfabric/engineering (OBS-R03, ADR-0022): ordinary traffic could take the capacity of security reports. Exported API is unchanged apart from the two additions. No option restores the previous behaviour: it would bring back a shared admission path for security reports, which ADR-0022 forbids. See [docs/upgrading.md](docs/upgrading.md).

- **Accept loop: a warning no longer precedes its report.** Before: one goroutine wrote each refusal's or failed `Accept`'s warning and then made its report, so a `Logger` that blocked held every later report, and metrics that blocked held every later warning; 64 events shared one queue and one drop count. Now: the reports and the warnings are delivered by two goroutines in no fixed order between them, each with 64 places; a dropped report is counted in `SecurityEventsDropped` and in `EventsDropped`, a dropped warning in `EventsDropped` only, and a refusal whose report and warning are both dropped counts twice in `EventsDropped`. The line "N events of the accept loop (refused connections, failed accepts) were neither logged nor reported while the application was busy" is replaced by "N log entries of the accept loop … were not written: the Logger had 64 waiting" and "N reports of the accept loop … were not made: the application's metrics had 64 waiting". A `Stop` or `Shutdown` called from one of these callbacks waits for the other goroutine within `StopTimeout`, and `AbandonedCallbacks` counts each goroutine it gives up on. Who notices: code that joins a refusal's warning to its report by order, alerting that matches the old line, and a `Stop` from a refusal's report or warning while the other callback blocks (it returns at `StopTimeout` instead of at once).
- **Client: the connection events' goroutine does not log.** Before: the line counting dropped connection events was written by the goroutine that delivers `ClientConnectionMetrics`, and so was the failure of a `ClientConnectionMetrics` that did not return normally: a `Logger` that blocked there held every later connection event. Now: both are logged on the client's failure lane, possibly after events that came later. Who notices: nobody whose `Logger` returns at once.
- **Client: a request's security reports have their own 64 places.** Before: a request's log entries, ordinary observations and security reports shared 256 places between two deliveries. Now: 256 for the first two and 64, apart, for `TLSHandshakeMetrics` and `ResponseAnomalyMetrics`. A TCP attempt makes at most 21 and 10 of them, whatever the peer sends (the frames an attempt skips are capped at 10), so neither bound is reached in normal operation. Who notices: nobody, short of a change to that cap.

**Consumer assessment.** The otfabric modules that require go-modbus (go-modbus-identity, go-modbus-trace, go-sunspec, modbus-gateway, modbus-interop `own/go-modbus`, modbus-simulator, modbusctl, sunspec-explorer, sunspec-interop `own/go-sunspec`, sunspecctl) were searched in their local checkouts on 2026-12-12 for `EventsDropped`, `ConnectionMetrics`, `OnConnectionRejected`, `OnAcceptError`, `OnServerConnection`, `OnClientConnection`, `OnTLSHandshake` and `OnResponseAnomaly`. None uses them: the matches in go-sunspec are its own `ServerEventsDropped` and `WriteEventsDropped` events. None depends on the order of a refusal's warning and report or on the log lines replaced. No consumer needs a change.

**Migration examples.**

```go
// Lost security reports, apart from lost log entries.
if n := srv.SecurityEventsDropped(); n > 0 {
	log.Printf("%d refusals or accept failures not reported (%d events lost in all)", n, srv.EventsDropped())
}
if info := client.Info(); info.SecurityEventsDropped > 0 {
	log.Printf("%d connection events or TLS and anomaly reports not made", info.SecurityEventsDropped)
}

// A refusal's report and its warning arrive in no fixed order: join them by
// address and reason, or use the ServerConnectionEvent, which carries the
// ConnectionID.
func (m *metrics) OnServerConnection(ev modbus.ServerConnectionEvent) {
	if ev.Kind == modbus.ServerConnectionRejected {
		m.refused(ev.ConnectionID, ev.RemoteAddr, ev.RejectReason)
	}
}
```

### Tests

- The `rtu://` server on an in-memory serial line: requests of each length rule, broadcasts, bad CRCs, Read FIFO Queue, a request sent right after `Start`, and a handler that calls `runtime.Goexit`. `FuzzHostileRTURequest` feeds a line's bytes to the server's request reader (in `make fuzz`).
- The serial line settings: `New` refuses each invalid flow control and RS-485 setting, and `NewServer` an RS-485 line with RTS/CTS, TLS and a `ConnectionAuthorizer` on a serial line; `Client.SerialPort` before `Open`, while open and after `Close`.

The first three tests below fail at v1.33.2 by their logic; they were run against v1.33.2 with inert stubs for the new identifiers (`SecurityEventsDropped` returning 0, the client test reading `EventsDropped`).

- `server_seccapacity_test.go`: `TestServerOBSR03_BlockedLoggerDoesNotHoldReports` (at v1.33.2, 0 of 200 refusals reported while the `Logger` blocks), `TestServerOBSR03_BlockedReportsDoNotHoldLogger` (1 of 200 refusals logged while the metrics block); `TestServerOBSR03_SecurityFloodBounded`, `_ReportFailureLoggedOffTheReportLane`, `_ShutdownCountsLeftoversApart`, `_StopFromReportWhileLoggerBlocks`.
- `client_seccapacity_test.go`: `TestClientOBSR03_LoggerDoesNotHoldConnectionEvents` (at v1.33.2, no connection event delivered after the `Logger` blocked on the drop line); `TestClientOBSR03_ObserverFailureLoggedOffTheLane`, `TestClientInfo_SecurityEventsDropped`; `TestClientOBSR03_CloseWaitsForTheObserverFailure` (an observer that panics on the close `Close` reports, with a `Logger` that blocks on its failure: `AbandonedDeliveries` is 1; 0 when `Close` takes the failure lane's mark before the connection lane has delivered).
- `internal/deferred`: `TestSecurityCapacity`, `TestAppendSecurity`, `TestFlushThatDoesNotReturnSecurity`; `internal/session`: `TestEngine_RedialThatExits` (the TLS report of a re-dial that exited is counted); `internal/transport`: `TestTCPAttemptRecordsBoundedVolume` (a guard: one TCP attempt records at most 21 ordinary and 10 security observations, whatever the peer sends).
- Updated for the new behaviour: `TestServerAcceptLog_EntriesBoundedAndCounted` (the new drop line, no security loss), `TestServerAdmission_RejectionReportsBoundedAndCounted`, `_ShutdownWhileRejectionObserverWaits` (the `Rejected` not made after the stop is counted), `_EventAfterDeliveryEnded` (the counts apart), `_StopFromRefusalWarning` (the report is made: it no longer follows the warning), `TestServerEventsDropped`, `TestServerMaxClientsPerHost_Churn` (reads `SecurityEventsDropped`).

---

## v1.33.2

**Date:** 2026-12-12
**Previous release:** v1.33.1

No library code changes.

### Changed

- `modbus-cli` is built on go-serial v0.7.0 (was v0.5.0) (go-serial RELEASE.md, v0.6.0 and v0.7.0). This reaches the serial Modbus transports (RTU, ASCII), through go-modbus. Both go-serial releases are additive and go-modbus opens the port with go-serial's defaults (no flow control), so a serial link behaves as before. On Linux, opening the port also reads the driver's error counters once (`TIOCGICOUNT`), ignoring a port that keeps none.

---

## v1.33.1

**Date:** 2026-12-12
**Previous release:** v1.33.0

No library code changes.

### Changed

- Built on go-serial v0.7.0 (was v0.5.0) (go-serial RELEASE.md, v0.6.0 and v0.7.0). This reaches the serial transports (RTU, ASCII, RTU over a serial line). Both go-serial releases are additive: a port opened with go-serial's defaults behaves as before. A serial port now also implements go-serial's `ModemLines` (DTR, RTS, CTS, DSR, RI, DCD) and `LineErrorCounter` (framing and parity errors, overruns, breaks), and go-serial's `Config.FlowControl` exists; go-modbus does not set or expose them in this release. On Linux, `Open` of a serial port also reads the driver's error counters once (`TIOCGICOUNT`), ignoring a port that keeps none.

---

## v1.33.0

**Date:** 2026-12-05
**Previous release:** v1.32.0

Minor release with the findings of the independent review of v1.32.0: the limit of concurrent `RetryPolicy.ShouldRetry` calls holds when requests fail at the same time, a `Config.Dialer` connection stops counting against the client's connections as soon as its `Close` returns, `Config.DialTimeout` and `ServerConfig.TLSHandshakeTimeout` are capped, and a server TLS handshake that runs past its timeout is counted. Nothing changes on the wire. The behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

### Added

- `Server.TLSHandshakesPastDeadline` and `TLSHandshakesPastDeadlineTotal`: the TLS handshakes still running more than `TLSHandshakeTimeout` plus 100 ms after they began, which only the application's code (a verification callback of `ConfigureTLS`, the key of `TLSServerCert`) can keep running.
- `Server.AbandonedCloses` and `ClientInfo.AbandonedCloses`: the closes a `Shutdown` gave up on, and the `Close` calls that returned with the connections still closing. Counted since v1.31.0, exposed now.

### Changed

- `MaxTimeout` (10 min) is also the largest `Config.DialTimeout` and `ServerConfig.TLSHandshakeTimeout`.
- `DecisionStats.Abandoned` never reads below zero while a call returns at its bound.

### Fixed

- At most MaxConns+1 calls of an application's `ShouldRetry` run at once, as `Config.RetryDecisionTimeout` documents. Requests that failed at the same time could each start a call, because the limit counted only the calls already abandoned; it now counts every call that runs.
- A `Config.Dialer` connection no longer counts against the client's MaxConns+1 connections once its `Close` has returned. Before, it counted until its idle goroutines had ended, and a dial made at that moment could fail with `ErrRequestTimedOut` ("0 Config.Dialer connections were abandoned").

### Breaking

Behaviour changes in a minor, as fixes of findings of the independent review of v1.32.0. No option restores the previous behaviour. See [docs/upgrading.md](docs/upgrading.md).

- **Caps on `DialTimeout` and `TLSHandshakeTimeout`.** Before: any positive value. Now: above `MaxTimeout` (10 min) is a configuration error from `New`, `NewServer` and the `Validate` functions. Who notices: an application that gives a dial or a TLS handshake more than 10 minutes, or passes a user's value through unchecked.
- **`ShouldRetry` concurrency.** Before: requests that failed at the same time could each call the application's `ShouldRetry`. Now: while MaxConns+1 calls of it run (2 for a single connection), a further request is not retried and fails closed with `ErrDecisionTimedOut`, counted in `RetryDecisions.NotCalled`. Who notices: a client with a `ShouldRetry` that takes time and many concurrent failing requests.

**Consumer assessment.** The otfabric modules that require go-modbus (go-modbus-identity and `cmd/modbusid`, go-modbus-trace, go-sunspec, modbus-gateway, modbus-interop `own/go-modbus`, modbus-simulator, modbusctl, sunspec-explorer, sunspec-interop `own/go-sunspec`, sunspecctl) set no `RetryPolicy` of the application, and none sets `TLSHandshakeTimeout`. Their `DialTimeout` values are fixed or bounded below 10 minutes (modbusctl at most 65.5 s, sunspecctl 5 s, sunspec-explorer at most 60 s), except the modbus-interop `own/go-modbus` adapter, whose `--connect-timeout-ms` (like its `--timeout-ms`, capped since v1.32.0) accepts up to one hour: a value above 10 minutes now fails there as `connect-failed`; the harness passes at most 5 s. Searched in each at its default branch on 2026-12-05. No consumer needs a change.

### Tests

Each test below fails at v1.32.0 by its logic, unless it says it is a guard; they were run against v1.32.0 with inert stubs for the new identifiers, and the output is kept with the PR.

- `bounds133_test.go`: `TestClientC1_RetryDecisionLimitUnderConcurrency` (8 requests failing at once on a single connection: at most 2 `ShouldRetry` calls, the others not called; at v1.32.0, 3 to 8 calls in 20 runs); `TestBudgets_DialAndHandshakeCapped`; `TestDialerConn_CloseLeavesLiveConns`; `TestServerC1_TLSVerifyPastTheHandshakeDeadline`, with the guard `TestServerTLSHandshakeInTimeNotCounted`; `TestDecisionError_AtTheLimit` (new error text, no port).
- The tests that read the two close counters read `ClientInfo.AbandonedCloses` and `Server.AbandonedCloses`; the `Open` context tests (`client_opencontext_test.go`) use `DialTimeout` `MaxTimeout` (was 1 h).
- The new concurrency tests were run 50 times at `-cpu 2` and `-cpu 4`, with and without `-race`.
- [TESTING.md](TESTING.md#callback-isolation-matrix-c1c12) lists them in rows C1 and C5.

---

## v1.32.0

**Date:** 2026-12-05
**Previous release:** v1.31.0

Minor release that closes the blocking findings of the independent review of v1.31.0 against otfabric/engineering policy 1.10 (CONC-R01, CONC-R02): the library no longer identifies goroutines, every gauge of abandoned work has a cumulative total, the client's delivery lanes belong to the client and are accounted for at `Close`, drops are counted when they happen, the server's TLS reader runs no application code, the decision hooks run with a bound of the library's and fail closed, and an attempt whose outcome is unknown is never retried. Nothing changes on the wire. The behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **No goroutine identity.** `internal/goid`, which parsed goroutine IDs out of `runtime.Stack`, is removed. The server recognises a `Stop` or `Shutdown` made from a callback, and the client a `Close` made from one, by the entry PC of the library's own frame on the caller's stack (`internal/appframe`), never by goroutine ID; what it cannot tell apart is waited for within the library's bound and counted.
- **Decision hooks.** `ServerConfig.AllowClient`, `Authorizer` and `ConnectionAuthorizer`, and the `ShouldRetry` of an application's `RetryPolicy`, run on a goroutine of the library's that the caller waits for at most a bound (default `DefaultDecisionTimeout`, 5 s; at most `MaxDecisionTimeout`, 1 min). A hook that does not return in time, panics, exits or cannot be called fails closed, and is counted.
- **Accounting.** Totals beside every gauge (`AbandonedConnsTotal`, `AbandonedDialsTotal`, `AbandonedCallbacksTotal`, `AbandonedDeliveriesTotal`); `Close` counts the delivery lanes it leaves running; `EventsDropped` counts a drop when it happens, the failure log's included; a request `Close` counted as abandoned fails, whatever its own outcome.
- **Finite budgets.** `Config.Timeout` and `ServerConfig.StopTimeout` are capped at 10 min, and an `ExponentialBackoff` whose `MaxAttempts` is zero retries three times, not without limit.
- The repository's policy pin is not moved by this release.

### Added

- `DefaultDecisionTimeout`, `MaxDecisionTimeout`, `ErrDecisionTimedOut`, `DecisionStats`, `ServerDecisionStats` and `Server.DecisionStats`: the bound of the decision hooks, its error, and the counts of their calls (running, abandoned, abandoned in total, late, not called).
- `ServerConfig.AllowClientTimeout`, `AuthorizerTimeout` and `ConnectionAuthorizerTimeout`; `Config.RetryDecisionTimeout`; `ClientInfo.RetryDecisions`.
- `Server.AbandonedCallbacksTotal`; `ClientInfo.AbandonedConnsTotal`, `AbandonedDials`, `AbandonedDialsTotal`, `AbandonedDeliveries` and `AbandonedDeliveriesTotal`.
- `MaxTimeout`, `MaxStopTimeout` (10 min each) and `DefaultMaxAttempts` (3).

### Changed

- Server: `Stop` and `Shutdown` called from a callback of the library wait until at most one share of the server's goroutines runs (the caller's, when the callback is this server's), within `StopTimeout`, then leave it running, counted in `AbandonedCallbacks` until it returns and in `AbandonedCallbacksTotal`. Up to v1.31.0 the server excluded the caller's goroutines by goroutine ID.
- Client: a request made from a re-dial's `Config.Dialer`, or from a `Dialer` connection's method, with a context of its own (not the dial's) waits for the turn within that context; the request it runs in ends at its own bound and gives the turn up. A request made with the dial's context still fails at once with `ErrReentrantRequest`.
- Client: `ClientConnectionMetrics` is called on one lane of the client's, across `Open` and `Close`, one call at a time. `Close` reports its closes, then waits for the three lanes (connection events, failure log, `ClientSessionCache.Put`) within its bound, and counts a lane still in the application's code in `ClientInfo.AbandonedDeliveries` until it is idle, and in `AbandonedDeliveriesTotal`. A `Close` called from a callback does not wait for them and counts the ones not done.
- Client: `ClientInfo.EventsDropped` counts each drop when it happens (up to v1.31.0 the lanes added theirs once the callback that held them returned), and counts the failures of `Dialer` connection methods the failure log dropped (up to v1.31.0 only logged).
- Server: a connection refused while a decision hook it stopped waiting for still runs is closed at once; its slot and its share of the server's cycle are kept until the call returns, and its context ends then.

### Fixed

- A request that `Close` counted in `AbandonedRequests` could still return its own success when its response arrived before the connection was closed, leaving the count one too high. It now fails with `ErrClientNotOpen`.

### Breaking

Behaviour changes in a minor, as fixes of findings of the independent review of v1.31.0 (ADR-0021 of otfabric/engineering): a decision hook could hold its connection or request without a bound of the library's, an unknown outcome could be retried and hidden, the library recognised goroutines by ID, `MaxAttempts` 0 retried without limit, and finite budgets had no cap. No option restores the previous behaviour. See [docs/upgrading.md](docs/upgrading.md).

- **Decision hooks are bounded and fail closed.** Before: `AllowClient`, `Authorizer`, `ConnectionAuthorizer` and an application's `ShouldRetry` ran on the connection's or the request's goroutine, which waited for them without a bound of the library's. Now: each call runs on a goroutine of the library's and is waited for at most its timeout (default 5 s): the connection is refused, the request answered with Server Device Failure, or the request not retried, with an error matching `ErrDecisionTimedOut`; the call goes on, its late decision is discarded and counted. Who notices: a hook that consults something slower than 5 s (raise its timeout, at most 1 min), and code that relied on a slow `ShouldRetry` to pace retries.
- **`ErrOutcomeUnknown` is never retried.** Before: `NewExponentialBackoff` with `RetryOnTimeout` retried an attempt abandoned mid-write, and the request could return nil while the abandoned write landed later. Now: the request returns that error, whatever the policy; an application's `ShouldRetry` is not asked. Who notices: clients with `RetryOnTimeout` and a `Config.Dialer` whose connections ignore their deadlines.
- **`MaxAttempts` 0 is 3 retries.** Before: `ExponentialBackoff(base, max, 0)` and `NewExponentialBackoff` with `MaxAttempts` 0 (or negative) retried without limit. Now: they retry `DefaultMaxAttempts` (3) times. Who notices: code that relied on endless retries bounded only by its context; pass a large `MaxAttempts` explicitly.
- **Caps on finite budgets.** Before: `Config.Timeout` and `ServerConfig.StopTimeout` took any positive value. Now: above 10 min (`MaxTimeout`, `MaxStopTimeout`) is a configuration error, as is a decision timeout above 1 min or negative. Who notices: an application that passes a user's timeout through unchecked (sunspecctl `--timeout` above 10 min).
- **Server `ConfigureTLS` may not set `Rand`.** Before: the server took it, and crypto/tls read it on the connection's reader for an alert it sent from `Read` with a TLS 1.2 CBC suite, where a `Rand` that blocked held the reader. Now: `NewServer` returns a configuration error; crypto/rand is used. Who notices: a server whose `ConfigureTLS` sets `Rand` (the client has refused it since v1.31.0).
- **No goroutine identity.** Before: a request made on the goroutine of a re-dial or of a `Dialer` connection's method failed at once with `ErrReentrantRequest`, whatever its context; a `Stop` from a handler waited for every goroutine of the server but the caller's. Now: such a request with another context waits within its context, and gets its answer (served, or the error of the dial it runs in) once the request it runs in has ended at its bound; a `Stop` or `Shutdown` from a callback counts the share it leaves running, the caller's included, and one made from a callback of another server or client does not wait for that server's last share. Who notices: tests that expected `ErrReentrantRequest` from a `Dialer` with a context of its own, and code that reads `AbandonedCallbacks` right after a `Stop` from a handler (it counts the calling handler until it returns).
- **`Close` waits for the client's lanes.** Before: `Close` never waited for `ClientConnectionMetrics`, the failure log or `ClientSessionCache.Put`. Now: it waits for what they have queued within its bound (twice `Config.Timeout` from its start, as before), and counts what still runs. Who notices: an observer or `Logger` that blocks during `Close`: `Close` takes up to its bound instead of returning at once.
- **An abandoned request fails.** Before: a request counted in `AbandonedRequests` could still succeed. Now: it fails with `ErrClientNotOpen`. Who notices: nobody who does not race a response against `Close`'s drain bound.

**Consumer assessment.** Every otfabric module that requires go-modbus was read at its default branch on 2026-12-05 and built, vetted and tested against this release through a local `replace` (not committed): go-modbus-identity (and `cmd/modbusid`), go-modbus-trace, go-sunspec, modbus-gateway, modbus-interop `own/go-modbus`, modbus-simulator, modbusctl, sunspec-explorer, sunspec-interop `own/go-sunspec` and sunspecctl, all at v1.31.0. None sets a `RetryPolicy`, `ExponentialBackoff` or `MaxAttempts` of go-modbus (modbus-gateway's `RetryPolicy` is its own API type), none sets `AllowClient`, `Authorizer`, `ConnectionAuthorizer` or a server `ConfigureTLS` (go-sunspec's `Serve` passes the caller's `ServerConfig` through and documents the hooks; their bound now applies to its callers), none implements `ClientConnectionMetrics`, none reads `AbandonedCallbacks`, and none makes a request from a `Dialer` or calls `Stop` from a callback. Timeouts: modbus-gateway 5 s, modbusctl at most 65.5 s (a `uint16` of milliseconds), sunspec-explorer at most 60 s (validated); sunspecctl's `--timeout` flag (default 10 s) is not bounded, so a value above 10 min now fails with a configuration error. No consumer needs a change; none is moved to v1.32.0 by this release.

**Migration examples.**

```go
// A hook that needs longer than 5 s: give it its own bound (at most 1 min),
// and read what was abandoned.
srv, err := modbus.NewServer(&modbus.ServerConfig{
	URL:               url,
	Authorizer:        authz,
	AuthorizerTimeout: 20 * time.Second,
}, h)
st := srv.DecisionStats().Authorizer
log.Printf("authorizer: %d running, %d abandoned (%d in total), %d late", st.Running, st.Abandoned, st.AbandonedTotal, st.Late)

// Endless retries are no longer the zero value: say how many.
policy := modbus.NewExponentialBackoff(modbus.ExponentialBackoffConfig{MaxAttempts: 10, RetryOnTimeout: true})

// An unknown outcome comes back to the caller, also with RetryOnTimeout.
if err := client.WriteRegister(ctx, unit, addr, v); errors.Is(err, modbus.ErrOutcomeUnknown) {
	// Read back before deciding; do not resend blindly.
}
```

### Tests

Each test below fails at v1.31.0 by its logic, unless it says it is a guard. They were run against v1.31.0 with inert stubs for the new identifiers (zero counts, the new constants); the output is kept with the PR. `TestDecisionTimeouts_Validated` sets the new options and has no port.

- `bounds132_test.go`, under `testing/synctest` unless noted: `TestNoGoroutineIdentity` (no `internal/goid`, no `runtime.Stack`, `runtime.Callers` only in `internal/appframe`); `TestServerC4_StopOnAGoroutineTheHandlerWaitsFor` (the fallback when the caller is not recognised: `StopTimeout`, counted; a guard except for the total); `TestServerC4_StopOfAnotherServerFromACallback` (no wait for the other server's last share, counted); `TestAbandonedGaugesHaveTotals` (connections, dials, callbacks); `TestClientC6_ConnObserverLaneAcrossOpenAndClose` (one call at a time over three cycles, no goroutine per cycle, counted at `Close`); `TestClientC11_CloseCountsTheFailureLog`; `TestClientC4_CloseOfAnotherClientFromACallback`; `TestClientC8_DropsCountedWhileTheCallbackBlocks` (connection events and the failure log); `TestServerConfigureTLS_RandRefused`; `TestServerC1_DecisionHooksBoundedByTheLibrary` (`AllowClient`, `Authorizer`, `ConnectionAuthorizer`: refused at the bound, slot kept, running, abandoned, late and not-called counts); `TestClientC1_RetryDecisionBoundedByTheLibrary`; `TestClientC7_UnknownOutcomeIsNotRetried` (`WriteRegister(1)` then `WriteRegister(2)` with the first outcome unknown: not both nil); `TestIsRetryable_UnknownOutcome`; `TestExponentialBackoff_ZeroMaxAttemptsIsFinite`; `TestBudgets_Capped`; `TestDecisionTimeouts_Validated` (new options, no port).
- `internal/session`: `TestEngine_DrainCountIsExact`; `internal/appframe`: `TestInside` and `TestCallNotInlined` (the trampoline is `//go:noinline`, checked in the source and with `-gcflags=all=-l`).
- Guards of the new code paths, without a port: `TestDecisionHook_NotCalledAtTheLimit`, `TestDecisionHook_ReturnsAsTheBoundPasses`, `TestConnDecisions_PendingPerHook`, `TestGuardedRetry_ShouldRetry`, `TestClientC1_RetryDecisionExits` (a `ShouldRetry` that calls `runtime.Goexit` fails closed with `ErrCallbackExited`) and `TestRunGroup_NegativeCountPanics`; in `internal/session`, `TestEngine_UnknownOutcomeIsNotRetried`, `TestEngine_DeciderFailsClosed`, `TestOutcomeUnknown`, `TestIsRetryable_OutcomeUnknown`, `TestBuiltin`, `TestReporterLane` and `TestGate_StopWaitingCountsTheLast`.
- Updated to the new contracts: `TestClientC2_RequestFromTransportCode` (was `…FailsAtOnce`), the `internal/session` reentrancy tests (`TestEngine_RequestFromTheRedial`, `TestEngine_AppTransport`, `TestEngine_AppTransportPoolFull`, `TestEngine_RequestFromAnAbandonedRedial`), `TestServerC4_StopBoundedWhileHandlerIgnoresTheStop` (the calling handler is counted until it returns), the back-off tests that relied on `MaxAttempts` 0, `TestRunGroup`, and the server tests that read a goroutine ID now do so in the test only (`testGoroutineID`).
- The new concurrency tests were run 50 times at `-cpu 2` and `-cpu 4`.
- [TESTING.md](TESTING.md#callback-isolation-matrix-c1c12) lists them in rows C1, C2, C4, C6, C7, C8 and C11.

---

## v1.31.0

**Date:** 2026-12-05
**Previous release:** v1.30.0

Minor release for otfabric/engineering policy 1.10 (CONC-R01, CONC-R02). The library now owns a bound wherever it waits for the application's code at a lifecycle edge, and no application code runs on a goroutine that holds the single connection's turn or a pool slot. `Client.Close` becomes an abort with a bounded graceful drain, `Server.Stop` and `Shutdown` are bounded by a new `ServerConfig.StopTimeout`, and a request abandoned while its write still ran reports that its outcome is unknown. Nothing changes on the wire. Three identifiers are added (`ErrOutcomeUnknown`, `ClientInfo.AbandonedRequests`, `ServerConfig.StopTimeout`); the behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md). Two statements of earlier release notes were wrong; they are corrected under "Corrections".

- **Server stop.** Up to v1.30.0 `Stop`, and a `Shutdown` whose context did not end, waited without a bound for a handler or another callback that ignored the stop, also when called from another handler. They now wait at most `ServerConfig.StopTimeout` (default 10 s), then abandon what still runs, count it in `AbandonedCallbacks` and return an error matching `context.DeadlineExceeded`.
- **Client close.** `Close` lets the requests in flight finish within `Config.Timeout`, then closes the connections under the ones still running, counts them in `ClientInfo.AbandonedRequests`, and gives the connections another `Config.Timeout` to close: it returns within twice `Config.Timeout`. Its reports to `ClientConnectionMetrics` and its `Logger` entries are made on goroutines of the library, so an observer or `Logger` that blocks no longer holds `Close`.
- **Client turn.** The error methods of a `Config.Dialer` connection's errors, a `ClientSessionCache`'s `Put` on `tcp+tls`, the delivery of `ClientConnectionMetrics` events and the pool's dials no longer run on the goroutine of a request that holds the turn or a slot. `New` refuses a `ConfigureTLS` result that would make crypto/tls run the application's code while a request reads or writes.
- **Uncertain outcome.** A request whose `Dialer` connection is abandoned while its `Write` still runs fails with an error matching `ErrOutcomeUnknown` and `ErrRequestTimedOut`: the write may still be delivered, after requests sent later.
- The repository's policy pin is not moved by this release.

### Added

- `ErrOutcomeUnknown`: matched, together with `ErrRequestTimedOut`, by the error of a request abandoned while the write of its frame to a `Config.Dialer` connection still ran. Whether the device received the request is unknown, and the abandoned write may complete after later requests.
- `ClientInfo.AbandonedRequests`: the requests still in flight when the drain of `Close` ended, whose connections `Close` closed under them, since `New`.
- `ServerConfig.StopTimeout`: the bound of `Stop` and `Shutdown` (default 10 s; negative is a configuration error).

### Changed

- `Client.Close`: requests waiting for the connection, a slot or a retry fail at once with `ErrClientNotOpen`, and no new attempt starts; the requests in flight are waited for at most `Config.Timeout`; a request that ends then returns its own outcome (a failure also matches `ErrClientNotOpen`); the ones still running are abandoned when the connections are closed, fail with `ErrClientNotOpen`, and are counted. The connections' closes keep their bound of `Config.Timeout`, which now starts when the drain ends.
- `Client.Close` reports the closes to `ClientConnectionMetrics`, and logs the failures of a `Dialer` connection's methods, on goroutines of the library: they can arrive after `Close` returned.
- `ClientConnectionMetrics` events are delivered on a goroutine of the client's, one at a time, in the order they happened; at most 256 wait, the others are dropped, counted in `ClientInfo.EventsDropped` and the loss logged. No request and no `Close` waits for the delivery.
- The `Error`, `Timeout`, `Is`, `As` and `Unwrap` methods of an error a `Dialer` connection returns are called on the connection's goroutine, within the bound of the method that returned it; the client matches the result against its own sentinels there, and `errors.Is` and `errors.As` reach the application's error once the request has let the connection go. One that panics fails its request with an error saying so; one that calls `runtime.Goexit` fails it with `ErrCallbackExited`.
- `Open`, the pre-warm of `MinConns` connections and a dial of the pool run the dial on a goroutine of its own and wait for it at most `Config.DialTimeout`: the error then matches `ErrRequestTimedOut`, `os.ErrDeadlineExceeded` and `context.DeadlineExceeded` and is a `net.Error` whose `Timeout` is true. The dial goes on; a connection it returns later is closed. A pool request that stops waiting gives its slot back at once, and a waiting request no longer waits on such a dial.
- A request waiting for the single connection's re-dial, or for a pool dial, stops waiting once `Close` begins.
- The `MaxConns`+1 bound on abandoned `Config.Dialer` connections counts the connections in use and being dialled with the abandoned ones, so it holds for a pool.
- `tcp+tls`: `New` returns a configuration error when the `ConfigureTLS` result sets `Renegotiation` other than `tls.RenegotiateNever`, sets `Rand`, or sets `Time` together with a `ClientSessionCache` (whose tickets are not disabled). A `ClientSessionCache` is kept, but its `Put` runs on a goroutine of the client's, in order; a ticket that arrives while 16 wait is dropped and counted in `ClientInfo.EventsDropped`; a `Put` that does not return normally is logged.
- `Server.Stop` and `Server.Shutdown` wait at most `ServerConfig.StopTimeout`, whatever the context, also when called from a callback.
- The client returns `ErrCallbackExited` also for a `Config.Dialer` that calls `runtime.Goexit` during a re-dial, `Open` or a dial of the pool, and for an error method of a `Dialer` connection's error that calls it.

### Fixed

- A `Config.Dialer` that called `runtime.Goexit` during the single connection's re-dial left that re-dial running for good: every later request that needed a connection waited for it until its context ended. The re-dial now ends with `ErrCallbackExited`, and the next request dials again.
- An error method of a `Dialer` connection's error that panicked reached the caller of the request as a panic. It now fails the request with an error saying the method did not return normally.
- With a pool, up to 2×`MaxConns` `Dialer` connections could be kept abandoned, not the `MaxConns`+1 v1.30.0 stated.

### Breaking

Behaviour changes in a minor, as the fix of a demonstrated defect (ADR-0021 of otfabric/engineering): `Stop` and `Close` could wait without a bound of the library for the application's code, application code still ran while a request held the turn or a slot, and a request abandoned mid-write was reported as a plain timeout. There is no option that restores the previous behaviour: `StopTimeout` takes any value but none that removes the bound. See [docs/upgrading.md](docs/upgrading.md).

- Client: `Close` with requests in flight now waits for them up to `Config.Timeout` before closing their connections (up to twice `Config.Timeout` in all), and those requests can return their own outcome instead of `ErrClientNotOpen`. Up to v1.30.0 they failed at once.
- Client: `ClientConnectionMetrics` events, and the closes of `Close`, are reported on a goroutine of the library, possibly after the request or `Close` that caused them returned; beyond 256 waiting they are dropped and counted.
- Client: `New` refuses a `ConfigureTLS` result with `Renegotiation`, `Rand`, or `Time` with a `ClientSessionCache`; a `ClientSessionCache`'s `Put` runs on another goroutine and can drop tickets.
- Client: `Open`, the `MinConns` pre-warm and pool dials return at `DialTimeout` when the `Dialer` does not honour its context; up to v1.30.0 they waited for it. Likewise `OpenContext` returns when its context ends, without waiting for the dial: its error then matches the context's error, and the dial's own error only when the dial had already returned.
- Client: a request abandoned while its write ran also matches `ErrOutcomeUnknown`.
- Server: `Stop`, and `Shutdown` with a context that ends later than `StopTimeout` or never, return an error matching `context.DeadlineExceeded` at `StopTimeout` when a callback ignores the stop; up to v1.30.0 they waited for it.

**Consumer assessment.** Every otfabric repository whose `go.mod` requires go-modbus was read at its default branch on 2026-12-05: go-sunspec, sunspec-explorer and sunspecctl (v1.28.0), go-modbus-identity, go-modbus-trace, modbus-gateway, modbus-interop `own/go-modbus`, modbus-simulator, modbusctl and sunspec-interop `own/go-sunspec` (v1.25.0). `Client.Close`: sunspec-explorer waits for its running read before `Close` (`internal/engine/session.go`), modbus-gateway stops its scheduler before closing its device clients (`internal/app/app.go`), and the CLIs close after their requests returned, so none closes with a request in flight on its normal path; where one did, `Close` would take at most one `Config.Timeout` longer. None implements `ClientConnectionMetrics`, none sets `ConfigureTLS`, none sets `MinConns` or `MaxConns` on a client outside tests. modbusctl and sunspecctl set a `Dialer` (`internal/netdial`) that honours its context and its connections' deadlines, so their dials and writes are never abandoned; their checks of `ErrRequestTimedOut` still match. `Server.Stop`/`Shutdown`: go-sunspec (`Serve`, 5 s), sunspecctl (`serve`, 5 s) and modbus-simulator (10 s, checked with `errors.Is(err, context.DeadlineExceeded)`) pass contexts within the default `StopTimeout`, so their bound is unchanged; modbusctl, modbus-interop and sunspec-interop call `Stop` with handlers that return at once, so `Stop` returns nil as before. No consumer needs a change; none is moved to v1.31.0 by this release.

**Migration examples.**

```go
// Close no longer cuts requests in flight short: cancel them first when
// the shutdown must be immediate.
cancel() // the context the requests run with
_ = client.Close()
if n := client.Info().AbandonedRequests; n > 0 {
	log.Printf("%d requests were cut off by Close; their effect is unknown", n)
}

// A write that may have been applied late.
if err := client.WriteRegister(ctx, unit, addr, v); errors.Is(err, modbus.ErrOutcomeUnknown) {
	// Read back before deciding; do not resend blindly.
}

// A server whose handlers need longer than 10 s to stop.
srv, _ := modbus.NewServer(&modbus.ServerConfig{URL: url, StopTimeout: 30 * time.Second}, h)
if err := srv.Stop(); errors.Is(err, context.DeadlineExceeded) {
	log.Printf("%d callbacks still running", srv.AbandonedCallbacks())
}
```

### Corrections

- v1.29.0 stated: "The client no longer runs the application's code while a request holds its connection, except the connection's own methods." That was not so. Up to v1.30.0 the methods of the errors a `Dialer` connection returned ran on the request's goroutine while it held the turn; on `tcp+tls` a `ClientSessionCache` of `ConfigureTLS` (and `Time`) ran inside the request's read, and with `Renegotiation` set every handshake callback did; a pool's `Dialer` ran on the request's goroutine while it held its slot, without a bound of the library; and a request could deliver other requests' `ClientConnectionMetrics` events. Since v1.31.0 none does.
- v1.29.0 stated: "An observer that blocks delays its own request only." That was not so for `ClientConnectionMetrics`: the first goroutine that delivered its events also delivered the events other requests caused meanwhile, so an observer that blocked on one of those held an unrelated request. Since v1.31.0 the events are delivered on a goroutine of the client's.
- v1.30.0 stated: "At most `MaxConns`+1 abandoned connections (2 for a single connection) are kept running." With a pool up to 2×`MaxConns` could be kept. Since v1.31.0 the bound holds.

### Tests

Each new test below fails at v1.30.0 (run against it with shims for the new identifiers; the output is kept with the PR), except `TestClientConfigureTLS_TimeWithoutSessionTickets`, a guard of what stays allowed, which passes there, and `TestClientSessionCache_PutOnALane`, which tests internals v1.30.0 does not have (see `tls_config_test.go` below):

- `bounds131_test.go`, under `testing/synctest` unless noted: `TestServerC4_StopBoundedWhileHandlerIgnoresTheStop` (`Stop`, `Shutdown(context.Background())` and a `Stop` from another handler return at `StopTimeout` with `context.DeadlineExceeded`, the handler is counted in `AbandonedCallbacks` until it returns); `TestClientC11_CloseBoundedWhileObserverBlocks` (a `ClientConnectionMetrics` observer or a `Logger` that blocks on the events of `Close`); `TestClientC5_PoolDialerThatIgnoresItsContext` (both slots held by dials that ignore their context: the requests return at `DialTimeout` and a third gets a slot); `TestClientC1_ConnObserverHoldsOnlyItsOwnRequest`; `TestClientC1_ErrorMethodsRunWithoutTheTurn` (an error method that blocks, panics or calls `runtime.Goexit`: another request is served within the connection's bound); `TestClientC6_PoolAbandonedConnsAtMostMaxConnsPlusOne`; `TestClientC1_TLSSessionCacheRunsWithoutTheTurn` (real loopback TLS 1.3: a `Put` that blocks holds no request); `TestClientC10_RedialDialerThatExits`; `TestClientC6_OpenDialerThatIgnoresItsContext` (`Open` and the `MinConns` pre-warm).
- `client_close_drain_test.go`: `TestClientC4_CloseLetsRequestsInFlightFinish` (single and pool: the requests in flight finish, the waiting one fails at once, nothing is abandoned) and `TestClientC4_CloseAbandonsRequestsPastItsBound` (a request whose connection ignores its deadline is abandoned at the bound, counted in `AbandonedRequests`, and fails with `ErrClientNotOpen`).
- `client_outcome_unknown_test.go`: `TestClientC7_AbandonedWriteReportsUnknownOutcome` (a write abandoned mid-`Write` reports `ErrOutcomeUnknown`, and its value lands after a later write's) and `TestAppConn_CloseWhileWriting`.
- `tls_config_test.go`: `TestClientConfigureTLS_Refused` (renegotiation, rand, time with a session cache); `TestClientConfigureTLS_TimeWithoutSessionTickets` and `TestClientSessionCache_PutOnALane` cover what is still allowed and the lane (bounded, dropped and counted, a panic logged).
- Updated to the new contracts: `TestClientL4_CloseDuringWrite`, `TestE2E_Client_CloseDuringRequest` and `TestHostileClient_CloseWhileTrickled` (the drain), the server L10 tests (within `StopTimeout`), and in `internal/session` the tests that read a late dial's connection synchronously (`Open` and a pool request no longer wait for it). `TestClientL5_OpenContextDialErrorWhileCancelled` sees the context end only once the dial has returned; `TestClientL5_OpenContextCancelledWhileTheDialRuns` is new.
- The goroutine diff of the server C11 tests (`newGoroutines`) leaves out the goroutines the runtime starts for itself, such as the one that runs `runtime.AddCleanup` cleanups (`TestRuntimeGoroutine`); `TestConnEvents_ConcurrentFailuresAndCloseRace` waits for the pool dials that `Close` stopped waiting for.
- `internal/apperr` and `internal/lane` are new, each with full coverage.
- [TESTING.md](TESTING.md#callback-isolation-matrix-c1c12) lists the tests in rows C1, C4, C5, C6, C7, C10 and C11; the C10 rationale is corrected (the turn and a pool slot are locks, not capacity reservations).

---

## v1.30.0

**Date:** 2026-12-05
**Previous release:** v1.29.0

Minor release for otfabric/engineering policy 1.10 (CONC-R01, CONC-R02). The server's `Logger` no longer runs on the goroutine that reads a connection's requests, and the client bounds the methods of a `Config.Dialer` connection itself instead of relying on the connection to honour its deadlines. Nothing changes on the wire. Two identifiers are added (`Server.EventsDropped`, `ClientInfo.AbandonedConns`); the behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **Server reader.** Up to v1.29.0 the goroutine that reads a connection's requests wrote its own `Logger` entries (each received frame at debug level, the warnings for a header it could not frame). A `Logger` that blocked on one of them stopped the reader: when the client then left, nothing noticed, and the context of the handler serving that connection was not cancelled until the `Logger` returned. Now the reader keeps its entries, at most 256, and the connection's goroutine writes them, in order, before the request they precede is served and when the connection ends. The reader runs no application code.
- **Client `Dialer` connection.** Up to v1.29.0 a request ran the methods of a `Config.Dialer` connection on its own goroutine and waited for them: a connection that ignored its deadlines held the request, and the single connection's turn or the pool slot with it, until it returned. Now they run on goroutines of the connection's own, the request passes its deadline to `SetDeadline`, and it waits at most until that deadline plus 100 ms. A connection that has not returned by then is abandoned: the request fails with `ErrRequestTimedOut`, the connection's `Close` runs on a goroutine of its own, and the next request dials a new connection. At most `MaxConns`+1 abandoned connections (2 for a single connection) are kept running; beyond that a request that needs a new connection fails at once instead of dialling.
- The repository's policy pin is not moved by this release.

### Added

- `Server.EventsDropped`: the log entries and reports the server dropped because the goroutine that delivers them was still in a callback: the accept loop's events beyond the 64 that wait (counted before, but not exposed), and a connection's reader entries beyond the 256 that wait for the connection's goroutine. Each loss of reader entries is logged at warning level.
- `ClientInfo.AbandonedConns`: the `Config.Dialer` connections the client abandoned whose `Read`, `Write` or `Close` has not returned yet.

### Changed

- The `Logger` entries of a connection's reader are written on the connection's goroutine, in the order the reader made them, each before the request it was made for is dispatched; those left when the connection ends are written then. A server without a `Logger`, or with `NopLogger`, keeps nothing and makes no allocation more.
- The methods of a `Config.Dialer` connection run on goroutines of the connection's own: one for `Read`, one for `Write`, one for the others (`SetDeadline`, `SetReadDeadline`, `SetWriteDeadline`, `LocalAddr`, `RemoteAddr`), started at the first call and ended when the connection is closed. A request made from any of them fails at once with `ErrReentrantRequest`, as from the request's goroutine before.
- A `Config.Dialer` connection's `Read` or `Write` that has not returned 100 ms after the deadline its request set, or another method that has not returned within `Config.Timeout` plus 100 ms, abandons the connection, as above. `Close` of a connection while its `Read` or `Write` runs makes the request waiting for it stop at once; the connection's own `Close` is waited for within `Config.Timeout` plus 100 ms.

### Fixed

- A server `Logger` that called `runtime.Goexit` on an entry of the connection's reader (a received frame, a malformed header) ended the reader, and the connection was reported closed with `CloseReason(0)` and no error. The reader no longer runs the `Logger`: such a `Logger` now ends the connection's goroutine, and the connection is closed with `CloseCallbackExited` and `ErrCallbackExited`, as for every other callback of a connection.
- A method of a `Config.Dialer` connection that called `runtime.Goexit` ended the goroutine of the request's caller. It now ends a goroutine of the connection's own: the method, and the request, fail with `ErrCallbackExited`, and the next request dials a new connection.

### Breaking

Behaviour changes in a minor, as the fix of a demonstrated defect (ADR-0021 of otfabric/engineering): a server `Logger` that blocked kept the handler's context alive after its client left, and a `Dialer` connection that ignored its deadlines held a request, and the connection's turn or slot, without bound. There is no option that restores the previous behaviour. See [docs/upgrading.md](docs/upgrading.md).

- Server: the entries of a connection's reader are written later than before, on the connection's goroutine rather than as the frame arrives. Their order within the connection is unchanged. A `Logger` that relied on the reader's goroutine, or on an `RX` entry being written while the previous request's handler still ran, sees them after that handler has returned. Beyond 256 waiting entries of one connection, the rest are dropped and counted.
- Client: the methods of a `Config.Dialer` connection run on goroutines of the library's, not on the goroutine that called the client. A connection that keeps per-goroutine state, or expects its methods on the caller's goroutine, sees other goroutines.
- Client: a request on a `Config.Dialer` connection that does not honour its deadlines returns `ErrRequestTimedOut` at its deadline plus 100 ms; up to v1.29.0 it waited for the connection. The abandoned connection's method keeps its goroutine until it returns, and while `MaxConns`+1 such connections (2 for a single connection) remain, requests that need a new connection fail at once with `ErrRequestTimedOut`.
- Client: a `Config.Dialer` connection method that calls `runtime.Goexit` returns `ErrCallbackExited` to the request instead of ending the caller's goroutine.

**Consumer assessment.** Every otfabric repository whose `go.mod` requires go-modbus was read at its default branch on 2026-12-04. Server `Logger`: modbus-simulator sets `NopLogger` or a `StdLogger`, modbusctl (`internal/modbus/server.go`) a logger with `--debug`, sunspecctl (`serve`) a logger to stderr, modbus-interop `own/go-modbus` a `StdLogger`, sunspec-interop `own/go-sunspec` `NopLogger`; go-sunspec and the modbus-gateway test server set none. All of them write to a stream and return; none depends on the goroutine an entry is written on or on its timing relative to a handler, so the later writing of the reader's entries changes nothing they observe beyond their timestamps. `Config.Dialer`: modbusctl and sunspecctl (`internal/netdial`) set one for `--proxy` and `--source-addr`, which returns a `net.Dialer` connection or a SOCKS5 connection over one. Both honour their deadlines, so their requests end at the same deadline as before, and neither keeps per-goroutine state or calls the client from a connection method. No other consumer sets a `Dialer`. No consumer needs a change; none is moved to v1.30.0 by this release.

**Migration examples.**

```go
// A Dialer connection that ignored its deadlines and relied on the caller's
// context to end the request: the client now bounds it. Watch the abandoned
// ones instead of counting goroutines:
if n := client.Info().AbandonedConns; n > 0 {
	log.Printf("%d proxy connections still stuck", n)
}

// A server Logger whose entries must not be lost under a slow sink: watch
// the count, and make the sink fast (or asynchronous) rather than blocking.
if n := srv.EventsDropped(); n > 0 {
	log.Printf("modbus server dropped %d log entries", n)
}
```

### Tests

- `server_reader_log_test.go`, under `testing/synctest` on in-memory connections: `TestServerC1_LoggerThatBlocksDoesNotHoldTheReader` has the connection's `Logger` block on the `RX` entry of a request pipelined behind one whose handler waits for its context, then disconnects the client: the handler's context ends at once. It fails at v1.29.0 ("the handler's context did not end when the client left: the reader is held by the Logger"). `TestServerC10_LoggerThatExitsOnARequestEntry` calls `runtime.Goexit` from the `Logger` on an `RX` entry: the connection is closed with `CloseCallbackExited` and `ErrCallbackExited`. It fails at v1.29.0, which reported `CloseReason(0)` with no error. `TestServerReaderLog_WrittenBeforeTheRequestIsDispatched`, `_WrittenWhenTheConnectionEnds` and `TestServerEventsDropped` cover the order, the entries left at the end and the drop count.
- `client_dialer_conn_test.go`, under `testing/synctest`: `TestClientC1_DialerConnThatIgnoresDeadlines` (a `Dialer` connection that ignores its deadlines and its `Close`: the request fails with `ErrRequestTimedOut` within `Config.Timeout` plus 100 ms, and the next request dials), `TestClientC6_DialerConnsThatIgnoreDeadlinesStayBounded` (six requests on such connections dial twice and then fail at once; `AbandonedConns` and the goroutines left stay at that bound; the client serves again once they return) and `TestClientC10_DialerConnThatExits` (a `Read` that calls `runtime.Goexit`: `ErrCallbackExited`, then a new dial) fail at v1.29.0 ("the request has not returned after 10s"). `TestAppConn_CloseWhileReading`, `_DeadlineMovedWhileReading`, `_OtherMethodsThatDoNotReturn`, `_ConcurrentSetDeadlineThatDoesNotReturn` and `_MethodsThatExit` cover `Close` during a `Read`, a deadline moved while a `Read` waits, a `SetDeadline` or `Close` that does not return (also two at once), and `Write`, `SetDeadline` and `Close` that call `runtime.Goexit`. `internal/session` covers `Gate.HoldGoroutine`, and `internal/transport` the reader's own logger (`TCP.ReadLogger`).
- `internal/deferred` covers `Discard` and a delivery whose event does not return (the events not yet delivered are kept); `internal/logging` covers `IsNop`.
- [TESTING.md](TESTING.md#callback-isolation-matrix-c1c12) lists the new tests in rows C1, C5, C6, C7, C10 and C11.

---

## v1.29.0

**Date:** 2026-12-04
**Previous release:** v1.28.0

Minor release for otfabric/engineering policy 1.10 (CONC-R01, CONC-R02), findings MB-3, MB-4 and MB-7 of the go-modbus review. The client no longer runs the application's code while a request holds its connection, except the connection's own methods. A server `Shutdown` whose context ended leaves only the application's callbacks that ignored the stop, and counts them. Nothing changes on the wire. Four identifiers are added (`ErrReentrantRequest`, `ClientInfo.EventsDropped`, `ClientInfo.AbandonedDial`, `Server.AbandonedCallbacks`); the behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **Closed:** MB-3. A request of a single-connection client holds the connection's turn while it dials and exchanges, and a request of a pool holds its slot; every other request of the client waits for them. Up to v1.28.0 the client's observers, its `Logger`, its `RetryPolicy` (with the retry delay) and the re-dial of the single connection (`Config.Dialer`, the TLS handshake and its callbacks) ran while the turn or slot was held: one that blocked held every request of the client until their contexts ended, and a request made from one waited for the connection its caller held.
- **Closed:** MB-4. A `Server.Shutdown` whose context ended before the server's goroutines did started a goroutine that waited for them on its behalf and stayed while a callback ignored the stop, and the reader of a connection whose request queue was full stayed blocked handing over a request until the connection's callback returned. Now no goroutine of the library is left beside the abandoned callbacks, which `Server.AbandonedCallbacks` counts until they return.
- **Closed:** MB-7. [TESTING.md](TESTING.md#callback-isolation-matrix-c1c12) has rows C1 to C12 of the engineering concurrency matrix for the client and the server, each with its tests or the reason it does not apply (C9: no persistence; C10: no lock is held while the application's code runs, its `runtime.Goexit` tests kept). [OBSERVABILITY.md](OBSERVABILITY.md#when-the-server-calls-your-code-since-v1290) states, for each server callback, the goroutine it runs on, whether calls overlap, its context, what it may call, what happens when capacity is exhausted, what `Shutdown` waits for and abandons, and how abandoned execution is counted across restarts. The client's are in the section before it.
- The repository's policy pin is not moved by this release.

### Added

- `ErrReentrantRequest`: the error of a request made on a client from the client's own transport code while the client waits for that code: from `Config.Dialer` with the context it was given (or one derived from it), from `GetClientCertificate` with its `CertificateRequestInfo.Context()`, on the goroutine of a re-dial, or from a method of a `Dialer` connection on the request's goroutine. It is returned at once; nothing is sent.
- `ClientInfo.EventsDropped`: the events requests neither logged nor reported because one request made more than 256 of them while it held its connection (see "Changed"). Each such loss is also logged at warning level.
- `ClientInfo.AbandonedDial`: a re-dial of the single connection runs that no request waits for any more.
- `Server.AbandonedCallbacks`: how many of the application's server callbacks a `Shutdown` stopped waiting for because its context ended are still running: one per connection (its `RequestHandler`, `ServerMetrics`, `Authorizer`, `AllowClient`, `Logger` entries, …) and one for the goroutine that delivers the accept loop's events. Each is taken off when it returns, also after the server was started again.

### Changed

- `AttemptMetrics.OnAttempt` and `OnRetryDial`, `ResponseAnomalyMetrics.OnResponseAnomaly`, `ClientConnectionMetrics.OnClientConnection`, `TLSHandshakeMetrics.OnTLSHandshake` for a dial during a request, and the `Logger` entries a request makes while it holds its connection are kept by the request, in order, and delivered on its goroutine once it has let the connection go, before the method returns. A request keeps at most 256 between two deliveries (it makes a few dozen per attempt at most: the skipped frames of an attempt are capped at 10); the others are dropped and counted. An observer that blocks delays its own request only; one that makes a request on the same client gets it served.
- `ClientConnectionMetrics` events are delivered one at a time, in the order they happened across the client, so that the end of a connection is never reported before its dial: while one goroutine delivers them, the events that others cause meanwhile are delivered by it, after its own.
- `RetryPolicy.ShouldRetry` and the delay it returns run without the turn: the single connection is held for one attempt at a time.
- The re-dial of the single connection runs on a goroutine of its own. The request that needs it waits for it within its context and `Config.DialTimeout` (on the serial lines, within its context), then fails with `ErrRequestTimedOut` (matching `os.ErrDeadlineExceeded`) if the dial has not ended. A dial that no request waits for goes on as the client's one re-dial: at most one runs per client, also across `Close` and a new `Open`, and the requests that need a connection meanwhile wait for it within their own bounds and use the connection it brings. `Close` cancels the dial's context (cause `ErrClientNotOpen`) and does not wait for it; a connection it brings after `Close` is closed and reported closed. The reports of a dial the request stopped waiting for are delivered on the dial's goroutine once it has returned.
- A `Dialer` connection the client drops after a failure is closed once the request has released the turn. A method of a `Dialer` connection that does not return normally is logged once the request has released its connection.
- A client with no observers, no `Logger` and no `RetryPolicy` makes no allocation more per request than v1.28.0 (25 over loopback TCP with or without a `Dialer`, 27 for a pool).
- `Server.Shutdown` waits for the server's goroutines without a goroutine of its own: when its context ends first, nothing of the library waits for the callbacks still running. The goroutine that reads a connection's requests ends when the server stops or the connection is closed, also while it waits for room in the connection's request queue (a request it read then is not dispatched, as before, since nothing more is dispatched once the connection's context ended).

### Breaking

Behaviour changes in a minor, as the fix of a demonstrated defect (ADR-0021 of otfabric/engineering): an observer or a dial that blocks held every request of the client. There is no option that restores the previous behaviour. See [docs/upgrading.md](docs/upgrading.md).

- The observers, the `Logger` and the `RetryPolicy` of a client run after the attempt they report, without the connection held: on a single-connection client another request can run between two attempts of a retried request, and between an attempt and its `OnAttempt`. Up to v1.28.0 a retried request kept the connection across its attempts and delays.
- The reports of a re-dial that its request stopped waiting for (`OnRetryDial`, `ClientConnectionMetrics`, `TLSHandshakeMetrics`, the `Logger`), and `ClientConnectionMetrics` events that another goroutine is delivering meanwhile, can arrive after the request that caused them has returned. Code that reads them right after a request must wait for them.
- A request that waits for a re-dial returns at `Config.DialTimeout` even if the `Dialer` does not honour its context; up to v1.28.0 it waited for the `Dialer` to return. `Close` no longer waits for a re-dial in progress.
- A request made from the client's own `Dialer` (with its context, or on its goroutine), from a method of its connection, or from `GetClientCertificate` with its context, fails at once with `ErrReentrantRequest`; up to v1.28.0 it waited until its context ended.

The server change is not breaking: what a stopped server dispatches, reports and answers is unchanged; only the goroutines left after a `Shutdown` whose context ended differ.

**Consumer assessment.** Every otfabric repository whose `go.mod` requires go-modbus was read at its default branch on 2026-12-04: go-sunspec (v1.28.0), sunspec-explorer (v1.28.0), sunspecctl (v1.28.0), go-modbus-identity and its `cmd/modbusid` (v1.25.0), go-modbus-trace (v1.25.0, tests only), modbus-gateway (v1.25.0), modbus-interop `own/go-modbus` (v1.25.0), modbus-simulator (v1.25.0), modbusctl (v1.25.0) and sunspec-interop `own/go-sunspec` (v1.25.0); mbtracectl and modbus-trace-explorer use it only through go-modbus-trace, and go-modbus-capture not at all. None sets a `RetryPolicy`, `ConfigureTLS` or `MaxConns` outside tests, none implements `AttemptMetrics`, `ResponseAnomalyMetrics`, `ClientConnectionMetrics` or `TLSHandshakeMetrics`, and none makes a request from a callback. sunspec-explorer sets a `ClientMetrics` with only the base methods, which run as before. modbusctl sets a `Logger` with `--debug`, whose client entries are now written once the request has released its connection, and a `Dialer` for `--proxy` and `--source-addr` that honours its context, does not call the client and returns plain connections: nothing it can observe changes. The re-dial tests of go-sunspec, modbus-simulator and sunspec-explorer dial locally at once; their leak checks wait 5 to 10 s, longer than any dial timeout they set. For the server change, modbus-gateway, modbus-simulator and modbus-interop run a `Server`; none reads the goroutines left after a `Shutdown` whose context ended, and the new method is an addition. No consumer needs a change; none is moved to v1.29.0 by this release.

**Migration examples.**

```go
// An observer that made requests through a goroutine of its own to avoid
// the deadlock can call the client directly:
func (m *metrics) OnRetryDial(attempt int, d time.Duration, err error) {
	if err != nil {
		_, _ = m.client.ReadHoldingRegisters(m.ctx, 1, 0, 1) // served since v1.29.0
	}
}

// A test that read the reports of a re-dial right after the request that
// gave up on it waits for them:
for client.Info().AbandonedDial {
	time.Sleep(time.Millisecond)
}

// A sequence that must not be interleaved with other requests on a shared
// client (it relied on a retried request keeping the connection) takes a
// lock of the application's:
seq.Lock()
_, err := client.WriteRegister(ctx, unit, addr, v)
seq.Unlock()

// A Dialer that called the client it dials for: use another client.
probe, _ := modbus.New(modbus.Config{URL: url})
```

### Tests

- Under `testing/synctest` on in-memory connections (`client_isolation_test.go`, rows C1, C2, C3, C5, C6, C8, C10, C11 and C12 of the engineering concurrency matrix): with `OnAttempt`, `OnResponseAnomaly`, the `Logger`, `OnRetryDial`, `ClientConnectionMetrics` or `ShouldRetry` blocked, another request on the same single connection is served at once, and the blocked one completes with its outcome once the callback returns (C1); a request waiting for its retry delay does not hold the connection (C1); a re-dial whose `Dialer` does not return is waited for until `DialTimeout`, not longer, and later requests join it rather than dial again (C1, C6); `Close` during such a re-dial returns at once, the request waiting for it returns `ErrClientNotOpen`, the client opened again waits for that dial rather than start a second one, and the dial's late connection is closed and reported closed, never used (C11, C7); a request from `OnAttempt` is served (C2); a request from the `Dialer` (with its context, or on its goroutine) or from a connection's `Write` fails at once (C2); an observer that makes a request of another function code and calls `Info` and `LastObservedTransactionID`: every call returns (C3); with both slots of a pool held by requests whose observers make requests, the nested requests are served (C5). At v1.28.0 every one of these tests fails: the other request waits for the turn until its context ends, the Dialer's request waits for the turn its caller holds, the observers of a full pool wait for the slots their requests hold. The order of a request's reports (C8), an observer that calls `runtime.Goexit` (C10) and the allocations of a request without callbacks (C12) pass at v1.28.0 too and guard the change.
- `client_reentrant_test.go` covers `ErrReentrantRequest` from the `Dialer` of a single connection and of a pool, `ClientInfo.AbandonedDial` and `ClientInfo.EventsDropped`; `internal/session/isolation_test.go` covers the engine (the turn released by a transport that calls `runtime.Goexit`, `DialBound`, `Close` during a re-dial, a failed re-dial another request joined, the order of the connection events); `internal/deferred` and `internal/transport/record_test.go` cover the recording.
- Adjusted to the behaviour change: `TestClientDialerConn_OtherMethodsThatDoNotReturnNormally` reads the failure log after the request; `TestStressCloseDuringRetryBackoff` waits for the abandoned re-dial to end before counting dials; four session tests (`TestConnEvents_PoolExhaustion`, `TestConnEvents_DialAfterClose`, `TestConnEvents_CancelledDial`, `TestEngine_CloseInterrupts`) count the dials made rather than the dial events while requests are in flight, or wait for the reports of a re-dial the request stopped waiting for.
- Row C11 of the server, strict reading, under `testing/synctest` on in-memory connections (`server_shutdown_abandoned_test.go`): after a `Shutdown` whose context ended, with a handler that ignores the stop on a connection whose client pipelined more requests than the connection queues, the handler's goroutine is the only one left beside those that ran before the server started (`TestServerC11_ShutdownLeavesOnlyTheAbandonedHandler`); the same for an `OnConnectionRejected` that ignores the stop (`TestServerC11_ShutdownLeavesOnlyTheAbandonedObserver`); once they return, nothing is left. Both fail at v1.28.0: the goroutine `Shutdown` started (`Server.Shutdown.func1`, in `sync.WaitGroup.Wait`) and, for the handler, the connection's reader (`serveConn.func4`, handing over a request) are left. `server_abandoned_callbacks_test.go` covers `AbandonedCallbacks` (counted across a restart, taken off as each callback returns) and the count the server keeps. The L10 tests that showed a `Stop` from a callback waiting by the stack of the goroutine `Shutdown` started now find the wait in `Server.Shutdown` itself.
- Server rows C1, C3, C5, C6 and C7 under `testing/synctest` on in-memory connections (`server_callback_matrix_test.go`): a `RequestHandler`, `OnConnectionOpened`, `OnRequest`, `Authorizer`, `OnResponse` or `ServerPDUTap` that blocks leaves another connection served at once, and its own is answered once it returns (C1); a handler that calls `Addr`, `MetricsExtensions`, `AbandonedCallbacks` and `CloseConnection` of another connection gets their results (C3); with every `MaxClients` slot held by a blocked handler a new connection is refused at once and reported, and a slot given back is taken (C5); four `Shutdown`s that give up, with restarts, leave at most `MaxClients` abandoned handlers, counted, and no other goroutine, and their slots come back once they return (C6, C11); the answer of a handler that returns after a `Shutdown` that gave up on it is not written, its outcome is reported and its connection reported closed with `CloseServerStopped` (C7). With the calls of `AbandonedCallbacks` taken out, which v1.28.0 lacks, the C1, C3, C5 and C7 tests pass at v1.28.0 too: they record the server's existing execution model. The C6 test fails there: each `Shutdown` that gave up left a goroutine of its own waiting (`Server.Shutdown.func1`), one more per abandoned handler's `Shutdown`.
- `TestServerGoexit_ConnectionAuthorizer` read `ServerConnectionMetrics` as soon as `ConnectionMetrics.OnConnectionRejected` had been called, while the server reports the two one after the other on the connection's goroutine: with a 50 ms delay in the test's `OnServerConnection` it fails every time. It now waits for both.

---

## v1.28.0

**Date:** 2026-12-04
**Previous release:** v1.27.0

Minor release. Each source (an IPv4 address or an IPv6 /64) gets a share of the server's admission: at most max(1, MaxClients/8) of its connections run `AllowClient` or the TLS handshake at once, and when every slot is taken one source can no longer keep another below its share from being admitted. Nothing changes on the wire. Two identifiers are added (`ServerConfig.MaxPendingPerHost`, `UnlimitedPendingPerHost`) and one `RejectReason` value (`RejectAdmissionEvicted`); the behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **Closed:** GHSA-9552-vg26-g32x. With v1.27.0 a peer could no longer stop the accept loop, but one source could still hold every slot with connections in admission (an `AllowClient` that blocks for it; on `tcp+tls`, bare connections that never handshake) and keep the clients of other sources out. Such a source now runs its share of admissions; its other connections wait in their slots and are replaced by connections from sources below their share. Refusals and replacements are logged and reported off the accept loop, at most 64 waiting and the rest counted, as since v1.27.0.
- **Closed:** GHSA-842x-6v6x-m38p. v1.26.0 bounded the goroutines of replaced handshakes whose callbacks or signer still run at `MaxClients`, but one source could fill that bound and stop the replacement of handshakes for every source. A replaced handshake now counts toward its source's share until its callback returns: one source holds at most its share of those places, and replacing a waiting connection, which ran no callback, does not take one.

### Added

- `ServerConfig.MaxPendingPerHost`: the share of one source in admission. Zero (the default) is max(1, MaxClients/8): 1 with the default `MaxClients` of 10, 2 with 16.
- `UnlimitedPendingPerHost`: as `MaxPendingPerHost`, no source has a share, as up to v1.27.0.
- `RejectAdmissionEvicted` (`"admission evicted"`): a `tcp` connection waiting for its turn with `AllowClient`, closed to make room for a connection from a source below its share. On `tcp+tls` such a connection is reported as `RejectTLSHandshakeEvicted`.

### Changed

- A source's connections beyond its share in admission wait for their turn in their slot, without running application code, before `AllowClient` and the TLS handshake; `TLSHandshakeTimeout` runs from their turn. A burst from one source on a server with free slots is admitted whole, its handshakes or `AllowClient` calls running a share at a time.
- When every slot is taken, a connection from a source below its share replaces the newest waiting connection of the source that holds the most above its share. The newest is chosen because a waiting connection never ran the application's code, so replacing it ends at once and leaves no goroutine counted; the oldest of that source is next in turn. When no source is above its share, `tcp+tls` replaces the oldest handshake as before, and `tcp` refuses with `RejectMaxClients`.
- A replaced connection now also has its socket deadline set to the present before it is closed and its context cancelled, so that an I/O call of its admission returns at once.

### Breaking

Behaviour changes in a minor, as a security fix with an option that restores the previous behaviour (`MaxPendingPerHost: modbus.UnlimitedPendingPerHost`). See [docs/upgrading.md](docs/upgrading.md).

- With every slot taken, a connection whose source already holds its share in admission (its replaced handshakes whose callbacks still run included) is refused at accept (`RejectPerHostLimit`). Up to v1.27.0, on `tcp+tls`, it replaced the oldest handshake.
- With every slot taken on a `tcp` server with `AllowClient`, a connection from a source below its share now replaces a waiting connection of a source above its share (`RejectAdmissionEvicted`), where up to v1.27.0 the newcomer was refused (`RejectMaxClients`). Code that switches over `RejectReason` sees a new value.
- An explicit `MaxClientsPerHost` counts IPv6 clients by /64, not by address, and an IPv4-mapped IPv6 address as its IPv4 address: clients in one /64 share it.
- A `tcp+tls` connection replaced while it waited for its turn never began its handshake: `TLSHandshakeMetrics.OnTLSHandshake` is not called for it, only `RejectTLSHandshakeEvicted` is reported.

### Tests

- Under `testing/synctest` on in-memory connections with given remote addresses (`server_source_share_test.go`). One source floods a `tcp` server whose `AllowClient` blocks for it, while the `Logger` blocks on every warning: it runs 2 `AllowClient` calls with `MaxClients` 16, its connections beyond the slots are refused for its share, and five connections of another source are each admitted by replacing a waiting one and served. On `tcp+tls` with `MaxClients` 8, after eight sources stall in `GetCertificate` and eight more replace them, so that 8 replaced handshakes still run, a flooding source runs one `AllowClient` and another source's four connections, opened one after the other, are admitted and served. Eight sources at their share deny a ninth (`RejectMaxClients`) and their further connections are refused for their share; with an explicit `MaxPendingPerHost` of 4, four sources deny a fifth; sources that opened one connection above their share end at their share under contention; a source whose replaced handshake still runs `GetCertificate` is refused for its share; IPv6 addresses of one /64 and an IPv4-mapped address share a source, with the default share and an explicit `MaxClientsPerHost`. At v1.27.0 each of these tests fails. A burst from one source on a server with free slots is admitted whole (`tcp`, `tcp` with an `AllowClient` that takes a while, concurrent `tcp+tls` handshakes) and `UnlimitedPendingPerHost` restores the v1.27.0 behaviour; these pass at v1.27.0 too. `TestSourceOf` checks the source of IPv4, IPv4-mapped, IPv6 (with zone) and non-IP addresses.
- The admission tests whose in-memory connections all come from one source, and three eviction tests on 127.0.0.1 (`TestServerConnectionMetrics_Rejected`, `TestServerConnectionMetrics_TLSHandshakeEvicted`, `TestStressSlowLorisTLSHandshake`), set `UnlimitedPendingPerHost`: they test the v1.27.0 mechanisms with one source.

---

## v1.27.0

**Date:** 2026-12-04
**Previous release:** v1.26.0

Minor release for otfabric/engineering policy 1.8 (CONC-R01, CONC-R02), finding MB-1 of the go-modbus review (`audit/reviews/policy-1.8/go-modbus.md`). The server's accept loop runs no application code any more. Nothing changes on the wire, and no exported identifier is added, removed or changed; the behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **Closed:** MB-1 (GHSA-9552-vg26-g32x). v1.26.0 moved the accept loop's `Logger` calls off it; this release moves the rest: `ServerConfig.AllowClient`, `ConnectionMetrics.OnConnectionRejected`, `ServerConnectionMetrics` for a refused connection, `AcceptErrorMetrics.OnAcceptError`, and the error entry written when one of them does not return normally.
- **Open:** MB-3, MB-4, MB-7. The repository's policy pin stays at 1.7: this release claims no policy 1.8 compliance.

### Fixed

- `ServerConfig.AllowClient` ran on the accept loop, before the connection was counted: one call that blocked held every new connection, and the established ones went on alone. It now runs on the connection's own goroutine, before anything is read from it, after the connection took its `MaxClients` slot and its `MaxClientsPerHost` count. A call that blocks holds that slot only: the other connections are admitted and served, and when every slot is held by such calls a new connection is refused at once (`RejectMaxClients`) without asking `AllowClient`. On `tcp+tls` a connection `AllowClient` is still asked about counts as one still handshaking: a newer connection may replace it (`RejectTLSHandshakeEvicted`), after which it stays counted until `AllowClient` returns, within the bound v1.26.0 set for replaced handshakes.
- `ConnectionMetrics.OnConnectionRejected` and `ServerConnectionMetrics` for a connection the accept loop refused (`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`), and `AcceptErrorMetrics.OnAcceptError`, ran on the accept loop, once for every refused connection or failed `Accept`: one that blocked held every new connection. They are now delivered by the goroutine that writes the accept loop's log entries since v1.26.0, in order, each event's log entry first, then `OnConnectionRejected`, then `ServerConnectionMetrics`. The accept loop hands an event over without waiting. While the application is slow at most 64 events wait; the others are dropped and counted, and their number is logged at warning level after the events that were kept.
- A `Shutdown` whose context ended while such a callback ran returned at its context, but the callback that ran on the accept loop then still delivered the rest of its event (`ServerConnectionMetrics` after `OnConnectionRejected`). Once a `Shutdown` has returned because its context ended, no event of the accept loop is delivered any more: the events still waiting are dropped and counted, and a callback that is still running finishes alone. A connection whose `AllowClient` was abandoned that way is closed without being served or reported once it returns, and its slot is counted until then, also by the server started again.
- A connection accepted while the server was stopping was logged as refused for `MaxClients`, although it was not refused nor reported. It is no longer logged.

### Breaking

Behaviour changes in a minor, as a fix of an unbounded wait on a shared worker (otfabric/engineering `audit/policy-1.8-gap-assessment.md`, "Release treatment"). See [docs/upgrading.md](docs/upgrading.md).

- `ServerConfig.AllowClient` runs on the connection's goroutine, after the connection took its `MaxClients` slot and `MaxClientsPerHost` count, not on the accept loop before. A connection `AllowClient` refuses holds a slot until it returns; up to v1.26.0 it took none. When every slot is taken, a new connection is refused with `RejectMaxClients` (or `RejectPerHostLimit`) without asking `AllowClient`; up to v1.26.0 `AllowClient` was asked first and a connection it refused was reported `RejectNotAllowed`. `AllowClient` calls for different connections may now run concurrently.
- A connection that is closed while `AllowClient` is asked about it (the server stopped, replaced on `tcp+tls`) is not served and, whatever `AllowClient` answers, not reported `RejectNotAllowed`. A refusal by `AllowClient` is logged and reported on the connection's goroutine. An `AllowClient` that calls `runtime.Goexit` ends that goroutine, not the accept loop's.
- `OnConnectionRejected` and `ServerConnectionMetrics` for the accept loop's refusals, and `OnAcceptError`, run after the next `Accept` may have begun, on the goroutine that delivers the accept loop's events, not on the accept loop. While they are slow, at most 64 events wait; the others are neither logged nor reported, only counted, and the log line that counts them reads "N events of the accept loop (refused connections, failed accepts) were neither logged nor reported while the application was busy" (in v1.26.0, "N log entries of the accept loop were dropped while the logger was busy"). A `Stop` or `Shutdown` called from one of them runs on that goroutine: it does not wait for itself, and the events still waiting are not delivered.
- After a `Shutdown` that returned because its context ended, the events of the accept loop still waiting are dropped, not delivered.

### Tests

- Under `testing/synctest` on in-memory connections (`server_admission_test.go`, rows C1, C5 and C11 of the engineering concurrency matrix): an `AllowClient`, an `OnConnectionRejected` and an `OnAcceptError` that block do not stop the next connection from being admitted and served (C1); with both slots held by a blocked `AllowClient`, a third connection is refused at once, reported as `RejectMaxClients` and `AllowClient` is not asked about it (C5); with 200 refusals behind a blocked `OnConnectionRejected`, 64 reports wait, 135 are dropped and counted, and once it returns the 65 are delivered to both observers (C5); a `Shutdown` with a 1 s context while `AllowClient` blocks returns `context.DeadlineExceeded` at exactly 1 s, the server started again refuses a connection for the slot the abandoned call holds, and once it returns its connection is closed unanswered, never reported opened, and the slot is taken by a new connection (C11); a `Shutdown` with a 1 s context while `OnConnectionRejected` blocks returns at 1 s and, once the observer returns, no callback follows and the queued event is counted as dropped (C11). At v1.26.0 every one of these tests fails: the accept loop waits in the callback. A `Stop` from the `Logger` for a refusal's warning returns and the refusal is not reported after it (`TestServerAdmission_StopFromRefusalWarning`).
- Adjusted to the behaviour change: `TestAcceptErrorMetrics` waits for the run's goroutines before it reads the reports, and `TestAcceptErrorMetrics_StopFromHook` runs under `testing/synctest` and shows the accept loop ending during the wait that follows the failure, at once.

---

## v1.26.0

**Date:** 2026-12-04
**Previous release:** v1.25.0

Minor release for otfabric/engineering policy 1.8 (CONC-R01, CONC-R02), findings of the go-modbus review (`audit/reviews/policy-1.8/go-modbus.md`). The changes prepared as v1.25.1, v1.25.2, v1.26.0 and v1.27.0 were never tagged; they ship together in this release. Nothing changes on the wire for a peer that reads, and no exported identifier is added, removed or changed; behaviour changes are under "Breaking" and in [docs/upgrading.md](docs/upgrading.md).

- **Closed:** MB-6 (`Server.Shutdown` closed the client sockets one after another under the server's lock, unbounded by its context); MB-5 (a `Close` from the `Close` of a `Config.Dialer` connection deadlocked); MB-2 (GHSA-842x-6v6x-m38p; the server's TLS handshake ran with a context that never ended, and a connection replaced during its handshake stopped being counted).
- **Mitigated:** MB-1 (GHSA-9552-vg26-g32x), its logging part: the accept loop no longer waits for the `Logger`. `ServerConfig.AllowClient`, `ConnectionMetrics.OnConnectionRejected`, `ServerConnectionMetrics` for a refused connection and `AcceptErrorMetrics.OnAcceptError` still run on the accept loop, as does the error entry written when one of them does not return normally.
- **Open:** MB-3, MB-4, MB-7. The repository's policy pin stays at 1.7: this release claims no policy 1.8 compliance.

### Fixed

- `Shutdown(ctx)` closed the client sockets one after another while holding the server's lock. The close of a `tcp+tls` connection first sends `close_notify`, which `crypto/tls` bounds with a 5 s write deadline and which a peer that does not read holds for all of it: with n such peers, `Shutdown` returned up to n × 5 s after its context had ended, against its documentation ("If ctx expires before all handlers finish, Shutdown returns ctx.Err()"), and the accept loop, `CloseConnection` and the connections' own goroutines waited for the lock meanwhile. The sockets are now copied under the lock and closed after it is released, each TLS connection on a goroutine of its own, so that n such peers cost one bound. When the context ends first, `Shutdown` closes the sockets under the TLS connections whose `close_notify` has not been sent, which ends those closes at once, counts them, and returns `ctx.Err()`. `Stop` still waits for every close; it now takes at most one `close_notify` bound for all peers together.
- A `Close` called from the `Close` of a `Config.Dialer` connection, which the documentation does not forbid, never returned, and neither did the `Close` that closed that connection: the nested call waited for the outer one, which waited for the connection's `Close`. The connections are now closed on a goroutine of the library, and every `Close` waits for them at most `Config.Timeout`: both calls return.
- The server ran the TLS handshake with `Handshake()`, so the context that `GetCertificate` receives (`tls.ClientHelloInfo.Context()`) never ended. It now runs `HandshakeContext` with the connection's context bounded by `TLSHandshakeTimeout`: it ends when the connection is replaced to make room for a newer one (cause matching `ErrConnectionEnded`), when the server stops (`ErrServerStopped`), when `CloseConnection` closes it, and at the timeout. A handshake that ends at `TLSHandshakeTimeout` is still reported with an error matching `os.ErrDeadlineExceeded`. A connection that `CloseConnection` closed before its handshake began does not begin it: no TLS callback runs for it, and `OnTLSHandshake` reports it failed with `ErrConnectionClosed` (up to v1.25.0 the handshake ran on the closed socket and failed). API.md said a replaced handshake was cut short; for a callback that does not return, it now is as far as the callback allows.
- A `tcp+tls` connection replaced while its handshake was still in a TLS callback or in the signer of `TLSServerCert` was no longer counted, so such handshakes were not bounded by `MaxClients`. Such a connection now stays counted, apart from the `MaxClients` slots, until its goroutine ends; at most `MaxClients` of them at once, beyond which a new connection is refused (`RejectMaxClients`) instead of replacing one. The account is kept on the `Server`, across `Shutdown` and `Start`. A handshake that ends when its socket is closed (the usual case) is uncounted at once, as before.
- The accept loop called the `Logger` for every connection it refused or replaced (`MaxClients`, `MaxClientsPerHost`, `AllowClient`, a TLS handshake replaced) and for every failed `Accept`. A `Logger` call that waited held every new connection meanwhile. These entries are now formatted on the accept loop and handed over without waiting; one goroutine of the server, started when there is an entry and ended when there is none, writes them in order.

### Changed

- A peer whose connection a `Shutdown` closes after its context ended sees the connection end without `close_notify`. That includes a `Shutdown` called from a handler with the context it received, which is already done (API.md § 3.2): the closes are then not waited on. Up to v1.25.0 such a `Shutdown` sent `close_notify` to every peer first, waiting up to 5 s for each one that did not read.

### Breaking

Behaviour changes in a minor, as fixes of deadlocks and of unbounded waits (otfabric/engineering `audit/policy-1.8-gap-assessment.md`, "Release treatment"). See [docs/upgrading.md](docs/upgrading.md).

- `Client.Close` no longer always returns only once the connections are closed. When they are still closing after `Config.Timeout` (a `Dialer` connection whose `Close` blocks, or a TLS peer that does not read its `close_notify`), `Close` returns an error matching `os.ErrDeadlineExceeded`, the close goes on on a goroutine of the library and is counted, and the connections it closes are reported to `ClientConnectionMetrics` from that goroutine when it ends, possibly after a new `Open`. Up to v1.25.0 `Close` waited without a bound and returned the connections' close error.
- A `Close` called while another one is closing returns nil when that close ends or at the same deadline, whichever is first; up to v1.25.0 it returned only once the connections were closed.
- The entries of the accept loop reach the `Logger` on a goroutine of the server, not on the accept loop, and after the connection was refused rather than before. While the `Logger` is busy, at most 64 of them wait; the others are dropped, and their number is logged at warning level ("N log entries of the accept loop were dropped while the logger was busy") after the entries that were kept. Up to v1.25.0 every entry was written, on the accept loop, before the next connection was accepted.
- `Stop` and `Shutdown` wait for the goroutine that writes these entries as for the server's other goroutines, so the entries handed over before them are written before they return. A `Stop` or `Shutdown` called from the `Logger` for such an entry runs on that goroutine, not on the accept loop: it waits for the accept loop and does not wait for itself, and the entries still waiting are not written.

### Tests

- On in-memory connections under `testing/synctest`, with a `tcp+tls` server and TLS peers that do not read after their handshake (L15): `Shutdown` with a 1 s context and four peers returns `context.DeadlineExceeded` at exactly 1 s, does not hold the server's lock while the closes wait, counts four abandoned closes, and leaves no goroutine of the server running (`TestServerL15_ShutdownWithTLSPeersThatDoNotRead`; at v1.25.0 the accept loop blocks on the server's lock while `Shutdown` waits in `close_notify`); `Stop` with four such peers returns after one 5 s bound (`TestServerL15_StopClosesTLSPeersConcurrently`); peers that read receive `close_notify` and nothing is abandoned (`TestServerShutdown_TLSPeersReceiveCloseNotify`).
- Under `testing/synctest` with in-memory `Dialer` connections: a connection `Close` that calls `Client.Close` (C4, L10): both calls return at `Config.Timeout`, the client is closed and opens again; a connection `Close` that blocks (C1, C11): `Close` returns `os.ErrDeadlineExceeded` at `Config.Timeout` and counts one abandoned close, a concurrent `Close` returns nil at the same instant, `Open` dials a new connection meanwhile, and the close is reported once it ends. At v1.25.0 both tests deadlock.
- Under `testing/synctest`, with a `GetCertificate` and a `VerifyConnection` that block: the handshake's context ends on replacement, stop and timeout (C1); with `MaxClients` 2 and ten connections, four callbacks run, two connections are replaced and six refused, and once the callbacks return the account is empty (C5); a `Shutdown` whose context ends while callbacks run returns at its end, and a server started again still counts them (C6, C11). At v1.25.0 these tests fail. A connection replaced, or closed by `CloseConnection`, before its handshake began runs no TLS callback and is reported failed with its cause (`TestServerTLSHandshake_ReplacedBeforeContext`; `TestHandlerContextCause_ClosedBeforeContext`, rewritten: it asked the `ConnectionAuthorizer` of a connection whose handshake ran on an open in-memory socket).
- Under `testing/synctest`, with a `Logger` that waits until released (C1, C5): while it waits on the entry of a refused connection, a connection that finds a free slot is served; with 200 refusals while it waits, 64 entries are kept, 135 dropped and counted, and once it returns the kept entries are logged in order and then the count, and its goroutine ends; a `Logger` call that ends its goroutine (`runtime.Goexit`) loses only its own entry, and a new goroutine writes the others. At v1.25.0 these tests stop: the accept loop waits in the `Logger`.

### Documentation

- API.md § 3.2 (how `Shutdown` closes the sockets), ARCHITECTURE.md (what `Server.lock` is held for), TESTING.md (L15).
- API.md § 2.2 (`Close` is bounded), the delivery of `ClientConnectionMetrics`; `Client.Close`; TESTING.md (L10); docs/upgrading.md (new).
- API.md (`MaxClients`, `RejectMaxClients`, `OnTLSHandshake`), `ServerConfig.MaxClients`, `RejectMaxClients`, TESTING.md (L5).
- API.md (Logger, § 3.2), the `Logger` interface, TESTING.md (L11), docs/upgrading.md.

---

## v1.25.0

**Date:** 2026-11-30
**Previous release:** v1.24.1

Gives a request handler what the server's own reports and decision points already have: the request's `ConnectionID` and `RequestSeq`, so that a fact a layer above records about a request (go-sunspec's `ServerEvent`, an audit record) joins the server's reports of it by key; and the reason its context was cancelled, so that a handler can end a decision of its own on the server's stop or `CloseConnection` only, as `ServerConfig.Authorizer` does. Both follow from the policy 1.7 review of go-sunspec (otfabric/engineering `audit/reviews/policy-1.7/go-sunspec.md`, OBS-R02 and SEC-R02). Nothing changes on the wire, and nothing changes for an application that does not use them.

### Added

- `ConnectionID` and `RequestSeq` on every request struct a handler method receives: `CoilsRequest`, `DiscreteInputsRequest`, `HoldingRegistersRequest`, `InputRegistersRequest`, `MaskWriteRequest`, `ReadWriteRegistersRequest`, `ExceptionStatusRequest`, `CommEventCounterRequest`, `CommEventLogRequest`, `DiagnosticsRequest`, `ReportServerIDRequest`, `ReadFileRecordsRequest`, `WriteFileRecordsRequest`, `FIFOQueueRequest`, `DeviceIdentificationRequest`. They are the values of the same request's `AuthorizationRequest`, `AuthorizationDecisionEvent.Request`, `ServerPDUExchange` and `ProtocolViolation`. The structs stay comparable where they were.
- A cause on the context of handler methods, `ServerConfig.Authorizer` and `ServerConfig.ConnectionAuthorizer` (`context.Cause`): `ErrServerStopped` (new) when `Shutdown` or `Stop` cancelled it, `ErrConnectionClosed` when `Server.CloseConnection` did, and an error matching `ErrConnectionEnded` (new) for any other end of the connection (the client left, a read or write failed or timed out, a malformed request or `ErrProtocolError` closed it, a callback called `runtime.Goexit`), wrapping the error that ended it where there is one (`io.EOF`, `ErrCallbackExited`). The cause is the first event.
- `DecisionEnded(ctx) error`: `ErrServerStopped` or `ErrConnectionClosed` once the server stopped or the connection was closed, nil otherwise, also after the client left. It reports the state when called, so a handler that decides something itself refuses a decision that returns after a stop, also when its client had left before (a cause keeps the first event). It does not allocate.

### Fixed

- A connection closed by `CloseConnection` before its goroutine had made its context now starts with that context cancelled (cause `ErrConnectionClosed`), as `CloseConnection` documents ("the connection's context is cancelled ... at once"). Up to v1.24.1 the context of such a connection was not cancelled; its socket was closed and nothing of it was served, so no handler saw the difference.

`ctx.Err()` is `context.Canceled` in every case, as before. The close reasons and their errors reported to `ConnectionCloseMetrics` and `ServerConnectionMetrics` are unchanged. Without the new fields read, the request path allocates what it did in v1.24.1 (`TestServeRequest_AllocationBudgetUnset`: FC03 5, FC06 6, FC16 6 with go1.27.4).

### Tests

- Every request struct carries the connection's ID and the request's sequence number, all fifteen through the dispatch path; over `tcp` and `tcp+tls` the pair a handler sees equals the one of the `Authorizer`'s decision and of the PDU exchange of the same request.
- The cause and `DecisionEnded` over `tcp` and `tcp+tls`: a stop, a `CloseConnection`, a client that left, and a client that left before the server stopped (cause `ErrConnectionEnded`, `DecisionEnded` `ErrServerStopped`); the authorizers' context on a stop and on a `CloseConnection`; a connection the `ConnectionAuthorizer` refused; the server closing after `ErrProtocolError` and after a handler's `runtime.Goexit`; a response that cannot be written after the handler closed its own connection; a connection closed before its context existed. Go-modbus has no RTU or ASCII server: handlers run on `tcp` and `tcp+tls` only.

### Documentation

- API.md § 3.3 (why the context ended, request identity), § 3.4 to 3.7; ERRORS.md (`ErrServerStopped`, `ErrConnectionEnded`); OBSERVABILITY.md (a handler's facts joined by key); SECURITY.md (a decision in a handler); LIMITATIONS.md (a cause is the first event); docs/FEATURE-STATUS.md at v1.25.0.

---

## v1.24.1

**Date:** 2026-11-30
**Previous release:** v1.24.0

Builds the bundled `modbus-cli` on v1.24.0 and moves the release workflow to otfabric/.github v3.9.0. The library is unchanged from v1.24.0.

### Changed

- The bundled `modbus-cli` is built on go-modbus v1.24.0 (was v1.23.0). `modbus-cli` is a client: the fixes of v1.24.0 are in the server (decision points, connection close after a callback's `runtime.Goexit`, `CloseConnection`), and the client additions (`Config.ConfigureTLS`, `ClientInfo.MetricsExtensions`) are not exposed by the tool, so its flags, output and exit codes are unchanged.
- The Release workflow uses `go-package-release.yml` and `go-binary-release.yml` of otfabric/.github v3.9.0 (was v3.8.0), which refuses release notes marked as a draft.

---

## v1.24.0

**Date:** 2026-11-29
**Previous release:** v1.23.1

Closes what the policy 1.7 review of v1.23.1 found in the server's decision points and observations (SEC-R02, OBS-R02 of otfabric/engineering): a callback that ends its goroutine now releases its connection, a decision that comes back after the server stopped no longer grants, an application can end what a connection authorizer granted, add to the TLS configuration within what MBAPS requires, and learn which optional metrics interfaces were found. Nothing changes on the wire. The behaviour changes are listed under Breaking: each is a fix where the old behaviour granted after a stop or contradicted the documentation. Without the new settings the request path allocates what it did in v1.23.1.

### Added

- `Server.CloseConnection(ConnectionID) bool`: closes one served connection, the way an application ends what `ServerConfig.ConnectionAuthorizer` granted (for a certificate that was revoked or expired while the connection was open) or a client it no longer serves. A request still being decided is refused; the requests read but not dispatched are not handled. Reported as the new `CloseByApplication` with `ErrConnectionClosed`. False for an ID the server does not serve.
- `ServerConfig.ConfigureTLS` and `Config.ConfigureTLS` (also `TransportConfig.ConfigureTLS`), of the new `TLSConfigurer` interface with the adapter `TLSConfigurerFunc`: asked once, by `NewServer` or `New`, to add to the `tls.Config` the library builds for `tcp+tls` (suites, curves, `GetCertificate` or `GetClientCertificate` for rotation, `VerifyPeerCertificate`, `VerifyConnection`, a higher minimum version, another `ServerName` for the client). A result that removes what MBAPS requires is a configuration error: on the server a `ClientAuth` other than `RequireAndVerifyClientCert`, nil `ClientCAs`, `GetConfigForClient`, no certificate; on the client `InsecureSkipVerify`, nil `RootCAs`, an empty `ServerName`, no certificate; on both a version below TLS 1.2. So is the hook's own error, and setting it on another scheme. A hook can restrict whom the library trusts, never widen it.
- `Server.MetricsExtensions()` (`ServerMetricsExtensions`) and `ClientInfo.MetricsExtensions` (`ClientMetricsExtensions`): which optional extensions of `ServerConfig.Metrics` and `Config.Metrics` the library found by type assertion, one field per interface. A wrapper that does not forward them hides them; this is how to see it at run time.
- `CloseByApplication` (`"closed by application"`) and `CloseCallbackExited` (`"callback exited"`).
- `ErrDecisionEnded`, `ErrCallbackExited`, `ErrConnectionClosed`.

### Fixed

- A callback that called `runtime.Goexit` on a connection's goroutine (a handler method, an authorizer, a method of `Metrics`, `PDUTap`, the `Logger`) left the socket open and held the connection's `MaxClients` and `MaxClientsPerHost` slots until `Stop`; the request got no answer and no decision was reported, although `AuthorizationDecisionEvent.Failed` was documented for it. The connection is now closed and its slots released: the decision is reported `Failed` with `ErrCallbackExited`, the request in progress goes to `ServerMetrics.OnError` with it, and the close is reported as `CloseCallbackExited`. A `ConnectionAuthorizer` that exits refuses the connection (`RejectNotAuthorized`). An `AllowClient` that exits ended the accept loop without a word, so that the server accepted nobody more; the loop is restarted and the connection refused (`RejectNotAllowed`).
- After such a Goexit `OnConnectionClosed` and `ServerConnectionMetrics` reported Closed while the socket was still open, and `OnConnectionCloseReason` reported `CloseReason(0)` with a nil error, against "after the socket is closed" and "never nil". The socket is closed first and the reason is `CloseCallbackExited` with `ErrCallbackExited`.
- `ServerMetrics.OnRequest` was documented as called "immediately before the handler is invoked". It is called for every request read, before it is checked, authorized or handled, refused requests included, as the interface comment says; the method comment now says so, and that the duration of `OnResponse` and `OnError` runs from there.

### Breaking

Behaviour changes in a minor, as security fixes: each decision granted after the event that should have ended it (otfabric/engineering standards/api-design.md, ADR-0010). No exported identifier is removed or changed and no method is added to an existing interface.

- A `ServerConfig.Authorizer` decision that allows (returns nil) after `Stop` or `Shutdown`, or after `CloseConnection` of its connection, refuses: the request is not handled and not answered, and the decision is reported with `ErrDecisionEnded`. Up to v1.23.1 it was handled. An authorizer that itself calls `Stop` or `Shutdown` and then allows is refused too; up to v1.23.1 its request was handled. A client that disconnects does not end a decision: a request already read from it is still served, as before.
- A `ServerConfig.ConnectionAuthorizer` that allows after `Stop`, `Shutdown` or `CloseConnection` refuses the connection (`RejectNotAuthorized`, `ErrDecisionEnded` in `ServerConnectionEvent.Err`). Up to v1.23.1 a connection whose authorizer returned after a `Stop` from elsewhere was served.
- Requests already read from a connection but not yet dispatched when the server stops, or when the connection is closed with `CloseConnection`, are not dispatched. Up to v1.23.1 the next one was handled before the stop was noticed.

No option restores the old behaviour: it would not be safe, since each case served a request or a connection after the operator ended the server or the application ended the connection. An application that wants a request served returns its decision before it stops the server.

### Tests

- `runtime.Goexit` in a handler, the request authorizer, `ServerMetrics.OnRequest`, `OnConnectionOpened`, `AllowClient` and the connection authorizer, each with `MaxClients: 1`: the connection is closed, nothing reaches a handler, the close is reported once with a defined reason and the next client is served.
- Late decisions of both authorizers, queued requests after `Stop` and after `CloseConnection`, `CloseConnection` itself, a blocking `ConnectionAuthorizer` holding its slot and per-host count without being evicted, an `AllowClient` that allows after a shutdown.
- A refuse-all `Authorizer` over all 256 function codes, all 65536 FC08 sub-functions and all 256 FC43 MEI types: no request reaches a handler.
- `TestServeRequest_AllocationBudgetUnset`: allocations of the request path with nothing configured, pinned at the counts of v1.23.1 (FC03 5, FC06 6, FC16 6 with go1.27.4).
- `ConfigureTLS` on server and client: every refusal, and that the configuration the hook returns is the one each handshake uses.
- The accept loop after a Goexit in `AllowClient` when `AllowClient` called `Shutdown` first, when the report of the refusal calls `Shutdown`, and when a `Stop` began while `AllowClient` ran; a connection closed with `CloseConnection` after its handshake and before it is served is not served.
- The benchmark's no-op security observer implements the interfaces its comment names, asserted at compile time.

### Documentation

- For each decision point (`AllowClient`, `ConnectionAuthorizer`, `Authorizer`): what the peer holds while it runs, its context and what cancels it, which events end a pending decision, that it is supplemental to the library's checks, what it grants and how the grant ends, what a Goexit does. That changing an `AuthorizationRequest` changes nothing and that write values are not in it, and that `NewServer` copies `ServerConfig` (API.md, SECURITY.md, LIMITATIONS.md).
- OBSERVABILITY.md: a wrapper of `Metrics` must implement and forward every optional extension, with compile-time assertions in `examples/security_hooks`, `examples/server_metrics` and `examples/client_metrics`; the new close reasons; what each report says after a Goexit.
- LIMITATIONS.md: revocation is the application's (`ConfigureTLS` with `VerifyConnection`, `CloseConnection`), a connection is authorized once, a decision has no deadline of the library's.
- docs/FEATURE-STATUS.md at v1.24.0.

### Changed

- `.otfabric/policy.yaml` pins otfabric/engineering policy 1.7, and the Docs workflow runs otfabric-policy v1.7.0 (superseding otfabric/go-modbus#91).

---

## v1.23.1

**Date:** 2026-11-23
**Previous release:** v1.23.0

Moves the interop reference images to otfabric/modbus-interop v0.4.2 and builds the bundled `modbus-cli` on v1.23.0. The library is unchanged from v1.23.0.

### Changed

- The bundled `modbus-cli` is built on v1.23.0 (was v1.22.0).

### Tests

- Interop runs against modbus-interop v0.4.2 (was v0.4.1), pinned by the multi-arch index digests of its release manifest in `interop/harness.go`, the Makefile and the Interop workflow. The images are built from the same upstream versions as v0.4.1 (libmodbus v3.2.0, PyModbus 3.16.1, digitalpetri/modbus 2.1.6, NModbus 3.0.83, tokio-modbus 0.17.0, j2mod 3.4.0, jsmodbus 5.0.0, modbus-esp8266 4.1.1) and the container contract is still 1.2; v0.4.2 changes only how modbus-interop checks and publishes its pins.

### Documentation

- README and INTEROPERABILITY.md name modbus-interop v0.4.2, and INTEROPERABILITY.md links its COMPATIBILITY.md at v0.4.2.
- docs/FEATURE-STATUS.md was still at v1.16.0. It now names v1.23.1 and modbus-interop v0.4.2, lists j2mod, jsmodbus, modbus-esp8266 and modbus4j as independent peers over Modbus TCP and, for the client, over RTU over TCP and Modbus UDP, and has rows for the function code allowlist, the opt-in server hardening, request and connection authorization, security observability and connection identity.

---

## v1.23.0

**Date:** 2026-11-23
**Previous release:** v1.22.0

Closes the gaps an external review of v1.22.0 found in the server's security integration surface: a post-verification hook for mutual TLS, an event for every authorization decision, and a per-request key that joins a decision to its PDU record. All of it is additive and opt-in: no exported identifier is removed or changed, no method is added to an existing interface, and without the new settings the server behaves as before, apart from the new fields being filled in. Nothing changes on the wire. The library still reports facts and enforces what the application configures: no event dispatcher, schema, severities, detection rules or exporter. It also fixes RTU responses whose length is not in their header, which a client that ran late could cut short (under Fixed).

### Added

- `ServerConfig.ConnectionAuthorizer` (`ConnectionAuthorizer`, `ConnectionAuthorizerFunc`): asked once for every `tcp+tls` connection whose handshake completed and whose client chain was verified, after `TLSHandshakeMetrics.OnTLSHandshake` and before the connection is opened or any request read, with the connection's context and the handshake's `TLSHandshakeInfo` (peer certificates, verified chains, role, `RoleErr`, addresses, `ConnectionID`), parsed afresh for the call. An error refuses the connection: it is closed, logged at warning level and reported to `ConnectionMetrics.OnConnectionRejected` and `ServerConnectionMetrics` as the new `RejectNotAuthorized`, never as opened or closed. An authorizer that does not return normally refuses the connection (fail closed). It may call `Stop` or `Shutdown`; the connection is then closed unserved and nothing more is reported for it. The connection keeps its `MaxClients` slot while the authorizer runs. Setting it on a `tcp` server is a configuration error.
- `RejectNotAuthorized` (`String`: `"not authorized"`). For it `ServerConnectionEvent.Err` matches `ErrNotAuthorized` and wraps the authorizer's error, and `Role`/`RoleErr` are set.
- `TLSHandshakeInfo.VerifiedChains`: the chains crypto/tls verified, leaf first and root last, as copies (server and client).
- `AuthorizationDecisionMetrics` with `AuthorizationDecisionEvent`: every decision of `ServerConfig.Authorizer`, allowed or refused, with a copy of the `AuthorizationRequest` taken before the call, the refusal error, whether the authorizer did not return normally (`Failed`) and the exception decided. It runs right after the authorizer, before the handler or `ServerMetrics.OnError`; `OnError` still carries no `ConnectionID`, which is why the event exists.
- `RequestSeq` (the request's position on its connection, from 1, served, refused and malformed requests alike) on `AuthorizationRequest`, `ServerPDUExchange` and `ProtocolViolation` (0 for an MBAP header that could not be framed), and `TransactionID` (the request's MBAP transaction ID) on `AuthorizationRequest` and `ServerPDUExchange`. (`ConnectionID`, `RequestSeq`) identifies one request in the process and joins its decision, PDU record and violation; like `ConnectionID`, neither is a metric label.

### Fixed

- RTU (`rtu`, `rtuovertcp`, `rtuoverudp`): an FC43/14 Read Device Identification response is read by its structure (section 6.21: the Number Of Objects, then each object's id and length), not until the line falls quiet for t3.5. Up to v1.22.0 a client goroutine that ran more than t3.5 late inside the frame took the bytes it had for the whole frame and reported `ErrBadCRC`, because a read whose deadline has already passed reports a timeout even when bytes are waiting. t3.5 is 1.75 ms on the tunnelled framings, so a loaded host (a CI runner under the race detector) was enough. A frame that ends early is `ErrShortFrame` and one whose objects run past the 256 bytes of an RTU frame is `ErrProtocolError`, as for the other function codes.
- RTU: FC08 responses, and FC43 responses of other MEI types, are still delimited by t3.5 of silence, since their length is not in the frame; a timeout now ends the frame only when a second read, with a fresh deadline, finds no byte either. Each such response takes up to one t3.5 longer to complete.

### Changed

- `examples/security_hooks` is one tcp+tls flow on an in-memory throw-away PKI: verified identity and `ConnectionID`, a connection authorizer that pins a CA and keeps a revocation list, the request decisions, the PDU and violation records joined by `RequestSeq`, and the connection's close, each turned into an application-owned audit event and delivered without blocking, with a drop count. It runs without certificate files; its test checks the trail.
- `ConnectionMetrics.OnConnectionRejected` and `ServerConnectionRejected` run on the connection's goroutine for `RejectNotAuthorized` (on the accept loop for the other reasons, as before).
- The callbacks that may call `Stop` or `Shutdown`, and the guarded calls, now include `ConnectionAuthorizer` and `AuthorizationDecisionMetrics`, with the same guarantees as the others.
- The bundled `modbus-cli` is built on v1.22.0 (was v1.20.0).

### Documentation

- API.md (§ 3.1 the new field, § 3.6 the correlation fields and their scope, new § 3.7 "Connection authorization", § 6 `AuthorizationDecisionMetrics`, `RejectNotAuthorized`, `VerifiedChains`, the struct listings), ERRORS.md (`ErrNotAuthorized` for a refused connection, the decision's `Err`), OBSERVABILITY.md (the new interface, the callback order, "Per-request correlation"), SECURITY.md ("Connection Authorization", "Audit Records"), LIMITATIONS.md, README.md examples, docs/api. LIMITATIONS.md: RTU FC08 and the MEI types other than Read Device Identification still end at t3.5 of silence.

### Tests

- `server_connection_authorizer_test.go`: an allowed connection (order handshake, authorizer, opened; the verified facts and chains), a refused one (`RejectNotAuthorized` on both interfaces, the error matching `ErrNotAuthorized` and wrapping the authorizer's, no open or close, the slot freed, the handler not called), a panicking authorizer failing closed, `Stop` from the authorizer for an allow and a refusal, `Shutdown` from `OnConnectionRejected` and from `OnServerConnection` for the refusal, the info being the authorizer's copy, concurrent allowed and refused connections under `-race`, the configuration error on `tcp`.
- `server_authorization_decision_test.go`: allowed and refused decisions with their inputs and their order against `OnRequest`, `OnResponse`, `OnError` and the PDU tap, joined to the exchanges by `ConnectionID`, `RequestSeq` and a repeated transaction ID; a silent refusal; a failed authorizer; the event's request a snapshot taken before the authorizer changed it; a panicking decision callback; `Stop` from it, allowed and refused; `ProtocolViolation.RequestSeq` equal to its exchange's, and 0 for an unframable header; per-connection sequences without gaps across concurrent connections under `-race`.
- Existing payload tests check the new fields instead of ignoring them; `TestRejectReason_String` covers `RejectPerHostLimit` and `RejectNotAuthorized`.
- A link that reports a timeout while bytes are waiting, at every read of a frame in turn, for FC43/14 (with and without objects), another MEI type and FC08; FC43/14 frames cut short, oversized, corrupted, followed by more bytes, and interrupted while in flight; FC43/14 seeds with several objects and with another MEI type in `FuzzHostileRTUResponse`.
- Chaos soak (`TestChaosMonkey`, the nightly `make soak`): a scenario that corrupts unit IDs in both directions accepts Illegal Function. The proxy could corrupt the unit of a request, which the test device answers with Illegal Function, and then corrupt the unit of that answer back to the one requested; the client then holds a well-formed exception for its own request, which it cannot tell apart. The nightly run of 2026-11-23 failed on it (seed 2272165658, which now passes).

---

## v1.22.0

**Date:** 2026-11-23
**Previous release:** v1.21.0

Connection identity and connection lifecycle observability, completing the observability foundation of v1.21.0. Every transport connection of a client or a server has an opaque `ConnectionID` that is the same in every structured report about it, and two new optional interfaces report each connection's lifecycle as typed events: on the server, rejected, opened and closed; on the client, single or pooled, dialled, discarded after a failure and closed at shutdown. The callbacks are opt-in; the `ConnectionID` is always allocated and filled in on the existing report structs, whether or not a callback is implemented. No exported identifier is removed or changed, no method is added to an existing interface, and the positional callbacks (`ConnectionMetrics`, `ConnectionLifecycleMetrics`, `ConnectionCloseMetrics`, `AttemptMetrics`) keep their signatures and are still called as before. Nothing changes on the wire. The library still reports facts only: no event dispatcher, schema, severities or exporter.

### Added

- `ConnectionID` (`String`): an identifier allocated once per transport connection (TCP, TLS, UDP socket, serial port) before a client dials it or when a server accepts it, kept for the connection's life. Failed dials, rejected connections and failed TLS handshakes have one too. Identifiers come from one counter per process, starting at 1, and are never reused while the process runs; 0 means no connection. They are not stable across restarts and not shared by the two ends of a connection. Not meant as a metric label: every connection has a new one.
- `ConnectionID` fields on `TLSHandshakeInfo` (server and client), `ProtocolViolation`, `AuthorizationRequest`, `ServerPDUExchange`, `PDUExchange` and `ResponseAnomaly`.
- `ServerConnectionMetrics` with `ServerConnectionEvent` and `ServerConnectionEventKind` (`ServerConnectionRejected`, `ServerConnectionOpened`, `ServerConnectionClosed`): the detailed lifecycle of a tcp or tcp+tls server connection, with its `ConnectionID`, addresses, role, `RoleErr`, reject or close reason, error and age. Called at the same points as `OnConnectionRejected`, `OnConnectionOpened` and `OnConnectionCloseReason`, right after them.
- `ClientConnectionMetrics` with `ClientConnectionEvent`, `ClientConnectionEventKind` (`ClientConnectionDialed`, `ClientConnectionDiscarded`, `ClientConnectionClosed`), `ConnectionOrigin` (`ConnectionOriginOpen`, `ConnectionOriginOnDemand`, `ConnectionOriginRedial`) and `DiscardReason` (`DiscardTransportError`, `DiscardSuspectResponse`, `DiscardRetry`, `DiscardOpenFailed`). It reports every dial of the single connection and of the pool (Open and pre-warm, on demand, re-dial), with target, duration and error; every connection closed because of a failure, with the reason and error; and every connection closed by the client's shutdown as `Closed`, kept apart from failure-driven discards. Every successfully dialled connection ends with exactly one `Discarded` or `Closed` once the client is closed. No event pairs an old connection with its replacement: the pool has no such relationship to prove. The callback may call `Close`: the connections a `Close` closes are reported once it has closed them all, so a `Close` called from the callback returns at once instead of waiting for itself.
- `String` methods for the new enums: `"rejected"`, `"opened"`, `"closed"`; `"dialed"`, `"discarded"`, `"closed"`; `"open"`, `"on demand"`, `"redial"`; `"transport error"`, `"suspect response"`, `"retry"`, `"open failed"`.
- `examples/client_metrics` and `examples/server_metrics` implement the new interfaces, counting by kind and reason and keeping the `ConnectionID` for a log line.

### Changed

- None of the existing callbacks changes: same signatures, same points, same order. The new interfaces are found by type assertion once, in `New` and `NewServer`; the new events are emitted with none of the client's or server's locks held, are guarded like the other callbacks (a callback that does not return normally is logged and the library goes on) and, on the server, end with a `Shutdown` or `Stop` called from one of the connection's callbacks.

### Documentation

- API.md (§ 6 "Connection identity and lifecycle", the new fields in the struct listings and the callback table), OBSERVABILITY.md (the interfaces, the uniqueness scope of `ConnectionID`, why it is not a metric label), LIMITATIONS.md ("Connection IDs are per process", "No replacement pairs"; the "No connection ID" item is gone), docs/api.

### Tests

- `internal/session/conn_test.go`: the event stream of the single connection (Open, discard after a transport error, re-dial, close) and the identifier the dial's context carries; `DiscardRetry` and `DiscardSuspectResponse`; a failed re-dial; pre-warming, and a pre-warm failure discarding the connections already made; pool exhaustion (no dial while every connection is in use, the waiter reusing the released one, a discard replaced on demand); cancelled dials, single and pooled; concurrent failures and retries with `Close` racing in-flight requests, each dialled connection ending exactly once; a dial completing after `Close`, and an `Open` losing to `Close`, both reported closed; `Pool.Execute`. Run with `-race`.
- `connection_metrics_test.go`: one tcp+tls connection carrying the same `ConnectionID` through the server's handshake, open, authorizations, PDU tap and close, and the client's dial, handshake, PDU tap and close, the two ends with different identifiers; rejected connections (MaxClients, an eviction whose identifier is that of its failed handshake, AllowClient); panicking callbacks on both sides; `Stop` from `OnServerConnection`; a pooled client's pre-warm and on-demand dials and closes, and a failed dial; the enum names. `internal/connid`: uniqueness under concurrency.
- Existing payload tests compare the new `ConnectionID` fields instead of ignoring them.

---

## v1.21.0

**Date:** 2026-11-23
**Previous release:** v1.20.0

Provider-agnostic security observability and opt-in server hardening. Optional interfaces on the existing `Metrics` values report TLS handshakes, accept errors, protocol violations and client-side response anomalies; new `ServerConfig` fields bound connections per host, the wait for a first request and the time a request takes to arrive, and an optional authorizer decides which requests reach the handlers. All new observability hooks, authorization controls and hardening settings are opt-in and preserve existing behaviour when not used. The one unconditional behaviour change is stricter validation of malformed Modbus Role extensions on tcp+tls (bytes after the UTF8String now make the role invalid), listed under Changed. No exported identifier is removed or changed; no method is added to an existing interface. The library reports facts and enforces what the application configures; it has no detection rules, severities, event schema or monitoring-product dependency, and nothing here is a claim of conformance or certification.

### Added

- `TLSHandshakeMetrics` (server and client) with `TLSHandshakeInfo`: the outcome of every `tcp+tls` handshake, failed, timed-out and evicted ones included, with addresses, duration, negotiated version and cipher suite, SNI, copies of the peer's certificates, whether they were verified, and on the server the client's role and `RoleErr`.
- `ErrInvalidRole`: wrapped in `TLSHandshakeInfo.RoleErr` for a client certificate whose Modbus Role extension the server cannot use (more than one, or not exactly one DER UTF8String), so that it can be told from a certificate without a role. Such a client is served with no role.
- `AcceptErrorMetrics` (server): every failed `Accept` and the wait before the next attempt, which was only logged.
- `ProtocolViolationMetrics` (server) with `ProtocolViolation`: requests that break the framing or the structure of their function code (an MBAP length outside 2–254 or a protocol ID other than 0, a PDU of the wrong length, contradicting fields, an exception function code), with the MBAP header as received, the exception answered and whether the connection is closed. Ordinary refusals (unserved function code, value out of range, handler errors) are not violations.
- `ResponseAnomalyMetrics` (client) with `ResponseAnomaly` and `ResponseAnomalyKind` (`AnomalyTransactionID`, `AnomalyProtocolID`, `AnomalyDiscarded`): MBAP frames the client skipped and stale bytes the serial framings discarded, which do not show in a request's outcome.
- `ServerConfig.MaxClientsPerHost`: connections at once from one IP address, handshaking ones included; one beyond it is refused at accept and reported as `RejectPerHostLimit`.
- `ServerConfig.FirstRequestTimeout`: the idle timeout until the first complete request; reported as `CloseFirstRequestTimeout`.
- `ServerConfig.FrameTimeout`: the time a request may take from its first byte to its last; reported as `CloseFrameTimeout`.
- `ServerConfig.Authorizer` (`RequestAuthorizer`, `RequestAuthorizerFunc`, `AuthorizationRequest`, `RequestAccess`): asked about every request right before a handler serves it, with the client's address, role and `ClientRoleErr` (an unusable role extension, as `TLSHandshakeInfo.RoleErr` reports it; nil without one), unit, function code, access kind and the addresses, quantities or file records touched. A refused request never reaches the handler and is answered with Illegal Function (01, V1.1b3 section 7, "not an allowable action for the server"), the exception error the authorizer returned, or nothing for `ErrNoResponse`; an authorizer that panics refuses with Server Device Failure. `ServerMetrics.OnError` receives an error matching the new `ErrNotAuthorized`.
- `RejectPerHostLimit`, `CloseFirstRequestTimeout` and `CloseFrameTimeout`, with `String` names `"per-host limit"`, `"first request timeout"` and `"frame timeout"`.
- `examples/security_hooks`: a server forwarding these facts to an application-owned channel without blocking, with a role-based authorizer that refuses writes and state-changing FC08 sub-functions, and the hardening settings.
- `examples/client_metrics` and `examples/server_metrics`: every client and server observation interface, the ones that predate this release included, as non-blocking counters, with `Config.PDUTap` and `ServerConfig.PDUTap`. Each runs on loopback without a device and has a test.

### Changed

- Server, tcp+tls: a Modbus Role extension with bytes after its UTF8String is invalid: the client is served with no role, and `RoleErr` wraps `ErrInvalidRole`. Up to v1.20.0 the bytes were ignored and the role was served. The extension value is the DER encoding of one value (RFC 5280 section 4.1).
- `AttemptMetrics.OnAttempt` documentation: `err` is the error of the exchange on the link, nil for any response frame received (an exception response included); the call's error goes to `ClientMetrics.OnError`. Behaviour unchanged.
- The bundled `modbus-cli` is built on v1.20.0 (was v1.17.0).
- None of the new settings has a default; the new interfaces are found by type assertion once, in `New` and `NewServer`. Without them nothing changes, on the wire or in the callbacks already reported, apart from the role validation above.
- Server: `Stop` and `Shutdown` may be called from the new callbacks and from the authorizer, with the same guarantees as from the existing ones; no callback runs once they returned.

### Documentation

- API.md (§ 3.1 `ServerConfig`, new § 3.6 "Request authorization", § 4 sentinels, § 6 the new interfaces and constants), ERRORS.md, OBSERVABILITY.md (new "Security-relevant facts": what is reported where, correlation by address, callback order, cost), SECURITY.md ("Opt-in Server Hardening", "Request Authorization", "What the Library Is Not"), LIMITATIONS.md, README.md examples.

### Tests

- `security_metrics_test.go`: TLS handshakes completed, failed, timed out, with an invalid role, from a client, with certificate copies, a panicking callback and `Stop` from one; protocol violations by kind and their absence for ordinary refusals; accept errors (`testing/synctest`) and `Stop` from that callback; skipped MBAP frames on a scripted connection, and a panicking anomaly hook that leaves the request's result unchanged; a panicking accept hook; a handshake that could not be started; certificate copies, an encoding that does not parse left out. `internal/transport/anomaly_test.go`: discarded serial bytes. `internal/transport/tcp_security_test.go`: the MBAP header read with a frame-start function (in one read, the first byte alone, after an empty read, a byte with an error), the connection closing or resetting before and inside the header, the last header that could not be framed, a skipped transaction ID reported for its request.
- `server_authorization_test.go`: `ClientRoleErr` for plain tcp, a valid role, no role and an unusable role, the same for both requests of a connection, never refusing on its own, the handlers' `ClientRole` unchanged. `metrics_attempt_test.go`: an exception response, and a response for another unit, are one `OnAttempt` with `err` nil and one `OnError` with the call's error.
- `server_dispatch_test.go`: a Modbus Role extension with bytes after its UTF8String, and with two values, is `ErrInvalidRole`.
- `examples/security_hooks`: the example's policy, which refuses the FC08 sub-functions that change the device's state (0x01, 0x03, 0x04, 0x0A, 0x14), reserved ones and broadcast changes to clients without the operator role.
- `server_hardening_test.go`: the per-host limit, also while handshaking and under churn; the first-request and frame timeouts, also while a request is served and against each other; defaults off; negative values rejected.
- `server_authorization_test.go`: the authorizer asked once for every served request and never for those the server answers itself, the request fields per function code, a refusal never reaching the handler, the answers per error kind, a panicking authorizer, `Stop` from it, decisions by role.
- `bench_security_test.go`: `BenchmarkSecurityHooks`, a loopback FC03 round trip with the hooks, the authorizer and the hardening settings absent and present.

---

## v1.20.0

**Date:** 2026-11-23
**Previous release:** v1.19.0

Conformance hardening against the MODBUS Application Protocol Specification V1.1b3: the server answers a request PDU of the wrong length with exception 3 before it closes the connection, rejects the wrong MBAP length of a fixed-size request as soon as it reads the function code, and answers a well-framed request with bad values without closing it; FC08, FC12, FC17, FC20 and FC43 send and accept what their clauses define. No exported identifier is removed or changed; one method is added. Behaviour changes are listed under Changed; each follows a clause of the specification named there. Agreement with the clauses and worked examples named here is not a claim of conformance or certification.

### Added

- `ReportServerIDResponse.RunIndicator(serverIDLen int) (on, ok bool)`: reads the run indicator of an FC17 response at the offset after a Server ID whose length the caller knows from the device's documentation (V1.1b3 section 6.13). `ok` is false when `Data` is too short or the byte is neither `0x00` nor `0xFF`.
- `modbus-cli devid[:basic|regular|extended|<object id>]` (alias `deviceId`): reads the device identification (FC43/14) and prints the conformity level and one line per object; with `--json`, one `deviceId` record and one `deviceIdObject` record per object, the object id under `object`.

### Changed

- Server: a request PDU whose length disagrees with its function code or byte count (FC01..06, FC22, FC24 and FC43/14 shorter or longer than their fixed length; FC07, FC11, FC12 and FC17 with any data; FC08 without a whole sub-function; FC15, FC16, FC23, FC20 and FC21 without their byte count, or with data shorter or longer than it) is answered with exception 3, Illegal Data Value (V1.1b3 section 7: "a fault in the structure of the remainder of a complex request, such as that the implied length is incorrect"), and the connection is then closed (`CloseProtocolError`): on Modbus TCP such a PDU cannot be told from a wrong MBAP length, so the stream may be out of step. Nothing read after it is served. The exception is a best effort: the server half-closes and discards what the client still sends for up to 100 ms before it closes. Up to v1.19.0 such a request closed the connection without an answer, and FC07, FC11 and FC12 ignored their data. `ServerMetrics.OnError` receives an error that matches both `ErrIllegalDataValue` and `ErrProtocolError`.
- Server: for the function codes whose requests have a fixed size (FC01..07, FC11, FC12, FC17, FC22, FC24) the MBAP length is checked as soon as the function code is read: a request whose MBAP length disagrees is answered as above without waiting for, or taking from the next request, the bytes the length announces. A request whose framing is consistent but whose values are not (a quantity, a byte count that is not the one the quantity asks for while the data matches it, an FC21 sub-request that overruns the byte count, FC08 data of odd length) is answered with its exception and the connection kept. FC15, FC16 and FC23 check their data against their own byte count first, before the quantity and the address range.
- Server: a request whose function code has the exception bit set (`0x80`..`0xFF`) is not answered, and the connection is kept. Up to v1.19.0 it was answered with exception 1 under the request's own function code (the code with `0x80` OR-ed in is the same code), which reads as an exception response to the function code `0x80` below it. `ServerMetrics.OnError` still receives an error that matches `ErrIllegalFunction`; `ServerPDUTap` reports `Response` nil.
- A handler that returns `ErrProtocolError` itself still closes the connection, as before. The warning logged when the server closes a connection on a protocol error keeps the text `protocol error, closing link` and now names the function code and the reason.
- Client, FC08: `DiagnosticRegister` and `BusMessageCount` send the data field `00 00` of section 6.8.1 (`08 00 02 00 00`, `08 00 0B 00 00`); up to v1.19.0 they sent `08 00 02` and `08 00 0B`, which a strict device rejects. `DiagnosticLoopback`, `DiagnosticClearCounters` and `DiagnosticClearOverrunCounterAndFlag` check that the response data is the echo of the request data and return a `*ProtocolError` otherwise; up to v1.19.0 any data was accepted. The generic `Diagnostics` still passes the response data through.
- Client, FC08: `Diagnostics` with data of odd length is a `*ParameterError` and nothing is sent (section 6.8: "N x 2 Bytes").
- Server, FC08: a request whose data has an odd length is answered with exception 3 without calling the handler; handler data of odd length is answered with exception 4 and logged.
- Server, FC17: a `ReportServerIDHandler` that returns no data is answered with exception 4, since a response with Byte Count 0 has no room for the mandatory run indicator (section 6.13); up to v1.19.0 `11 00` was sent.
- Client, FC12: a response byte count above 70 (6 + 64 event bytes, section 6.10) is a `*ProtocolError`.
- Server, FC12: a `CommEventLogHandler` that returns more than 64 event bytes is answered with exception 4 (section 6.10: 0-64 bytes); up to v1.19.0 up to 249 were sent. The events are never truncated.
- Client, FC20: `ReadFileRecords` refuses, with a `*ParameterError` and before anything is sent, sub-requests whose response would exceed the 0xF5-byte response data length (section 6.14): more than 121 registers for one sub-request (`Param` `"RecordLength"`), or a sum of 2 + 2*RecordLength over the sub-requests above 0xF5 (`Param` `"requests"`). Up to v1.19.0 they were sent and a conforming server answered with exception 3.
- Server, FC43/14: only the conformity levels of section 6.21 are sent (0x01–0x03, 0x81–0x83); a handler `ConformityLevel` other than those and 0 (derive) is answered with exception 4. A stream request is served at the lower of its category and the device's level, under the request's ReadDevId code; up to v1.19.0 objects above the level were served. Individual access to a stream-only level is exception 3, and to an object above the level exception 2.
- Server, FC43/14: handler objects with a duplicate object ID, or an object longer than 244 bytes, are answered with exception 4 for every request, before any page is built; up to v1.19.0 duplicates were sent, and could make a page name its own start as Next Object ID.
- Client, FC43/14: a response whose ReadDevId code is above the request's, or not a stream code (1..3) for a stream request, is a `*ProtocolError`; for individual access the code must be 04 and the response must carry exactly the requested object (Number Of Objects 1). A lower stream code, which section 6.21 does not allow ("Same as request ReadDevId code") but a device answering at its own level may send, is still accepted and reported in `Category`, as up to v1.19.0.
- Client: `ProbeFunction` reports `ProbeException` only for a well-formed exception to the probed function code (code plus 0x80, one byte, 0x01..0x0B); any other exception-shaped response is `ProbeValidationFailed`. Before, an exception to another function code was reported as an exception of the probed one.

### Documentation

- INTEROPERABILITY.md "How the server treats a request" (the table and the reasoning for exception 3 and for closing on a truncated PDU; FC43 levels and categories; the client's response checks; the worked examples replayed), API.md (server handlers, `CloseProtocolError`, `ServerPDUTap`, FC08, FC12, FC17, FC20, FC43, `ProbeFunction`, FC01/FC02 padding bits), ERRORS.md, LIMITATIONS.md, OBSERVABILITY.md, the `CloseProtocolError` and `ServerPDUExchange.Response` comments.

### Tests

- `server_pdu_errors_test.go`: how the server's request errors classify with `errors.Is`; the fixed-length table against the handlers; on one TCP connection, requests with value errors each followed by a valid FC03 that is served; PDU length errors of every function code answered with exception 3 and then closed with `CloseProtocolError`; MBAP lengths that overcount and undercount fixed-size requests, with and without a request behind them, answered at once, with Illegal Function first for an unserved function code, and nothing behind them served; a pipeline in which the requests before a bad one are served and none after it; full pipelines of `serverPipelineDepth` valid requests on one connection; no goroutine left after such closes; a request that arrives while the server drains such a connection, from a client that keeps it open, not keeping it open; MBAP lengths 0, 1, 255 and 0xFFFF, a bad protocol identifier and a frame cut short closing the connection without a wait; all 256 function codes, with and without data, never answered under a function code other than the request's or the request's plus `0x80`. `internal/transport`: the early length check of `ReadFrame`, which leaves the rest of the stream unread.
- `hostile_server_test.go`, `conformance_adversarial_test.go`, `server_functions_test.go`, `server_dispatch_test.go`, `server_close_reason_test.go`, `server_tap_test.go`: PDU length errors expect exception 3 followed by the close; value errors expect the exception and a connection a following FC03 is served on; exception-bit function codes expect no answer and a usable connection. The chaos fault matrix expects exception 3 for a corrupted request length that still frames, and one failed request after it. `FuzzServerRequest` and `FuzzServerFunctions` accept an unanswered exception-bit request on an open connection, and only that.
- `client_diagnostics_conformance_test.go`: the request PDU of every FC08 wrapper byte for byte; echo checks of the loopback and the two clear wrappers; odd request data refused before sending; server odd request and handler data; the section 6.8.2 example; FC17 server results (empty, 1, 251, 252 bytes) and client run indicator; FC12 client byte counts 0, 64, 65 and 180 event bytes.
- `fc43_conformance_test.go`: all 256 handler conformity levels with every ReadDevId code; ReadDevId code × level × basic, regular and extended object sets, stream and individual; stream start beyond the served category restarting at 0; duplicate object IDs within a page, across a page boundary and outside the category; 244- and 245-byte objects; pagination followed from object 0 over empty, 256-object, large-value and unsorted sets; client request bytes; response ReadDevId code, object ID and count checks; the worked examples of section 6.21; a server–client round trip.
- `client_file_conformance_test.go`: FC20 response sizes (121 ok; 122, 125, 65535 refused; sums of 244 ok and 246 refused), nothing on the wire for a refused request; record 0x270F accepted and 0x2710 and file 0 refused for FC20 and FC21; the section 6.14 example.
- `server_commeventlog_test.go`: 0, 1, 63, 64 event bytes answered, 65, 249 and 1000 answered with exception 4; the section 6.10 example.
- `client_probe_exception_test.go`: `ProbeFunction` for an exception to another FC, with two bytes, with none, with code 0x00 and 0xFF; FC01/FC02 padding bits set (ignored) and byte counts too large or too small.
- `spec_examples_test.go`: the worked examples of sections 6.1–6.6, 6.11, 6.12, 6.16, 6.17 and 6.18, client request bytes and server response bytes.

---

## v1.19.0

**Date:** 2026-11-18
**Previous release:** v1.18.0

The server says why it closed a connection and can tap the raw PDUs of every request it serves, for gateways and SCADA front ends that need an audit trail or need to tell a client that left from one that timed out. No exported identifier is removed or changed, and no default changes: a server without `ServerConfig.PDUTap` and without a `ConnectionCloseMetrics` behaves as in v1.18.0.

### Added

- `ConnectionCloseMetrics` (optional, on `ServerConfig.Metrics`): `OnConnectionCloseReason(addr, reason, err)` once for every `tcp` or `tcp+tls` connection the server served, right after `OnConnectionClosed`, with a `CloseReason` and the error that ended the connection: `CloseClientClosed` (`io.EOF`, or `io.ErrUnexpectedEOF` mid-request), `CloseIdleTimeout` (`os.ErrDeadlineExceeded`), `CloseMalformedFrame` (`ErrInvalidMBAPLength`, `ErrUnknownProtocolID`), `CloseProtocolError` (`ErrProtocolError`), `CloseWriteFailed`, `CloseReadFailed` (a reset, for example) and `CloseServerStopped`. When causes race, the first one the server saw is reported. Up to v1.18.0 these causes were only logged. `CloseReason` has a `String` method.
- `ServerConfig.PDUTap`, a `ServerPDUTap` (`OnServerPDU(ctx, ServerPDUExchange)`; `ServerPDUTapFunc` adapts a function): the request PDU and the response PDU the server answers with, for every request read from a connection, with the client's address and role, the unit id, the time the request was read and the time its answer was decided. The server's own exceptions are reported; `Response` is nil when nothing is sent (`ErrNoResponse`, a protocol error). The slices are copies owned by the tap, made only when a tap is set.
- A panic in either is logged with its stack: the connection is closed as it would have been, and the response is sent as if the tap had returned. `Stop` and `Shutdown` may be called from either, with the same rules as from the other callbacks.

### Documentation

- API.md § 3.1 and § 6 (`ConnectionCloseMetrics`, `ServerPDUTap`) and § 13 (ownership of the tapped slices), OBSERVABILITY.md, SECURITY.md (what a tap records), LIMITATIONS.md (handshake failures are not reported as closes; the tap reports the answer before it is written), README.

### Tests

- `server_close_reason_test.go`: each reason from a real connection (client close, close in the middle of a request, idle timeout, both malformed MBAP headers, a protocol error, a reset, `Stop`, a `tcp+tls` client close), a failed TLS handshake not reported, the reason right after the close, `Stop` from `OnConnectionClosed` ending the reports, a panicking `OnConnectionCloseReason`, `CloseReason.String`, the error classification table and the first cause winning.
- `server_tap_test.go`: the exchange of a read (bytes, address, role, times, context), order on a pipelined connection, the server's Illegal Function answer, `ErrNoResponse` and a protocol error with no response, copies the tap may change without changing the response, a panicking tap, `Stop` from the tap and from a handler (nothing tapped or written after it), the role and address on `tcp+tls`.

---

## v1.18.0

**Date:** 2026-11-18
**Previous release:** v1.17.0

The server can refuse a client by its address as soon as it is accepted, and report the connections it starts and stops serving. Contributed by MatthewReed303 ([#74](https://github.com/otfabric/go-modbus/pull/74)). No exported identifier is removed or changed, and no default changes: a server without `AllowClient` and without a `ConnectionLifecycleMetrics` behaves as in v1.17.0.

### Added

- `ServerConfig.AllowClient`, a `ClientFilter` (`AllowClient(remote net.Addr) bool`; `ClientFilterFunc` adapts a function): asked about every `tcp` and `tcp+tls` connection as soon as it is accepted. `false` closes the connection before anything is read from it, logs it at warning level and reports it to `ConnectionMetrics.OnConnectionRejected` with the new `RejectNotAllowed` (`"not allowed"`); a refused connection takes no `MaxClients` slot. It runs on the accept loop. A panic in it is logged with its stack and refuses the connection.
- `ClientFilter` is an interface, not a function type, so `ServerConfig` stays comparable with `==` (gorelease). A `ServerConfig` holding a `ClientFilterFunc` panics when compared, as two functions would.
- `ConnectionLifecycleMetrics` (optional, on `ServerConfig.Metrics`): `OnConnectionOpened(addr, role)` when the server starts serving a connection (on `tcp+tls`, after the handshake; `role` empty on `tcp`) and `OnConnectionClosed(addr)` once when it stops serving it. A panic in either is logged and the connection is served as usual.
- `Server.Addr()`: the address the server listens on, with the port the system chose for port 0; nil before the first `Start`.

### Changed

- `Stop` and `Shutdown` may also be called from `AllowClient` and from a `ConnectionLifecycleMetrics` method, with the same rules as from the other callbacks: after a `Shutdown` from one of them, no further callback runs on that connection or accept loop (no log entry, no rejection report, no `OnConnectionClosed`).

### Documentation

- API.md § 3 and § 6, OBSERVABILITY.md (interfaces, the lifecycle reports, the table of callbacks that do not return normally), SECURITY.md "Running a Server" (what `AllowClient` does and does not protect against), LIMITATIONS.md, README.

### Tests

- `server_connection_hooks_test.go`: `AllowClient` allowing and refusing on `tcp` and `tcp+tls`, a refused connection taking no slot, a panicking `AllowClient`, panicking lifecycle methods, `Stop` called from `AllowClient` (allowing and refusing) and from the `OnConnectionRejected` of a refused connection (no accept, log entry or report afterwards), a `ClientFilter` that is not a `ClientFilterFunc`, and a compile-time check that `ServerConfig` stays comparable, and opened/closed pairing under load with `MaxClients` refusals and connections still open at `Stop`. `Server.Addr` before `Start`, with port 0 and after `Stop`.

---

## v1.17.0

**Date:** 2026-11-16
**Previous release:** v1.16.2

The serial transports (`rtu`, `ascii`) pass go-serial v0.5.0's `Config.VerifySettings` and `Config.UncheckedAddress` through. Both new fields are false by default, so a client that does not set them opens its port as in v1.16.2. No exported identifier is removed or changed, and no default changes.

### Added

- `Config.SerialVerifySettings` and `TransportConfig.SerialVerifySettings` (go-serial `Config.VerifySettings`): after the port is opened, its speed, data bits, stop bits and parity are read back from the driver, and a setting the port did not take fails the open with go-serial's `*serial.ConfigError` (wrapping `serial.ErrInvalidConfig`, `Field` naming the setting); the port is closed. Linux, macOS and the BSDs; no effect on Windows. A Linux pseudo-terminal takes 8 data bits without parity whatever is asked, so with this field any other data bits or a parity fail there, for example 8E1 over socat, or `ascii` with its default of 7 data bits.
- `Config.SerialUncheckedAddress` and `TransportConfig.SerialUncheckedAddress` (go-serial `Config.UncheckedAddress`): on Windows the device of `URL` is opened as given, as up to v1.16.1, instead of accepting a device name only (`COM3`, `COM10`, `\\.\COM10`, a device interface name). This is the restore path for the device-name rule that v1.16.2 took over from go-serial v0.5.0. Set it only for a device from a trusted source. No effect on other systems.
- `NewConfig` copies both fields from `TransportConfig`.

### Documentation

- The two fields and what a refused open returns ([API.md § 2.1](API.md#21-config) "Serial port checks", the doc comments of `Config` and `TransportConfig`, README, ERRORS.md quick reference, SECURITY.md "Restricting Destinations").
- TESTING.md names the new test file.

### Tests

- `serial_options_test.go`: each field, set and unset, reaches the `serial.Config` that go-serial opens the port with, through the serial port wrapper and through `New` and `Open` for `rtu` and `ascii`, from a `Config` literal and from `NewConfig`. A `*serial.ConfigError` from the open reaches `Open` (`errors.As`, `errors.Is` with `serial.ErrInvalidConfig`), and the client stays closed. The open is replaced by a recorder, so no device is opened.

---

## v1.16.2

**Date:** 2026-11-16
**Previous release:** v1.16.1

No library code changes.

### Changed

- Built on go-serial v0.5.0 (was v0.4.1) (go-serial RELEASE.md, v0.5.0). This reaches the serial transports (RTU, ASCII, RTU over a serial line). On Windows, `Close` ends a read or write in progress, and the port address must be a device name (`COM3`, `COM10`, `\\.\COM10`, a device interface name): another form is refused when the port is opened, and every port has a `COM` name. A serial time-out also matches `os.ErrDeadlineExceeded`; go-modbus maps it as before. go-serial's new `Config.VerifySettings` and `Config.UncheckedAddress` are not passed through yet.

---

## v1.16.1

**Date:** 2026-11-15
**Previous release:** v1.16.0

No library code changes.

### Changed

- Built on go-serial v0.4.1 (was v0.4.0): on Windows a serial write that times out returns an error together with the bytes written, where it returned a short count without one; on Linux, macOS and the BSDs a port path that is not a character device is refused when it is opened; reads wait correctly on OpenBSD (go-serial RELEASE.md, v0.4.1). This reaches the serial transports (RTU, ASCII, RTU over a serial line).

---

## v1.16.0

**Date:** 2026-11-14
**Previous release:** v1.15.3

The additive items of the policy 1.6 review that v1.15.3 left for a minor: retry jitter, a metrics hook for refused connections, `OpenContext`, a typed error for `Diagnostics` data that does not fit, `Stop` and `Shutdown` from the server's callbacks, and recovery of the application's code wherever the library calls it. No exported identifier is removed or changed, and no default changes. Two behaviours change, listed under Breaking: what the client does with its callbacks that do not return normally, and what a `Diagnostics` call with too much data does besides failing.

### Added

- `ExponentialBackoffConfig.Jitter` with `JitterNone`, `JitterFull` and `JitterEqual` (type `Jitter`). With d the exponential delay capped at `MaxDelay`, `JitterFull` waits a delay drawn uniformly from [0, d] and `JitterEqual` one from [d − d/2, d]; neither exceeds `MaxDelay`. The zero value, `JitterNone`, waits d exactly, as before. The draws come from `math/rand/v2`, which is safe for concurrent use.
- `ConnectionMetrics`, an optional extension of `ServerMetrics` that the server finds by type assertion, with `RejectReason` (`RejectMaxClients`, `RejectTLSHandshakeEvicted`). `OnConnectionRejected(addr, reason)` is called once for every connection the server closes to keep within `MaxClients`: one accepted when every slot was taken, and on `tcp+tls` one whose handshake had not completed, closed to make room. It runs on the accept loop after the connection is closed, with no lock held. These connections were only logged before; they still are.
- `Client.OpenContext(ctx)`: `Open` bounded by `ctx`, with the same results. `ctx` ends the dials and the TLS handshake; a `ctx` that is already done returns `ctx.Err()` before anything is dialled; when `ctx` ends during or right after the dials, `OpenContext` returns an error that matches `ctx.Err()`, closes what it dialled and leaves the client closed. On an open client it returns nil. `Close` during `OpenContext` does what it does during `Open`: it returns nil and the open completes. `Open` is unchanged.
- `Diagnostics` with more than 250 bytes of data returns a `*ParameterError` (`Method` `"Diagnostics"`, `Param` `"data"`) before anything is sent, on every transport. The error still matches, with `errors.Is`, what v1.15.3 returned: `ErrInvalidMBAPLength` on `tcp`, `tcp+tls` and `udp`, `ErrProtocolError` on `rtu`, `rtuovertcp`, `rtuoverudp`, `ascii` and `asciiovertcp`. A refused function code and a client that is not open are still reported first.

### Changed

- The bundled `modbus-cli` is built on v1.15.3 (was v1.15.2).
- Server: `Stop` and `Shutdown` called from a `RequestHandler` method, a `ServerMetrics` or `ConnectionMetrics` method or the `Logger` return. They stop the server as before and wait for every goroutine of the server except the ones of the connection (or the accept loop) they were called on, which the server knows by goroutine identity. When they return, the listener and the client sockets are closed and every other goroutine has ended; the caller's connection completes the request in progress without answering it (its outcome is still reported to `ServerMetrics`), dispatches nothing more and ends. `Shutdown` with a context that is already done, such as the handler's own, returns `ctx.Err()` at once. Before, `Stop` called there never returned, and `Shutdown` returned only when its context ended. A `Stop` on any other goroutine waits for all of them, as before.
- Server: the application's code that ended the process when it did not return normally is now stopped where the server calls it, logged at error level with its stack, and handled as an error of that call: the `Is` and `Unwrap` methods of a handler's error (answered with `ServerDeviceFailure`), the private key of `TLSServerCert` during a handshake (the handshake fails), and the `Logger` (the entry is lost). The handler and `ServerMetrics` were recovered already; their log messages are unchanged.
- Client: a method of a `Config.Dialer` connection that does not return normally on the client's own goroutine, such as the `SetDeadline` that interrupts a cancelled request, is logged and fails as an error of that call. Before, it ended the process.
- `Client.Close` and the session engine no longer hold a lock while they close or dial connections, which may run the application's code (a `Config.Dialer` connection, a TLS key). A `Close` called while another is closing still returns once that one has; `Info` no longer waits for it.

### Breaking

- Client: the application's code the client calls on the caller's goroutine is stopped where the client calls it when it does not return normally, logged at error level with its stack through `Config.Logger`, and handled as an error of that call. Up to v1.15.3, as documented, the value went on into the caller of the client method:
  - a `ClientMetrics`, `AttemptMetrics` or `PDUTap` method: the call goes on as if it had returned, and its result is unchanged;
  - `RetryPolicy.ShouldRetry`: counts as `(false, 0)`, the call returns the error of its attempt;
  - a `Config.Dialer`, a method of a connection it returned, and the private key of `TLSClientCert`: the dial fails, or the request using the connection fails and the connection is not used again, with an error whose message says `… did not return normally: <value>`;
  - the `Logger` (and `FieldLogger.With`): the entry is lost, and the failure is reported through the same Logger's `Errorf`.

  To have such a value reach the caller again, recover it in the callback, keep it, and raise it again on the caller's goroutine after the client method returns. There is no option that restores the old behaviour.
- Client: `Diagnostics` with more than 250 bytes of data makes no attempt, like every other call whose arguments are refused: `AttemptMetrics` is not called, the `RetryPolicy` is not consulted, and on `tcp`, `tcp+tls` and the tunnelled serial framings the connection is kept. Up to v1.15.3 the request reached the framer as one attempt, whose error closed the connection. `ClientMetrics` still sees `OnRequest` and `OnError`, and the error still matches the v1.15.3 sentinel (see Added). Nothing restores the attempt or the closed connection; the request was never sent either way. To count these calls, use `ClientMetrics.OnError` with `errors.Is(err, ErrUnexpectedParameters)`.

### Documentation

- What `Stop` and `Shutdown` do from a callback, what is still running when they return and what happens after ([API.md § 3.2](API.md#32-lifecycle), README, `RequestHandler`, `Stop`, `Shutdown`, ERRORS.md, LIMITATIONS.md).
- `OpenContext` and what `Close` does during it ([API.md § 2.2](API.md#22-lifecycle), LIMITATIONS.md "Custom dialer").
- Every call of the application's code, where it runs and what happens when it does not return normally, in one table ([OBSERVABILITY.md](OBSERVABILITY.md#callbacks-that-do-not-return-normally)); the doc comments of `Logger`, `ClientMetrics`, `AttemptMetrics`, `ServerMetrics`, `PDUTap`, `Dialer` and `RequestHandler` say the same.
- `Jitter` ([API.md § 7](API.md#7-retry-policy), README), `ConnectionMetrics` ([API.md § 6](API.md#6-metrics), OBSERVABILITY.md), the `Diagnostics` size error ([API.md § 2.9](API.md#29-serial-line-function-codes-and-diagnostics-fc07fc08fc0bfc0cfc11), ERRORS.md).
- TESTING.md rows L5, L10 and L12 name the new tests; FEATURE-STATUS.md is at v1.16.0.

### Tests

- Jitter with an injected random source: the bounds of each mode at the lowest, middle and highest draw, never above `MaxDelay`, attempt 10 000 at most `MaxDelay`, and the zero value without a draw.
- `ConnectionMetrics`: refusals at `MaxClients` on `tcp` and `tcp+tls` with their addresses, a handshake evicted to make room, no report for a connection accepted while stopping, and a hook that does not return normally; `TestE2E_Server_MaxClients` counts the refusal.
- L5: `OpenContext` with a gated dialer: cancelled and expired while dialling (single connection and pool), a context already done, a context that ends after the dial, a dial error together with a cancellation, `Close` during it, two at once.
- The session engine dials without its lock: a `Close` during `Open` returns and the `Open` closes what it dialled; two `Open` calls at once leave one connection (single connection and pool). A `Config.Dialer` connection whose `Close` calls `Info` does not hold up `Close`, and `Info` returns during it.
- `Diagnostics` over all eight transports: more than 250 bytes is a `*ParameterError` that matches the framer's sentinel and sends nothing; 250 bytes are sent; the precedence of a refused function code and of a closed client.
- L10: `Stop` and `Shutdown` from a handler, from `OnRequest`, `OnResponse`, `OnConnectionRejected` and the `Logger` return; one from a handler waits, shown by its goroutine's stack, for another connection's handler; a `Stop` on another goroutine waits for the handler.
- One test per place the library calls the application's code, with code that does not return normally ([TESTING.md](TESTING.md)); the two tests that pinned the old client behaviour now check the recovery.

---

## v1.15.3

**Date:** 2026-11-14
**Previous release:** v1.15.2

The server, codec and request fixes of the policy 1.6 review. They were prepared for v1.15.2, which was tagged without them; v1.15.2 contains only the go-serial update below it.

### Changed

- The bundled `modbus-cli` is built on v1.15.2 (was v1.15.1).
- Server: after an `Accept` that failed, the accept loop waits before it tries again: 5 ms, then twice as long after each failure that follows, up to 1 s. A connection that is accepted starts the sequence over, and `Stop` and `Shutdown` end the wait. Before, it tried again at once. The warning it logs names the wait.
- The constructors of the text, BCD and UTF-16 codecs (`NewAsciiCodec`, `NewAsciiFixedCodec`, `NewAsciiReverseCodec`, `NewBCDCodec`, `NewPackedBCDCodec`, `NewSignedPackedBCDCodec`, `NewPackedBCDReverseCodec`, `NewUTF16BECodec`, `NewUTF16LECodec`) accept 1 to 32767 registers and return an error wrapping `codec.ErrCodecValue` for more. A codec of more than 32767 registers could not work before: its byte count, twice the register count, does not fit `ByteSpec.Count`, so `ByteSpec` and a direct `EncodeRegisters` call gave another length than the register count. No Modbus request carries more than 125 registers.

### Fixed

- Server: a `ServerMetrics` method that does not return normally is treated like a handler method that does not. The server logs it at error level with a stack trace and serves the request as if the method had returned. `OnRequest` receives the function code before the server has checked it, so a hook sees every code a client sends.
- `Diagnostics` with more than 250 data bytes on `rtu`, `rtuovertcp` and `rtuoverudp` returns `ErrProtocolError` and sends nothing, as it does on `ascii` and `asciiovertcp` (on `tcp` it returns `ErrInvalidMBAPLength`, as before). Before, the RTU framer wrote a frame longer than the 256 bytes an RTU frame may have, and the request then failed on its answer, with a timeout or a CRC error.
- A request whose context is cancelled at the moment the transport sets the request deadline, or while a serial transport discards the rest of an earlier exchange, returns `context.Canceled` at once and is not sent. Before, it could be sent and return only when the answer arrived or `Timeout` had passed.
- Packed BCD codecs of 16384 registers or more encode their full width; the digit count was computed in 16 bits.
- `ExponentialBackoff` compares the delay with `MaxDelay` before it converts it to a `time.Duration`, so the result does not depend on how a platform converts a value that does not fit. The delays are unchanged on the platforms the library is built for.
- `ReportServerID` no longer computes the end of the data in 8 bits. No transport delivers a payload long enough for that to matter.

### Documentation

- What `Stop` and `Shutdown` do when a `RequestHandler` method or a `ServerMetrics` hook calls them: `Stop` does not return and `Shutdown` returns when its context ends; use `go srv.Stop()` or `Shutdown` with the handler's context. README said both were safe from any goroutine ([API.md § 3.2](API.md#32-lifecycle)).
- Only the first `Shutdown` or `Stop` of a cycle waits for the handlers; a later call returns nil at once.
- `Close` does not end an `Open` that is still dialling: it returns nil and `Open` then leaves the client open ([LIMITATIONS.md](LIMITATIONS.md)).
- Who owns the slices that cross the API ([API.md § 13](API.md#13-ownership-of-slices)): what the client returns is the caller's, what a handler is given is the handler's, and what a handler returns is read after it has returned, so a handler returns a copy of shared state.
- What a `ServerMetrics`, `ClientMetrics`, `AttemptMetrics` or `Logger` method that does not return normally costs ([OBSERVABILITY.md](OBSERVABILITY.md)).
- TESTING.md lists the lifecycle rows L1 to L16 for `Client` and `Server` with the test of each, or the reason a row does not apply.
- ARCHITECTURE.md no longer describes aliases, a `ModbusClient` type and an `isOpen` field that do not exist; README names `ErrClientNotOpen` as the error of a request in flight at `Close`, as ERRORS.md does.

### Tests

- Fuzz target `FuzzClientResponseDecode` for the client's function-level response decoders, with the result checked against the request; `FuzzClientResponseParse` now checks what it accepts.
- Lifecycle tests for a `Close` during a write, a `Close` during `Open`, callbacks that call the client or `Close`, and callbacks that stop the server; ownership tests; boundary tables for request sizes and codec widths; allocation budgets for the largest lengths a frame can declare.
- Twelve tests that waited with a sleep wait for the event, or run on the fake clock of `testing/synctest`.
- CPU-only benchmarks of the frame decoders and of one codec.

### CI

- The nightly workflow runs the test suite on linux/386.
- The release workflow builds, vets and tests go-sunspec, go-modbus-trace, modbusctl, sunspecctl and modbus-simulator against the candidate before it tags.

---

## v1.15.2

**Date:** 2026-11-14
**Previous release:** v1.15.1

### Changed

- Built on go-serial v0.4.0 (was v0.3.0). For the `rtu` and `ascii` transports on Linux, macOS and the BSDs: closing a client whose request is waiting on the serial port now wakes that read and waits until it has let go of the port before the port is closed. The request returns `ErrClientNotOpen`, as before. Each open serial port holds a pipe for this and uses two more file descriptors. On Windows, `Open` refuses a `Speed` above 2^32−1 instead of truncating it. go-modbus opens the port with a 10 ms read timeout and does not use RS-485 mode, so the other changes of go-serial v0.4.0 (long and sub-millisecond timeouts, RS-485 on MIPS and macOS) do not change what it does.
- spec/README.md records where the vendored MODBUS specification comes from (V1.1b3) and the hashes of the source PDF and of `spec/MODBUS-SPEC.md`.
- No change to the library code otherwise. The bundled `modbus-cli` is built on v1.15.1.

---

## v1.15.1

**Date:** 2026-11-13
**Previous release:** v1.15.0

### Changed

- The bundled `modbus-cli` is built on v1.15.0 (was v1.14.4). Library code is the same as v1.15.0.

---

## v1.15.0

**Date:** 2026-11-13
**Previous release:** v1.14.5

### Changed

- Serial-framed carriers resynchronise after a failed or mismatched exchange. `rtuovertcp`, `asciiovertcp` and `rtuoverudp` clients close and redial their socket after any request error (timeout, cancelled or expired context, CRC or framing error) and after a response that does not match its request (unit ID, function code, length or write echo). Expect more reconnects behind gateways where units often time out.
- `rtu` and `ascii` clients discard the line after a mismatched response, and the discard after a failure now runs until the line is quiet (bounded by `Timeout`). The request after a failure first checks that the line is quiet. Without a transaction ID, one late answer can still be read once; see LIMITATIONS.md, which also recommends `MaskWriteRegister` (FC22) over client-side read-modify-write on serial links.
- RTU: a request abandoned after it was written (context cancelled or expired during the post-transmit gap, or a write error) no longer leaves its answer for the next request.
- `tcp+tls` server: when `MaxClients` is reached, a new connection replaces the oldest connection that has not completed its TLS handshake (from the host with the most of them) instead of being refused. Connections that completed the handshake are never replaced. The default `TLSHandshakeTimeout` is 10 s (was 30 s). SECURITY.md recommends a per-source connection limit at the network edge.

---

## v1.14.5

**Date:** 2026-11-12
**Previous release:** v1.14.4

### Changed

- The bundled `modbus-cli` is built on v1.14.4 and go-serial v0.3.0 (was v1.14.2 and go-serial v0.2.1). Library code is the same as v1.14.4.

---

## v1.14.4

**Date:** 2026-11-12
**Previous release:** v1.14.3

### Changed

- Built on go-serial v0.3.0, which rejects out-of-range data bits, stop bits and RS-485 delays instead of truncating them. The values go-modbus passes to it were already in range, so serial behaviour is unchanged. The bundled `modbus-cli` stays on v1.14.2 until the next release.

---

## v1.14.3

**Date:** 2026-11-09
**Previous release:** v1.14.2

### Changed

- The bundled `modbus-cli` is built on v1.14.2. Library code is the same as v1.14.2.

---

## v1.14.2

**Date:** 2026-11-09
**Previous release:** v1.14.1

### Fixed

- A dial error no longer names the address twice. When the cause is a `*net.OpError` for the same dial, the message is `modbus: dial tcp 10.0.0.5:502: connect: connection refused` instead of `modbus: dial tcp 10.0.0.5:502: dial tcp 10.0.0.5:502: connect: connection refused`. A host name that resolved to another address, a failed name lookup, a `Config.Dialer`'s own error and TLS handshake errors keep the `modbus: dial <network> <addr>:` prefix. `errors.Is`, `errors.As` and `Timeout()` are unchanged.

---

## v1.14.1

**Date:** 2026-11-09
**Previous release:** v1.14.0

### Changed

- The bundled `modbus-cli` is built on v1.14.0. Library code is the same as v1.14.0.

---

## v1.14.0

**Date:** 2026-11-09
**Previous release:** v1.13.4

### Added

- `Config.Dialer` (and `TransportConfig.Dialer`): a caller-supplied `func(ctx, network, addr) (net.Conn, error)` that opens every network connection of the client (`tcp`, `tcp+tls`, `udp`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`), including re-dials and pooled connections. It lets an application check the resolved IP against an allowlist (no DNS-rebinding gap), dial through a proxy, or use an in-memory connection in tests. `tcp+tls` runs its handshake on the returned connection with `tls.Client`. A dialer that returns neither a connection nor an error fails the dial; a connection returned with an error is closed. Nil keeps the previous behaviour ([API.md § 2.1](API.md#21-config), [SECURITY.md](SECURITY.md#restricting-destinations)).

### Changed

- A dial that replaces a lost connection during a request now runs under that request's context: cancelling the request, or its deadline, ends the dial instead of waiting for `DialTimeout`.
- Dial and TLS handshake errors are wrapped: they start with `modbus: dial <network> <addr>:` or `modbus: tls handshake tcp <addr>:`, and `errors.Is` / `errors.As` still reach the cause (`*net.OpError` and the like). A re-dial that times out matches `ErrRequestTimedOut` and now also wraps the dial error.

---

## v1.13.4

**Date:** 2026-11-09
**Previous release:** v1.13.3

### Changed

- Interop runs against modbus-interop v0.4.1 (contract 1.2), with three more independent stacks in CI: j2mod 3.4.0 (Java), jsmodbus 5.0.0 (JavaScript) and modbus-esp8266 4.1.1 (C++). modbus4j 3.1.0 (Java) runs when `MODBUS_INTEROP_MODBUS4J_IMAGE` names a local build: its image is GPL-3.0 and not published. The library is unchanged from v1.13.3.
- The interop suite tests the client over Modbus UDP and RTU over TCP against the references that declare those transports (`TestClientTransports`).
- The suite gates on the five features of contract 1.2 (`serverIllegalFunction`, `serverRejectedWriteUnchanged`, `serverHighestAddress`, `serverLargestRegisterWrites`, `clientLargestRegisterWrites`) and skips, rather than fails, what a reference does not declare. [INTEROPERABILITY.md](INTEROPERABILITY.md) lists what is not covered per stack and the findings: the j2mod server answers the second sub-request of FC20 with the wrong records, and modbus4j writes part of a rejected FC15 or FC16.

---

## v1.13.3

**Date:** 2026-11-08
**Previous release:** v1.13.2

### Changed

- No changes. v1.13.3 was released by mistake from the same commit as v1.13.2, a few seconds later; the library and `modbus-cli` are identical to v1.13.2.

---

## v1.13.2

**Date:** 2026-11-08
**Previous release:** v1.13.1

### Changed

- `modbus-cli` is built with the latest Go 1.26 patch release; v1.13.1 was built with go1.26.0.

---

## v1.13.1

**Date:** 2026-11-07
**Previous release:** v1.13.0

### Changed

- The bundled command-line tools are built on v1.13.0. Library code is the same as v1.13.0.

---

## v1.13.0

**Date:** 2026-11-07
**Previous release:** v1.12.0

### Added

- `modbus-cli version` prints one line with the tag, the full commit, the build date, the Go version and the platform: `modbus-cli 1.13.0 (tag v1.13.0, commit <sha>, built <date>, go-serial 0.2.1, go1.26.0, linux/amd64)`, with the OT Fabric libraries it is built on, instead of four lines. `version --json` (or `--json version`) writes it as one line of JSON with the keys `name`, `version`, `tag`, `commit`, `built`, `libraries`, `go`, `platform`. A build that was not released reports `dev` (or the module version of `go install …@vX.Y.Z`) and the VCS revision, with `-dirty` for uncommitted changes, and leaves out the tag instead of printing `none`.
- `modbus-cli` shell completion (bash, zsh, fish, PowerShell) completes `--target` schemes, `--data-bits` and `--stop-bits` besides `--parity`, `--endianness` and `--word-order`; `--cert`, `--key` and `--ca` complete `.pem`/`.crt`/`.cer`/`.key` files; flags with free values no longer offer file names. Install: [Shell completion](README.md#shell-completion).

### Changed

- `make build-cmd` injects the version (without the leading `v`) and the tag only when HEAD is on a tag, otherwise the binary reports `dev`; and the full commit SHA, as the Release workflow does. Library code is the same as v1.12.0.

---

## v1.12.0

**Date:** 2026-11-07
**Previous release:** v1.11.1

### Breaking

- `modbus-cli` exit codes follow the organisation table (`cmd/modbus-cli/docs/exitcodes.md`). Every failure used to exit 1; now: invalid flags, arguments or operations 1 → 2; unreadable or invalid TLS files 1 → 3; connection failure 1 → 4; every operation timed out 1 → 5; every operation failed with a Modbus exception or protocol error 1 → 6; some operations succeeded and some failed 1 → 7; results cannot be written 1 → 10; interrupted (SIGINT/SIGTERM) 1 → 130. Library code is the same as v1.11.1.

### Changed

- `modbus-cli`: a run with failed operations prints one `Error:` summary line on standard error (the failures themselves stay on standard output). The interrupt handler is installed before the command runs, so an interrupt while connecting is reported as interrupted too.

---

## v1.11.1

**Date:** 2026-11-05
**Previous release:** v1.11.0

### Changed

- The bundled `modbus-cli` is built on v1.11.0, and so has its serial, UDP and server fixes. Library code is the same as v1.11.0.

---

## v1.11.0

**Date:** 2026-11-05
**Previous release:** v1.10.7

### Changed

- Go 1.26 or later is required (was 1.23). CI runs Go 1.26 and 1.27. `go fix` modernised the code; no exported API changes.
- Count, length and address fields go through range-checked conversions, and two's-complement reinterpretation in `codec` goes through explicit helpers. A static scan finds no unchecked integer conversion left. Output is unchanged for every valid input.

### Fixed

- Server: a response that cannot be written in full within `ServerConfig.Timeout` closes the connection. A client that sent requests but never read kept its connection and `MaxClients` slot, and a partly written response put the stream out of step.
- RTU and ASCII (also over TCP and UDP): after a failed exchange the link is drained before the next request. A late answer to a timed-out request was returned as the answer to the next request, with no error.
- RTU: variable-length answers (FC08, FC43) honour the request deadline and context. A device trickling bytes stretched a read to seconds and ended with a CRC error.
- `udp://` and `rtuoverudp://`: bytes left over from one datagram are dropped when the next exchange starts. Trailing bytes made the next request fail, and on `rtuoverudp://` a repeated answer was returned as the next request's data.
- Server FC0B and FC0C: a handler that returns a nil response is answered with Server Device Failure, without a recovered panic and its stack trace in the log.
- Server FC43: an object value longer than 255 bytes, and FC0C more events than the byte count can hold, are answered with Server Device Failure instead of a truncated length byte.
- `SerialCharTime` returned a negative duration for rates above 11 Gbit/s.
- `modbus-cli`: quantities are limited per function code and ranges past 0xFFFF are refused (`rc:0+65535` wrapped to 0, `rh:uint64:0+16384` panicked); `--endianness little` named unknown layouts for 64-bit values and was ignored for 16-bit values; JSON output dropped `addr` 0 and records with NaN or infinite floats (now the strings `"NaN"`, `"+Inf"`, `"-Inf"`); zero or negative `--timeout`, negative `sleep` and `ping` intervals, empty `wr:bytes`/`wr:string`, `repeat` without an operation and invalid `--data-bits`/`--stop-bits` are refused before connecting; scans, `ping` and `sleep` stop on interrupt, and an interrupted `sleep` exits 1.

### Tests

- Hostile client, hostile server and hostile serial/UDP peer tests, five new fuzz targets with seed corpora, and tests for the `modbus-cli` (coverage 98 %, gated at 95 % in CI).

---

## v1.10.7

**Date:** 2026-11-03
**Previous release:** v1.10.6

### Changed

- The bundled command-line tools are built on v1.10.6. Library code is the same as v1.10.6.

---

## v1.10.6

**Date:** 2026-11-02
**Previous release:** v1.10.5

### Fixed

- `codec.ValidateRegisterSpec`, `codec.ValidateByteSpec`, `codec.PermuteBytesDecode`, `codec.PermuteBytesEncode`, the `EncodeRegisters` of the bytes and uint8-slice codecs, and `ExecuteRuntimeDecodePlanOffline` compare the full length of a slice. A slice 65536 elements longer than expected passed as the expected length; the bytes codecs then returned far more registers than their spec. The `Actual` field of `CodecRegisterCountError` and `CodecByteCountError` shows a length above 65535 as 65535.

### Changed

- Internal byte helpers that only tests used are removed from `codec`. No exported API changes.

---

## v1.10.5

**Date:** 2026-11-01
**Previous release:** v1.10.4

### Changed

- The bundled command-line tools are built on v1.10.4, and so have its `Client.Close` fix. Library code is the same as v1.10.4.
- Interop runs against modbus-interop v0.3.3, which has new base images. The upstream versions of the references are unchanged.

---

## v1.10.4

**Date:** 2026-11-01
**Previous release:** v1.10.3

### Fixed

- `Client.Close`: a response that arrives once `Close` has begun now gives `ErrClientNotOpen`, as documented. It could reach the caller when the peer answered during the close, which a TLS connection allows because it tells the peer before closing the socket.

### Changed

- Interop runs against modbus-interop v0.3.2. The upstream versions of the references are unchanged.

---

## v1.10.3

**Date:** 2026-10-31
**Previous release:** v1.10.2

### Changed

- The bundled command-line tools are built on v1.10.2. Library code is the same as v1.10.2.

---

## v1.10.2

**Date:** 2026-10-31
**Previous release:** v1.10.1

### Changed

- Policy 1.2: build output in `bin/` and `release/`, a per-package coverage floor, and more tests and CI. No change in behaviour.
- Built on go-serial v0.2.1.

---

## v1.10.1

**Date:** 2026-10-30
**Previous release:** v1.10.0

### Dependencies

- `go-serial` → v0.2.0: on macOS and BSD the baud constant no longer ends up in `Cflag`, where it set parity and stop-bit flags on the port.

---

## v1.10.0

**Date:** 2026-10-30
**Previous release:** v1.9.0

### Changed

- **`cmd/modbus-cli` is now a nested module** (`github.com/otfabric/go-modbus/cmd/modbus-cli`).
  The library's `go.mod` no longer requires cobra, so consumers stop
  inheriting it. Library import paths and the exported API are unchanged.
  - Release binaries are published as before.
  - Build from a checkout with `make build-cmd`, or `cd cmd/modbus-cli && go build .`.
  - `go install github.com/otfabric/go-modbus/cmd/modbus-cli@<version>` works
    up to v1.9.0 and not after it, while the nested module's `replace` is in place.

---

## v1.9.0

**Date:** 2026-10-30
**Previous release:** v1.8.0

## Summary

A request now ends at `Config.Timeout` or at its context's deadline,
whichever comes first. Until now a context deadline replaced `Timeout`, even
when it was later. A device that never answers could then hold a request for
the whole context deadline: in a batch or polling loop with an overall
deadline, one silent device used up the budget of all the others.

## Changes

### Changed (behaviour)

- **A context deadline no longer extends a request past `Config.Timeout`.**
  An earlier context deadline still ends the request early, as before.
  - Applies to every client URL scheme: tcp, tcp+tls, udp, rtu, rtu over
    tcp and udp, ascii and ascii over tcp.
  - A request that relied on a long context deadline to run longer than
    `Timeout` now fails with `ErrRequestTimedOut` at `Timeout`. To give a
    slow request more time, raise `Timeout`.
  - Errors are unchanged: a request that runs out of time, by either limit,
    fails with `ErrRequestTimedOut`.

### Tests

- `TestE2E_Client_ContextDeadline` checks the new rule over every transport:
  a 20 ms `Timeout` ends a request whose context deadline is much later.
- New transport tests check that `Timeout` ends a request under a 10 s context
  deadline on tcp, rtu and ascii. A client test checks both directions.

---

## v1.8.0

**Date:** 2026-10-30
**Previous release:** v1.7.2

## Summary

New package `batch` plans and executes sets of named Modbus reads. It
validates the items, groups them into the fewest read requests the protocol
and device limits allow, reads those requests one after another on a client,
and returns an explicit state for every request and every item. A batch that
fails part-way still returns what it read. The package is synchronous: no
timers, goroutines, caches, retries or scheduling of its own. The client and
the wire format are unchanged.

## Changes

### Added

- **Package `batch`** ([API.md § 12](API.md#12-batch-reads-package-batch)).
  - `Compile(items, Options)` groups items by unit ID and function code
    (FC01–FC04) into windows. Contiguous, overlapping and duplicate items
    share a window. Merging across unrequested addresses is opt-in
    (`MaxGap`). Window sizes are capped by `MaxRegisters` / `MaxBits`, and
    `Boundaries` are addresses no window may span. Items larger than a window
    are split. Invalid input is a `*ValidationError`, before any I/O.
  - A `Plan` is immutable and safe for concurrent use: `Windows`, `Items`,
    `Stats` (requests and PDU bytes) and `FunctionCodes` (for
    `Config.AllowedFunctionCodes`).
  - `Plan.Execute(ctx, Reader)` reads the windows sequentially through the
    client's own read methods, so the client's timeout, retry policy, metrics
    and connection handling apply to every window. `*modbus.Client`
    satisfies `Reader`.
    - A Modbus exception, or a refused function code, fails only its window.
    - A timeout, transport error or protocol error ends the batch unless
      `Options.ContinueOnTransportError` is set.
    - A cancelled or expired context always ends it.
  - Every window and item has a `State`: `OK`, `Failed`, `DecodeFailed` or
    `NotAttempted`. An item split across windows keeps the part read before
    a failure and is decoded only when complete. `Execute` returns a nil
    error only when every window is OK; otherwise it returns the full result
    with an `*ExecError` (matches `ErrIncomplete`, the first window error and
    the reason the batch stopped).
  - `Plan.Decode` builds the same result from captured window data.
- **`MaxReadCoils`** and **`MaxReadRegisters`**: the protocol's read limits.

### Performance

Measured on loopback with a server delay per request, against one request per
read (`BenchmarkReadEach`):

| Reads | One request each | `batch` |
|---|---|---|
| 32 contiguous, 20 ms per request | 32 requests, 682 ms | 1 request, 21 ms |
| 16 with 2-register gaps, `MaxGap: 2` | 16 requests | 1 request |
| 22 on two units and three function codes | 22 requests | 3 requests |

Planning takes about 2 µs. `Execute` adds about 1 µs and 5 allocations to a
one-request plan.

### Tests and tooling

- Planner property tests, a brute-force optimality check and `FuzzCompile`.
- End-to-end executor tests against a fault-injecting server: exceptions,
  gateway exceptions, a timeout on the fourth of five windows, cancellation
  and deadlines, `AllowedFunctionCodes`, and 32 goroutines sharing one plan
  and client.
- `make bench` and read benchmarks for the client, the single-window decode
  plan and `batch`.

### Unchanged

- The client, the server and the wire format.

---

## v1.7.2

**Date:** 2026-10-29
**Previous release:** v1.7.1

## Summary

Dependency update: go-serial v0.1.8, which fixes two POSIX serial I/O bugs
that affect Modbus RTU and ASCII over serial lines. No API changes.

## Changes

### Dependencies

- **go-serial v0.1.6 → v0.1.8.**
  - `Write` no longer loses data when the tty output buffer is full. It
    used to return a short count with a nil error (or `n == -1` with
    `EAGAIN`); it now blocks until every byte is written.
  - `Read` works when the port's file descriptor is 1024 or higher. It
    used to return a spurious `io.EOF` at once.
  - `Read` never returns a negative count and reports `io.EOF` after the
    device goes away (v0.1.7).

### Documentation

- README and API.md aligned with the code; security contact is
  security@otfabric.io.

---

## v1.7.1

**Date:** 2026-10-15
**Previous release:** v1.7.0

## Summary

Removes `RawRequestHandler` and `RawRequest`, added in v1.7.0. go-modbus supports the function codes of the Modbus specification only; vendor, user-defined and unknown function codes were never in scope. The raw handler served any function code from raw bytes, which is exactly that. It was added as a fallback for replaying recordings, but the typed handlers of v1.7.0 already serve every function the client sends, so nothing needs it. It was released one day earlier and has no users.

## Changes

### Removed

- **`RawRequestHandler`** and **`RawRequest`**. This is an API removal in a patch release, made on purpose: the type was out of scope and unused.

### Changed

- Every function code without a server handler is answered with Illegal Function, as in v1.6.x:
  - vendor, user-defined and unknown function codes;
  - FC43 with an MEI type other than 14;
  - a standard function whose optional handler the `RequestHandler` does not implement.

  The handler is never called and the connection stays usable. A `RequestHandler` that implemented `HandleRawRequest` keeps compiling, but the method is no longer called.

### Tests

- `TestE2E_RawRequestHandler` and `TestServerFunctions_RawFallback` are replaced by `TestE2E_UnsupportedFunctionCodes` and `TestServerFunctions_UnsupportedFunctionCodes`. They check, over tcp and tcp+tls and in process, that vendor and unknown function codes, FC43 with MEI type 0x0D and every missing optional handler get Illegal Function. They also check that no handler is called, that metrics report an error, and that the connection stays usable.

- The chaos monkey (`TestChaosMonkey`, `make soak`) now also runs FC08 Return Query Data, FC17, FC20 with two sub-requests and FC24 through the fault-injecting proxy, with handler faults, partitions and restarts. Every response is checked exactly against the rules of the chaos device, so an answer to another request shows. FC21 stays in the parallel test with injected failures (`TestE2E_ServerFunctions_Parallel`).

### Unchanged

- The client, the wire format and every typed handler of v1.7.0 (FC08, FC17, FC20, FC21, FC24 and the rest).

---

## v1.7.0

**Date:** 2026-10-15
**Previous release:** v1.6.1

## Summary

The server now serves every function code the client sends. Until now it had no handlers for Diagnostics (FC08), Report Server ID (FC17), Read/Write File Record (FC20/FC21) and Read FIFO Queue (FC24), and answered them with Illegal Function. The client implemented all five. A new raw request handler serves vendor function codes and any function whose optional handler a device does not implement. The e2e suite now fails if a client function is not served by the server. Writing that check found a client bug: `SupportsFunction(FC20)` could never succeed.

## Changes

### Added

- **Server handlers for FC08, FC17, FC20, FC21 and FC24**, as optional interfaces like FC07 or FC22:
  - `DiagnosticsHandler` gets every sub-function, standard or vendor, with its data. The server echoes the sub-function.
  - `ReportServerIDHandler`: the server adds the byte count.
  - `ReadFileRecordHandler` and `WriteFileRecordHandler` get every sub-request in order.
  - `FIFOQueueHandler`: the server encodes the byte count and the FIFO count.

  The new request types are `DiagnosticsRequest`, `ReportServerIDRequest`, `ReadFileRecordsRequest`, `WriteFileRecordsRequest` and `FIFOQueueRequest`. The server parses and validates each request before the handler sees it:
  - FC20 and FC21: byte count, reference type 6, file number, record number 0..9999 and record length.
  - FC20: a response that would not fit in one PDU gets exception 3.
  - FC24: more than 31 values gets exception 3.

  Malformed requests close the connection. A response that does not fit, or FC20 records of the wrong length, get Server Device Failure. A Diagnostics handler can return `ErrNoResponse` to leave Force Listen Only Mode unanswered, as a serial-line device does.
- **`RawRequestHandler`** (removed again in v1.7.1) (`HandleRawRequest(ctx, *RawRequest) ([]byte, error)`). The handler gets the request PDU after the function code and returns the response PDU after the function code. It serves:
  - vendor and user-defined function codes;
  - FC43 with an MEI type other than 14;
  - every standard function whose optional handler the `RequestHandler` does not implement, FC07, FC0B, FC0C, FC22, FC23 and FC43 included.

  This lets a device answer from a recording. FC01 to FC06, FC15 and FC16 never reach it, and a response over 252 bytes gets Server Device Failure.
- **Completeness guard.** `TestE2E_EveryClientFunctionIsServed` checks by reflection that every exported `Client` request method is in the e2e operation list. It then runs every one of them against the server over `tcp://` and `tcp+tls://` and requires success. The list has no "not served" marker any more, so a new client function without server support fails the suite.
- Tests for the new functions:
  - end to end: every sub-function and counter; listen-only silence; 250-, 251- and 252-byte limits; several file sub-requests; all-or-nothing writes; 31 and 32 FIFO values; the raw handler as vendor handler and as fallback;
  - eight clients at once with failing requests, run under `-race`;
  - in-process validation of every malformed or out-of-range request;
  - a new fuzz target, `FuzzServerFunctions`.
- **Interop against modbus-interop v0.2.0** (contract 1.1, PyModbus 3.16.1), with the images pinned by the digests of its release:
  - Reference clients → go-modbus server: their own `diagnostics`, `report-server-id`, `read-file-record`, `write-file-record` and `read-fifo-queue` operations where they have them (PyModbus all five, libmodbus and tokio-modbus FC17, NModbus FC21), and raw PDUs for FC08, FC20, FC21 and FC24 from every client that can receive them (`clientRawAnyResponse`; libmodbus cannot). Outcomes, values and the device state are checked, and typed results are compared with what the client gets from a reference server.
  - go-modbus client → reference servers (`TestClientMoreFunctions`): Diagnostics against PyModbus and NModbus; Report Server ID, file records (two sub-requests, a write read back on a second connection) and FIFO queues against PyModbus; Illegal Function from the servers without them.
  - The go-modbus interop device serves FC08, FC17, FC20, FC21 and FC24 from the fixture of the image, no longer from data of its own.

### Fixed

- **`SupportsFunction` / `ProbeFunction` for FC20 never reported support.** The probe's validator expected `[3, 0x06, hi, lo]`. The specification's response is `[4, 3, 0x06, hi, lo]`: response data length, file response length, reference type, then the register. Any compliant device was therefore reported as `ProbeValidationFailed`. The validator now checks the correct layout, and its unit tests, which encoded the same mistake, were corrected.
- FC22, FC23, FC07, FC0B and FC0C without their optional handler now reach the raw request handler when there is one. Without one they still get Illegal Function, as before.

### Changed

- With no `RawRequestHandler`, FC43 checks first whether a `DeviceIdentificationHandler` exists and only then whether the request is long enough. A short FC43 request to a device without one now gets Illegal Function instead of closing the connection, like every other function without a handler.

### Docs

- INTEROPERABILITY.md: server column for FC08, FC17, FC20/21 and FC24; the server's validation rules for them; the interop coverage.
- README and API.md: the new handler interfaces and the raw request handler. API.md also corrects the FC0B/FC0C handler signatures, which return `*CommEventCounterResponse` and `*CommEventLogResponse`.
- ARCHITECTURE.md: server file layout. OBSERVABILITY.md: metrics for `ErrNoResponse` and raw-handled requests.

### Unchanged

- Client API and wire format, apart from the FC20 probe fix. A server whose handler implements none of the new interfaces answers as in v1.6.1, apart from the short FC43 request above.

---

## v1.6.1

**Date:** 2026-10-14
**Previous release:** v1.6.0

## Summary

Test-only release: the interop suite no longer fails at random in `TestClientWrites`. The library is unchanged from v1.6.0.

## Changes

### Fixed

- **Interop suite: "the server reports the last write as …".** An interop run on main failed in `TestClientWrites` (FC15 against tokio-modbus and NModbus, FC05 against digitalpetri), and the next run passed with no change. Every write had succeeded and read back correctly; the check that failed compares the last write with the reference server's request events. The servers report those events through the container log, which reaches the harness asynchronously. The check waited for one event of the function and took the newest one present, so it could see an older write (write 3 of 6 for FC15, write 2 of 5 for FC05). It now waits until the server has reported every request the test sent with that function. The `as-the-server-saw-it` read check had the same race through its count of earlier requests; it now waits for the rejected read itself, which is logged after every earlier request. No interop scenario or expectation changed.

### Unchanged

- Library code, wire format and API: identical to v1.6.0.

---

## v1.6.0

**Date:** 2026-10-14
**Previous release:** v1.5.0

## Summary

One addition to the client: a PDU tap. A client can hand the raw request and response PDUs of every answered request, with the time the response arrived, to a callback. It is what a recorder needs to capture a device and replay it later (`otfabric/go-modbus-capture`); until now only unit id, function code, duration and error were observable. Nothing else changes.

## Changes

### Added

- **`Config.PDUTap`** (also `ObservabilityConfig.PDUTap` for `NewConfig`), of the new interface type **`PDUTap`** with one method, `OnPDU(ctx, PDUExchange)`, and the adapter **`PDUTapFunc`**. **`PDUExchange`** holds the unit id, the request PDU as sent, the response PDU as received (function code + data, no transport framing; both are copies the tap owns) and `Received`, read with `time.Now` when the response left the transport, so it carries a monotonic reading.
- The tap is called synchronously, once per answered request, from the one place every request passes (`executeRequest`), so it covers every client method on every transport, the probe helpers and the `sunspec` and `codec` helpers. Methods that send several requests report each: `ReadAllDeviceIdentification` reports every FC43 page as received, `WriteRegisterBit` and `UpdateRegisterMask` the read and the write. Under a `RetryPolicy` only the attempt that returned the response is reported.
- It is called before the method validates the response. Exception responses are reported, and so is a response the method then rejects (a wrong byte count, a wrong echo); the method's error tells the caller whether the response was usable. The `ctx` passed to `OnPDU` is the caller's, so a recorder can tie an exchange to the call that caused it.
- It is not called for a request refused by `AllowedFunctionCodes`, a transport error or timeout, or a response with another unit id or with a function code that is neither the request's nor its exception code.

### Unchanged

- Wire format, server, codecs and metrics. A client without `PDUTap` behaves as in v1.5.0: nothing is copied and no time is read.

---

## v1.5.0

**Date:** 2026-10-14
**Previous release:** v1.4.2

## Summary

One addition to the client: a function code allow-list. A client can be limited to the function codes it is meant to send, for example to make it read-only. Nothing else changes.

## Changes

### Added

- **`Config.AllowedFunctionCodes`** (also `ExecutionConfig.AllowedFunctionCodes` for `NewConfig`). When the list is set, a request with a function code that is not on it is refused before anything reaches the transport: nothing is sent, no connection is dialled, the `RetryPolicy` is not consulted, and the client stays usable. Nil or empty, the default, means no restriction. The check sits at the one place every request passes, so it covers every client method on every transport, the probe helpers (`SupportsFunction`, `SupportsDeviceIdentification`, `ProbeFunction`), and the `sunspec` and `codec` helpers. A read-only client for registers: `AllowedFunctionCodes: []modbus.FunctionCode{modbus.FCReadHoldingRegisters, modbus.FCReadInputRegisters}`. Until now the only way to stop a request was to panic in `ClientMetrics.OnRequest` and recover.
- **`ErrFunctionCodeNotAllowed`.** The error of a refused request wraps it and names the function code ("modbus: function code not allowed: Write Single Register (0x06)"). It is returned whether the client is open or not. `ProbeFunction` returns it as an error, not as a probe result: it says nothing about the device.
- `New` and `ValidateConfig` reject a list that holds 0x00 or a code with the exception bit set (0x80..0xFF) with a `*ConfigurationError` for the field `AllowedFunctionCodes`. `New` copies the list; changing the slice afterwards has no effect.

### Metrics

- A refused request is reported like any other failed request: `ClientMetrics.OnRequest`, then `OnError` with the error that wraps `ErrFunctionCodeNotAllowed`. Every `OnRequest` still gets exactly one outcome. `AttemptMetrics` is not called, as there is no transport attempt.

### Notes

- Each request is checked on its own. `WriteRegisterBit` and `UpdateRegisterMask` read a register (FC03) before they write it (FC06): with only the reads allowed, the read is sent and the write is refused.
- Function code 0x08 (Diagnostics) covers sub-functions that change the state of a device (restart communications, clear counters, force listen-only mode). The list works on function codes, not on sub-functions: leave 0x08 out of a list that must be read-only.

### Unchanged

- Wire format, server and codecs. A client without `AllowedFunctionCodes` behaves as in v1.4.2.

---

## v1.4.2

**Date:** 2026-10-13
**Previous release:** v1.4.1

## Summary

Test-only release: the interop suite no longer fails when a port it picked is taken before it can bind it. The library is unchanged from v1.4.1.

## Changes

### Fixed

- **Interop suite: "bind: address already in use".** The interop run on the v1.4.1 commit failed in `TestServerScenarios/nmodbus` before any Modbus traffic: the go-modbus device could not listen on the port the harness had picked for it. The harness picked a free port on loopback and then bound it on all interfaces (the reference clients run in containers and reach the device through the Docker bridge); a port can be free on loopback and in use on another interface. The port is now picked on the address that is bound, and starting the go-modbus device or publishing the port of a reference server is retried on a new port when the port turns out to be taken. No interop scenario or expectation changed.

### Unchanged

- Library code, wire format and API: identical to v1.4.1.

---

## v1.4.1

**Date:** 2026-10-13
**Previous release:** v1.4.0

## Summary

One fix in the `sunspec` package: a SunSpec model that does not fit in the address space is always reported as an invalid model chain. Nothing else changes.

## Changes

### Fixed

- **`sunspec.ReadModelHeaders` (and `Discover`, which uses it) reported the same fault three ways.** A model that leaves no room for the header after it was reported differently depending on the exact length the device announced: `ErrSunSpecModelChainInvalid` when it ended on register 65535, `ErrProtocolError` when it ran past it, and a parameter error from the next read ("range 0xFFFF+2 overflows address space") when it ended on register 65534. All three are now `ErrSunSpecModelChainInvalid`, and the last no longer attempts the read. The same holds for a base address that leaves one register for the first header (65533). A caller that matched `ErrProtocolError` for a model running past the address space must match `ErrSunSpecModelChainInvalid` instead; discovery failed in every case and still does.
- An end model on the last two registers (65534 and 65535) is accepted, as before: nothing has to follow it.

### Unchanged

- Wire format, client, server and codecs.

---

## v1.4.0

**Date:** 2026-10-13
**Previous release:** v1.3.0

## Summary

One addition to the server: a handler can leave a request unanswered. Nothing else changes.

## Changes

### Added

- **`ErrNoResponse`.** A handler method that returns it makes the server send nothing for that request and keep the connection; the client runs into its timeout. It is meant for a device that must stay silent: the units behind a gateway that received a broadcast (unit id 0), or a device simulated as unresponsive. Requests the client sent after the unanswered one are served as usual. `ServerMetrics.OnError` is called with `ErrNoResponse`. It applies to every handler interface, including the optional ones. Until now a handler could only answer with a response or an exception.

### Tests

- The dispatch loop and a pipelined exchange over TCP with an unanswered request in the middle.

### Unchanged

- Wire format, the client, codecs and the `sunspec` package. A handler that does not return `ErrNoResponse` behaves as before.

---

## v1.3.0

**Date:** 2026-10-10
**Previous release:** v1.2.1

## Summary

A robustness release. New end-to-end, chaos (fault-injecting proxy) and stress test suites exposed defects in how the client and the server behave when things go wrong: timeouts, lost or stalled connections, cancellation, shutdown, restarts. All of them are fixed. No exported identifier was removed or changed, but several fixes change behaviour a caller can observe; they are listed under **Behaviour changes**. The most important one: a Modbus/TCP client could return the tail of an earlier, timed-out response as the data of a later request.

## Changes

### Behaviour changes

- **A Modbus/TCP connection is closed after a timeout or a framing error.** On `tcp://` and `tcp+tls://` a connection is never reused after an error that can leave it in the middle of a frame or out of step with the server: a timeout (configured `Timeout`, context deadline, cancellation), a short read, an invalid MBAP header, a response from the wrong unit or for the wrong function, a response whose length contradicts its content, or a transport error. The next request runs on a new connection (visible as a new TCP connection on the server, and as the transaction ID restarting at 1). A well-formed exception response does not close the connection. Serial-framed transports (`rtu`, `ascii`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`) and `udp` keep their link across timeouts and bad frames, as before, and now replace it when the link itself is down (EOF, reset).
- **An open client stays open and reconnects by itself.** Between `Open` and `Close` no request returns `ErrClientNotOpen`. When the client has no usable connection the next request dials one — also without a `RetryPolicy`, where a client used to keep a dead connection until it was closed and opened again. The request that hits a dead connection still fails (unless a `RetryPolicy` retries it); the following one succeeds on a new connection. A failed dial fails that request only.
- **Context cancellation is honoured in flight.** Cancelling a request's context returns promptly with `context.Canceled` (it used to return when `Timeout` expired, as `ErrRequestTimedOut`). A context that is already cancelled or expired when the call starts returns `ctx.Err()` without sending anything (the request used to be sent, and could succeed). An expiring deadline is still `ErrRequestTimedOut`. A caller waiting for its turn on a single connection now gives up when its context ends.
- **`Close` interrupts requests.** `Client.Close` closes the connections requests are running on, also in a pool, and ends the wait between two retry attempts: those requests return promptly with `ErrClientNotOpen` (pooled requests used to run until their timeout, and could report a private "connection pool is closed" error).
- **`AttemptMetrics.OnRetryDial`** is also called, with attempt 0, when a request re-dials because the client had no usable connection. A failed re-dial ends that request, as before; the difference is that the next request dials again.
- **`ServerConfig.Timeout` is an idle timeout only.** It limits how long the server waits for a request while it has none to serve. It no longer cuts off the response of a handler that runs longer than `Timeout`; each response is written under its own deadline.
- **Handler contexts are cancelled when the client disconnects**, also while the handler is running (as documented). A handler that honours its context now returns early in that case, and the connection's `MaxClients` slot is freed. A client that only shuts down its sending side is treated as disconnected. Because the server now reads a connection while a handler runs, a client that disconnects mid-request is noticed immediately rather than at the next read.
- **`ServerMetrics`**: a request with a function code the server does not know is reported as `OnError` with `ErrIllegalFunction` (it was `OnResponse`); a response too large to send is `OnError` with `ErrServerDeviceFailure`. The exception on the wire for an unknown function code is unchanged.
- **The server answers a wrong byte count with exception 3.** An FC15, FC16 or FC23 request whose byte count is not the one its quantity asks for is answered with *Illegal Data Value*, as the specification prescribes (V1.1b3, figures 21, 22 and 27), and so is one with quantity 0 and no data at all. The server used to close the connection. The byte count is checked together with the quantity, before the address range. A request whose byte count is right but whose data has another length is still a framing error and closes the connection.
- **`ReadDeviceIdentification`** follows `MoreFollows` for as long as the device continues from a new object ID (up to 256 pages; it used to give up after 32). A device that sends the reader back to an object ID already requested is a protocol error ("pagination stuck"), now also when the loop spans several pages.

### Fixed

Client:

- **Wrong data after a timeout.** A response that arrived, in whole or in part, after its request had timed out stayed in the connection's stream; a later request could be answered with its bytes. See the first behaviour change.
- **Client dead after a failed reconnect.** With a `RetryPolicy`, a request whose reconnect failed (server down, TLS handshake reset) left the client returning `ErrClientNotOpen` for good; `Open` did not help.
- **`ErrClientNotOpen` for concurrent callers.** While one goroutine's request was being retried on a single connection, every other goroutine's request failed at once with `ErrClientNotOpen`. They now wait for their turn.
- **Half-open connections were never replaced.** A single-connection client whose connection went dark (server power cycle, NAT timeout) timed out on every request forever unless `RetryOnTimeout` was set.
- **Pool: callers waiting for a connection were stranded** when the connections in use failed and were discarded; they waited until an unrelated request returned a connection, forever if none did. Waiters are now woken on discard and on a failed dial.
- **Pool: connection leak on `Close`.** A request finishing while `Close` ran could put its connection back into the pool after it had been emptied, leaving the socket open.
- **Cancellation ignored**, and **`Close` not interrupting pooled requests or a retry back-off**: see the behaviour changes.
- **Oversized writes reported as a transport error.** `WriteRegisters`, `WriteRegisterBytes`, `WriteCoils` and `ReadWriteMultipleRegisters` converted the number of values to 16 bits before checking it, so 32769 registers or 65537 coils passed validation and failed in the transport with "invalid mbap length". They now return a `*ParameterError`.
- **FC43 limited to 32 pages**, although a device (including this library's server) may legitimately need more.

Server:

- **Data race when a stopped server was started again.** The accept loop of the previous run was not waited for by `Stop`/`Shutdown` and read the listener while `Start` replaced it; it could also keep accepting on the new listener. `Stop`/`Shutdown` now wait for the accept loop, and each `Start` gets its own listener, stop context and wait group.
- **Handler context not cancelled on disconnect**, and a blocked handler holding its `MaxClients` slot until the server stopped.
- **Slow handler's response dropped**: the deadline armed for reading a request also covered writing its response, so a handler slower than `Timeout` (or a request arriving late in the idle window) lost its response and the client timed out; `OnResponse` was reported nevertheless.
- **Invalid oversized frames.** An FC43 object too large for one response (245 bytes or more) and an FC0C event log too large for one response were sent as frames longer than the protocol allows. The server now answers with a *Server Device Failure* exception and logs the cause; this applies to any response that does not fit.
- **Unknown function codes counted as successful responses** in `ServerMetrics`.
- **Connection closed on a byte count that does not match the quantity** (FC15, FC16, FC23) instead of an exception 3: see the behaviour changes. Found by the interop suite: libmodbus, PyModbus and digitalpetri/modbus answer with the exception.

Documentation:

- API.md named SunSpec functions and constants that do not exist (`sunspec.DetectSunSpec`, `ReadSunSpecModelHeaders`, `DiscoverSunSpec`, root-package `SunSpec*` constants). It now documents `sunspec.Detect`, `sunspec.ReadModelHeaders`, `sunspec.Discover`, `sunspec.MarkerReg0` and friends, and the adapter `*Client` needs to satisfy `sunspec.Reader`.

### Tests

- **End-to-end matrix** (`e2e_*_test.go`): every client function against the library's own server over `tcp` and `tcp+tls`, including limits, error paths, metrics, TLS roles and server lifecycle. `e2e_matrix_test.go` holds the index.
- **Chaos suite** (`chaos_*_test.go`): a fault-injecting proxy between a real client and a real server (latency, fragmentation at every byte boundary, coalescing, black holes, truncation, RST/FIN before, during and after a request, half-open connections, duplicated, stale and reordered frames, corruption of every MBAP header field, refused and reset connections), plus handlers that are slow, fail, panic or block, and server restarts. A self-checking workload verifies that every successful call returns the caller's own data, that failures have the expected error class, that the client recovers by itself, that writes are applied as sent (at most once without a `RetryPolicy`), that nothing leaks and that metrics are consistent. `TestChaosFaultMatrix` applies each fault to exactly one frame; `chaos_regression_test.go` pins each defect fixed in this release.
- **Stress suite** (`stress_*_test.go`): 128 goroutines on one pooled client, more clients than `MaxClients`, Open/Close/request races, `Close` with requests in flight, server Stop/Shutdown/restart under load, cancellation storms, slow-loris peers and invalid MBAP headers.
- The suites take about 15 s under `-race` in a normal run. **`make soak`** runs them for longer: `MODBUS_CHAOS_DURATION` and `MODBUS_STRESS_DURATION` (Go durations, `SOAKTIME=2m` each by default) make the scenarios loop with a new seed per round; a failing round logs its seed, and `MODBUS_CHAOS_SEED=<seed>` replays it.
- **Interop suite** (`interop/`, build tag `interop`, `make interop`, the Interop workflow): the client against the servers of five independent stacks (libmodbus v3.2.0, PyModbus 3.15.0, digitalpetri/modbus 2.1.6, NModbus 3.0.83, tokio-modbus 0.17.0), and their clients against a go-modbus server, using the container images of otfabric/modbus-interop. [INTEROPERABILITY.md](INTEROPERABILITY.md) is new and records what is implemented, how the server answers invalid requests and the result per stack.
- The TLS server tests generate their role certificate at run time; the embedded one would have expired on 2026-11-01.

### Unchanged

- Wire format, exported API, codecs and the `sunspec` package.

---

## v1.2.1

**Date:** 2026-10-09
**Previous release:** v1.2.0

## Summary

Patch release: fixes a data race in the server when a client connects while the server is stopping. No API or wire-semantics changes.

## Changes

### Fixed

- **Server stop racing a new connection.** A client connecting while `Stop()`/`Shutdown()` ran could register its handler with the server's wait group after shutdown had started waiting on it (a data race, and a handler that shutdown did not wait for). The handler is now registered under the server lock.

### Tests

- New stress test (`TestServerStop_ConcurrentWithAccept`) that reproduces the race under `-race`.

### Unchanged

- Client, codecs, sunspec and all transports are identical to v1.2.0.

---

## v1.2.0

**Date:** 2026-10-09
**Previous release:** v1.1.3

## Summary

Adds a **Modbus ASCII** client transport: `ascii://<device>` for serial lines and `asciiovertcp://<host:port>` for serial-to-Ethernet bridges. Existing transports and wire behaviour are unchanged; two behaviour changes are listed under **Changed** (function probing and 48-bit codec range checks).

## Changes

### Added

- **`ascii://<device>`** — Modbus ASCII over serial (RS-232 / RS-485). Uses the same `Speed`, `DataBits`, `Parity` and `StopBits` settings as RTU. Defaults: 19200 bps, **7 data bits**, no parity, 2 stop bits without parity or 1 with, 1 s request timeout.
- **`asciiovertcp://<host:port>`** — Modbus ASCII framing tunnelled over TCP. Supports connection pooling (`MaxConns > 1`) like the other TCP-based transports.
- **`ErrBadLRC`** — returned when a received ASCII frame fails its LRC check (the ASCII counterpart of `ErrBadCRC`; not retried).
- **`TransportASCII`**, **`TransportASCIIOverTCP`** — new `TransportKind` values reported by `Client.Info()`.
- **Framing** — frames are `:` + hex(unit, function, data, LRC) + CR LF. The receiver discards bytes before the start delimiter, restarts on a `:` received mid-frame, accepts lower-case hex, and drops a late response left over from a timed-out request.

### Changed

- **`SupportsFunction` / `SupportsDeviceIdentification` — behaviour change.** They now answer "does the unit implement this function?". Previously any well-formed exception counted as supported, so a device answering *Illegal Function* — or a gateway answering *Gateway Target Device Failed to Respond* for an absent unit — was reported as supporting every probed function. An exception now counts only when it shows the function was recognised (Illegal Data Address, Illegal Data Value, Server Device Failure, Acknowledge, Server Device Busy, Memory Parity Error). `ProbeFunction` is unchanged and still reports the exact outcome and exception code.
- **FC08 probe** — a device that correctly echoes *Return Query Data* is now reported as supporting diagnostics. The probe previously accepted only an exception response.
- **48-bit codecs reject out-of-range values.** `uint48` and `int48` `EncodeRegisters` return `*CodecValueError` for values that do not fit in 48 bits instead of silently truncating them (for example `1<<47` used to encode as the most negative int48).
- **modbus-cli** — `--data-bits` now defaults to `0` (auto: 8 for RTU, 7 for ASCII) instead of `8`. RTU behaviour is unchanged; pass `--data-bits 8` for an 8-bit ASCII link.

### Fixed

- **Client stayed alive after `Close()` during a retry.** With a retry policy on a single connection (serial, TLS, or `MaxConns <= 1`), closing the client while a request was failing let the retry re-dial and run on a new connection that was never closed. The request now fails with `ErrClientNotOpen` and nothing is re-dialled.
- **Probe metrics on cancellation.** `SupportsFunction` and `ProbeFunction` called `ClientMetrics.OnRequest` without any outcome callback when the request was cancelled or its deadline expired. Every `OnRequest` is now followed by exactly one outcome.
- **RTU response cut short after its header.** A response that ended right after the header (including FC18 FIFO responses) was returned as a bare `io.EOF`, which the retry policy treats as a dropped connection. It is now `ErrShortFrame`, like every other truncated frame.
- **Server metrics for unimplemented optional functions.** A request for FC07, FC0B, FC0C or FC43 on a handler that does not implement the matching optional interface was counted as `ServerMetrics.OnResponse`; it is now `OnError` with `ErrIllegalFunction`, as FC23 already was. The exception response on the wire is unchanged.
- **`int48` / `int64` codecs** — a wrong register count passed directly to `DecodeRegisters` reported the unsigned codec's ID (`uint48/…`, `uint64/…`) in `CodecRegisterCountError.Codec`.

### Tests

- Statement coverage of the library packages raised from 86% to 99%, including serial `rtu://` and `ascii://` clients exercised end to end on a pseudo-terminal (Linux and macOS). A `codecov.yml` sets the project target.

### Unchanged

- Server transports (TCP, TLS), sunspec and every other function code behave as in v1.1.3.

---

## v1.1.3

**Date:** 2026-07-30
**Previous release:** v1.1.2

## Summary

Patch release: bump go-serial to v0.1.6. No API, behaviour, or wire-semantics changes.

## Changes

### Dependencies

- **go-serial** — `v0.1.5` → **v0.1.6** (docs/tooling; no serial API change).

### Unchanged

- Library API, codec, sunspec, server/client behaviour, and supported function codes are identical to v1.1.2.

---

## v1.1.2

**Date:** 2026-07-30
**Previous release:** v1.1.1

## Summary

Patch release: align the README Go version with `go.mod`, document write retry at-least-once semantics, add thin `ERRORS.md` / `OBSERVABILITY.md` guides, trim README overlap with `API.md`, and harden the Makefile (`govulncheck`, isolate from a parent `go.work`). No API, behaviour, or wire-semantics changes.

## Changes

### Documentation

- **ERRORS.md** — Short error taxonomy: library/transport failures vs wire Modbus exceptions; quick-reference table; pointers into `API.md` § 4 and retry notes.
- **OBSERVABILITY.md** — Silent-by-default logging, debug frame-payload caveats, `ClientMetrics` vs optional `AttemptMetrics`; pointers into `API.md` § 5–6.
- **README** — Install floor corrected from Go 1.21 to **Go 1.23** (matches badge / `go.mod`); links to the new guides; Logging / Error / Metrics sections trimmed.
- **README** — New **Project structure** section (top-level folders and key docs).
- **README** — Retry, Pool sections trimmed to short summaries that point at `API.md`.
- **API.md § 7** — New **Write operations and at-least-once delivery** note: retries apply to reads and writes alike; the classifier does not inspect function code; a retry after bytes may have been sent can deliver a write at least once. Prefer `NoRetry` / nil policy (or application-level idempotency) for non-idempotent writes.
- **Godoc** — `Config.RetryPolicy` and public/internal `RetryPolicy` document the same write-safety caveat.

### Build / tooling

- **Makefile `vuln`** — `govulncheck ./...`, included in `make check`.
- **Makefile** — exports `GOWORK=off` so checks ignore a parent `otfabric/go.work` that does not list this module.

### Unchanged

- Retry defaults remain `nil` / `NoRetry()`. No change to retry classification or when writes are retried — behaviour is documented only.
- Library API, codec, sunspec, server/client behaviour, and supported function codes are identical to v1.1.1.

---

## v1.1.1

**Date:** 2026-07-08
**Previous release:** v1.1.0

## Summary

Patch release preparing the repository for public open-source release under the MIT License: standardized root license and SPDX headers, normalized README badges for a public GitHub repo, and a dependency bump of `github.com/otfabric/go-serial` to the latest public v0.1.5. No API, behaviour, or wire-semantics changes.

## Changes

### License & open-source hygiene

- **LICENSE** — Replaced `LICENSE.txt` with a root-level `LICENSE` file using standard MIT text (`Copyright (c) 2026 OT Fabric`).
- **SPDX headers** — Added `// SPDX-License-Identifier: MIT` to all first-party `.go` source files (141 files).
- **README** — License section normalized to point at [LICENSE](./LICENSE).

### README badges

- **Standardized badge block** — Reordered and updated badges for public release: Go version (`1.23+`, from `go.mod`), pkg.go.dev, License, CI, Codecov, Release.
- **Go Reference** — Added pkg.go.dev badge linking to `github.com/otfabric/go-modbus`.
- **Codecov** — Removed embedded `?token=...` from the badge URL; uses the public `codecov.io/gh/otfabric/go-modbus` endpoint (works after repo is public and first upload completes).
- **Go Report Card** — Removed; the service is no longer maintained.
- **Release badge** — Normalized to `label=release`.

### Dependencies

- **go-serial** — Bumped from v0.1.3 to v0.1.5 (`github.com/otfabric/go-serial`).

### Unchanged

- No breaking changes. Library API, codec, sunspec, server/client behaviour, and supported function codes are identical to v1.1.0.

---

## v1.1.0

**Date:** 2026-07-05
**Previous release:** v1.0.4

## Summary

**Server-side Read Device Identification (FC43) and a full back-to-back conformance suite.** The server now supports FC43 / MEI type 0x0E (Read Device Identification) via a new optional `DeviceIdentificationHandler` interface, with the server owning all MEI framing, category filtering, ordering, and MoreFollows/NextObjectID pagination. This completes server-side coverage of the target function-code set (FC1–6, 15, 16, 22, 23, 43) used to exercise gateways with `modbusctl`. Alongside the feature, a comprehensive client-vs-server back-to-back test suite is added (deterministic conformance, property-based differential testing, and native fuzzing) and normal unit-test coverage is expanded, raising core package coverage from ~79% to ~88%. Additive change only — no existing API, behaviour, or wire semantics change.

## Changes

### Server — FC43 Read Device Identification

- **New optional interface** — `DeviceIdentificationHandler` with `HandleDeviceIdentification(ctx, *DeviceIdentificationRequest) (*DeviceIdentificationResponse, error)`. If the `RequestHandler` also implements it, FC43 is dispatched to it; otherwise the server returns `Illegal Function`.
- **Server-owned framing** — The handler returns the complete object set plus a conformity level; the server performs MEI validation (only 0x0E accepted), Read-Device-ID-code validation (basic/regular/extended/individual), category filtering, object-ID ordering, single-response PDU sizing, and stream pagination via MoreFollows / NextObjectID. Individual access to an unknown object returns `Illegal Data Address`.
- **Conformity derivation** — When the handler leaves `ConformityLevel` unset (0), the server derives a sensible level from the object set and advertises individual access.
- **Dispatch** — `server_transport.go` routes `FCEncapsulatedInterface` to the new `handleReadDeviceIdentification`.

### Tests — back-to-back conformance suite

- **Harness** (`backtoback_test.go`) — Reference in-memory device implementing every server handler interface, `startPair` helper for connected client/server pairs over TCP and TCP+TLS on ephemeral ports, a `forEachTransport` matrix runner, and MBAP invariant assertion helpers.
- **Deterministic conformance** (`conformance_test.go`) — Per-FC round-trip / echo / packing / boundary / exception tables across the TCP and TLS matrix, including FC22/23/43 semantics.
- **Adversarial server branches** (`conformance_adversarial_test.go`) — Raw-TCP malformed frames for FC05/06/15/16/22/23/43 asserting correct exception codes or link close on protocol errors.
- **Property-based** (`property_test.go`) — Seeded randomized differential testing against a shadow model for read/write/mask/read-write-multiple, plus randomized FC43 pagination reassembly.
- **Fuzzing** (`fuzz_test.go`) — `FuzzServerRequest` (arbitrary PDUs to a running server) and `FuzzClientResponseParse` (arbitrary bytes to the client parser) with seed corpora; seeds run as regular tests under `go test`.

### Tests — expanded unit coverage

- **Programmable mock server** (`mockserver_test.go`) for scripting adversarial client-facing responses.
- **Client protocol/response validation** (`client_protocol_test.go`) — wrong FC, byte-count and echo mismatches, and error branches for FIFO, read/write-multiple, file records, and register-byte writes.
- **Diagnostics & probing** (`client_diag_test.go`) — FC08 wrappers (happy + bad-length), `Diagnostics`, `ReadExceptionStatus`, comm-event counter/log, `ReportServerID`, and `ProbeFunction`/`SupportsFunction` outcomes.
- **Serial wrapper** (`serial_test.go`) — configuration and not-open error paths that need no hardware.
- **Construction/dial errors** (`construction_errors_test.go`) — client and server config validation plus TCP/RTU/TLS dial and listen failures.
- **Coverage** — Core package statement coverage increased from ~79.2% to ~88.0%; `go test -race`, `go vet ./...`, and `golangci-lint` are clean.

### Build / CI

- **Makefile** — New `fuzz` target running both fuzz targets for a configurable `FUZZTIME` (default 30s).
- **ci.yml** — Added an opt-in `fuzz` job (`make fuzz FUZZTIME=5m`) gated behind a `workflow_dispatch` boolean input `run_fuzz` (default `false`), so it runs only on a manual trigger with the toggle enabled and keeps push/PR CI fast; seed corpora still run as unit tests in the main job.

### Documentation

- **README.md** — Server capabilities table and notes updated for FC43 and its optional handler.
- **API.md** — Documented `DeviceIdentificationHandler` and its request/response types, and the server's auto-framing/pagination behaviour.

### Examples

- **examples/tcp_server** — `exampleHandler` now implements `DeviceIdentificationHandler`, serving static identification objects.

### Unchanged

- No breaking changes. FC43 support and all new tests are additive; existing library API, codec, sunspec, wire behaviour, and previously supported function codes are identical to v1.0.4.

---

## v1.0.4

**Date:** 2026-03-23
**Previous release:** v1.0.3

## Summary

**Binary name fix.** The binary name is now correctly set to `modbus-cli` iso `sclgen`.

---

## v1.0.3

**Date:** 2026-03-23
**Previous release:** v1.0.2

## Summary

**CLI overhaul.** The `modbus-cli` command line tool is migrated from `flag` to [cobra](https://github.com/spf13/cobra), gaining shell completion (bash, zsh, fish, powershell), a `version` subcommand with full build metadata, and structured help. Build-time version injection switches from an embedded `version.txt` to ldflags (`version`, `tag`, `commit`, `buildDate`). The Go module minimum version is bumped to 1.23. CI and release workflows are updated to the v2 shared workflows with multi-version testing and a separate binary release job for `modbus-cli`.

## Changes

### CLI — cobra migration

- **Framework** — Replaced `flag` with `github.com/spf13/cobra`. All existing flags are preserved as persistent cobra flags with identical names and defaults.
- **Shell completion** — Built-in `completion` subcommand generates completion scripts for bash, zsh, fish, and powershell. Flag values (`--parity`, `--endianness`, `--word-order`) and operation prefixes (`rc:`, `rh:`, `scan:`, etc.) have custom completion functions.
- **Help** — Cobra-generated help replaces the monolithic `displayHelp()`. The `Long` description includes the full operations reference; examples are shown via the `Example` field.
- **Backward compatible** — Operations are still passed as positional arguments using the existing colon-separated DSL. No command syntax changes.

### CLI — version subcommand

- **`modbus-cli version`** — Prints version, tag, commit, and build date. All four fields are injected via ldflags at build time; without ldflags (e.g. `go run`) sensible defaults are shown (`dev`, `none`, `unknown`).
- **Removed** — `cmd/modbus-cli/version.txt` deleted. The `--version` / `-v` flag is removed; use the `version` subcommand instead.
- **ldflags contract** — `-s -w -X main.version=${VERSION} -X main.tag=${TAG} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}`.

### CI/CD

- **ci.yml** — Updated to shared workflow `otfabric/.github/.github/workflows/go-ci.yml@v2`. Explicit Go version matrix: 1.23, 1.24, 1.25, 1.26.
- **release.yml** — Split into two jobs: `release-package` (library, `go-package-release.yml@v2`) and `release-modbus-cli-binary` (CLI binary, `go-binary-release.yml@v2` with ldflags injection). Major tag update disabled.

### Build

- **Makefile** — `build-cmd` derives `VERSION`, `TAG`, `COMMIT`, and `BUILD_DATE` from git and injects them via ldflags. All four variables are overridable (`?=`). Fixed pre-existing `BIN_DIR` trailing-space bug caused by inline comment.

### Dependencies

- **Go** — Minimum version bumped from 1.21 to 1.23.
- **go-serial** — Bumped from v0.1.2 to v0.1.3.
- **cobra** — Added `github.com/spf13/cobra` v1.10.2 (and transitive deps `spf13/pflag`, `mousetrap`).

### Documentation

- **README.md** — CLI help output updated: `version` subcommand description changed to "Print build version information"; `--version` flag removed from flags listing.

### Unchanged

- No changes to the Modbus library API, codec, sunspec, or server. All types, functions, and constants are identical to v1.0.2.

---

## v1.0.2

**Date:** 2026-03-21
**Previous release:** v1.0.1

## Summary

Patch release: **unit test coverage expansion** and **CI/CD simplification**. Four new test files add ~700 lines of coverage across the codec client API, ADU wire encoding, and protocol error paths. CI and release workflows are replaced with org-level reusable workflows from `otfabric/.github`. The `go-serial` dependency is bumped to v0.1.2. No API or behavioural changes.

## Changes

### Tests

- **codec/client_test.go** — New. Covers `ReadFromClient`, `WriteToClient`, `ReadRuntimeFromClient`, `WriteRuntimeToClient`, `DecodeWithDescriptor`, `EncodeWithDescriptor`, and their error paths (nil codec, read/write failures, zero descriptors, encode errors).
- **coverage_extra_test.go** — New. Additional edge-case coverage across the codebase.
- **internal/adu/wire_test.go** — New. ADU wire encoding round-trip and boundary tests.
- **internal/protocol/errors_test.go** — New. Protocol error type and sentinel tests.

### CI/CD

- **ci.yml** — Replaced inline multi-version matrix workflow with the shared reusable workflow `otfabric/.github/.github/workflows/go-ci.yml@v1`.
- **release.yml** — Replaced inline release workflow with the shared reusable workflow `otfabric/.github/.github/workflows/go-release.yml@v1`. Supports `update-major-tag` and `release-name-prefix`.

### Dependencies

- **go-serial** — Bumped from v0.1.1 to v0.1.2.

### Other

- **README.md** — Codecov badge URL updated to use token-authenticated endpoint.
- **.gitignore** — Added `*.out` pattern for coverage output files.

### Unchanged

- No API, behaviour, or functional changes. All types, functions, and constants are identical to v1.0.1.

---

## v1.0.1

**Date:** 2026-03-16
**Previous release:** v1.0.0

## Summary

**Module rename:** The Go module path has been changed from `github.com/otfabric/modbus` to `github.com/otfabric/go-modbus`. This aligns the repository name with the Go convention of prefixing Go-specific libraries with `go-`. No functional changes.

## Changes

### Changed

- **Module path** — `go.mod` module declaration changed from `github.com/otfabric/modbus` to `github.com/otfabric/go-modbus`. All internal import paths updated accordingly.
- **README.md** — Title, badge URLs, install command, TOC anchor, and all import examples updated to `go-modbus`.
- **API.md / ARCHITECTURE.md / CODECS.md** — All import path references updated.
- **CI** — Release workflow name updated to `otfabric/go-modbus`.

### Migration

Update your `go.mod` and all import paths:

```
github.com/otfabric/modbus       → github.com/otfabric/go-modbus
github.com/otfabric/modbus/codec  → github.com/otfabric/go-modbus/codec
github.com/otfabric/modbus/sunspec → github.com/otfabric/go-modbus/sunspec
```

The Go package name remains `modbus` (e.g. `modbus.New(...)`, `modbus.Config{...}`). Only the module and import paths change.

### Unchanged

- No API, behaviour, or functional changes. All types, functions, and constants are identical to v1.0.0.

---

## v1.0.0

**Date:** 2026-03-16
**Previous release:** v0.4.2

## Summary

**Major release.** The library reaches API stability with a comprehensive architectural refactor, full Modbus protocol compliance, and a clean package structure. The monolithic client and server have been split into focused files; internal subsystems (`adu`, `transport`, `session`, `protocol`, `logging`) are properly encapsulated in `internal/` packages; the `codec` and `sunspec` subpackages are standalone importable modules. All public type names have been streamlined (`Config`, `Client`, `Server`, `ServerConfig`) and legacy helpers removed. Protocol compliance now covers all standard Modbus function codes including FC07, FC0B, FC0C client and server support, tightened FC43/14 validation, and comprehensive FC08 diagnostic wrappers.

## Breaking changes

### Renamed types

| Old name | New name | Notes |
|---|---|---|
| `ClientConfiguration` | `Config` | Flat config struct |
| `ModbusClient` | `Client` | |
| `NewClient(*ClientConfiguration)` | `New(Config)` | Now takes value, not pointer |
| `ServerConfiguration` | `ServerConfig` | |
| `ModbusServer` | `Server` | |
| `NewServer(*ServerConfiguration, ...)` | `NewServer(*ServerConfig, ...)` | |
| `ReportServerIdResponse` | `ReportServerIDResponse` | Consistent Go naming |

### Moved to subpackages

| Old location (root) | New location | Import path |
|---|---|---|
| `ReadWithCodec`, `WriteWithCodec`, all codec types | `codec/` | `github.com/otfabric/go-modbus/codec` |
| `DetectSunSpec`, `ReadSunSpecModelHeaders`, `DiscoverSunSpec` | `sunspec/` | `github.com/otfabric/go-modbus/sunspec` |

Root-package convenience methods on `Client` still exist for SunSpec, delegating to the subpackage.

### Removed

- **SetEncoding** — Removed. Byte and word order are defined per-codec via `RegisterLayout`.
- **ReadBytes / WriteBytes** — Use `ReadRegisterBytes` / `WriteRegisterBytes` for raw byte transport; use codecs for typed interpretation.
- **All legacy typed read/write helpers** — `ReadUint16(s)`, `ReadUint32(s)`, `ReadFloat32(s)`, `WriteInt16(s)`, `WriteAscii`, `WriteBCD`, etc. Use `ReadRegisters` / `WriteRegisters` for raw access; use `codec.ReadFromClient` / `codec.WriteToClient` for typed access.
- **client_runtime.go / client_codec.go** — Runtime and codec client helpers moved into `codec/client.go`.

### Changed

- **Logger default** — `Config.Logger` defaults to a no-op logger (logging disabled) instead of `slog.Default()`. Use `NewStdLogger`, `NewSlogLogger`, or `NewFieldLogger` to enable logging.
- **Config.DialTimeout** — New field. Zero uses sensible defaults (5s TCP/UDP, 15s TLS). Does not apply to serial RTU.
- **NewConfig()** — New constructor that accepts `TransportConfig`, `ExecutionConfig`, and `ObservabilityConfig` for structured configuration as an alternative to the flat `Config` literal.
- **Error types** — `ExceptionError`, `ProtocolError`, `ParameterError`, and `ConfigurationError` are now type aliases re-exported from `internal/protocol`. Behaviour is identical; `errors.Is` and `errors.As` work as before.

## Added

### Modbus protocol compliance (FC07, FC0B, FC0C)

- **ReadExceptionStatus** (FC07) — Client method returning the 8-bit exception status coil output. Server-side `ExceptionStatusHandler` optional interface.
- **GetCommEventCounter** (FC0B) — Client method returning `*CommEventCounterResponse` (Status + EventCount). Server-side `CommEventCounterHandler` optional interface.
- **GetCommEventLog** (FC0C) — Client method returning `*CommEventLogResponse` (Status + EventCount + MessageCount + Events). Server-side `CommEventLogHandler` optional interface.
- **RTU response length** — `ExpectedRTUResponseLength` now handles FC0B (fixed 4-byte) and FC0C (byte-count-prefixed), with exception entries for both.

### FC08 Diagnostics — typed convenience wrappers

- `DiagnosticForceListenOnlyMode` — Sub-function 0x0004; no response expected (serial-line semantics).
- `DiagnosticClearCounters` — Sub-function 0x000A; validates 2-byte echo.
- `DiagnosticBusCommunicationErrorCount`, `DiagnosticBusExceptionErrorCount`, `DiagnosticServerMessageCount`, `DiagnosticServerNoResponseCount`, `DiagnosticServerNAKCount`, `DiagnosticServerBusyCount`, `DiagnosticBusCharacterOverrunCount` — Each returns a `uint16` counter with 2-byte payload validation.
- `DiagnosticClearOverrunCounterAndFlag` — Sub-function 0x0014; validates 2-byte echo.

### FC43/14 (Read Device Identification) — tightened validation

- **Conformity level** validated against spec-allowed values (0x01–0x03, 0x81–0x83).
- **MoreFollows + NextObjectID** consistency check (NextObjectID must be 0x00 when MoreFollows is 0x00).
- **Individual access** enforces MoreFollows = 0x00 and exactly one object.
- `SupportsStreamAccess()` and `SupportsIndividualAccess()` helpers on `DeviceIdentification`.
- MEI type 13 (CANopen General Reference) explicitly documented as unsupported.

### Server optional handlers (FC07, FC0B, FC0C)

- `ExceptionStatusHandler`, `CommEventCounterHandler`, `CommEventLogHandler` — Follow the existing optional-handler pattern (`MaskWriteHandler`, `ReadWriteHandler`). If not implemented, server returns `Illegal Function`.

### Architecture refactor

- **Client split** — `client.go` (config, lifecycle), `client_exec.go` (request execution), `client_bits.go` (coil/discrete ops), `client_registers.go` (register ops), `client_device_id.go` (FC43), `client_diagnostics.go` (FC07/FC08/FC0B/FC0C), `client_file.go` (FC20/FC21), `client_probe.go` (device detection).
- **Server split** — `server.go` (config, interfaces), `server_transport.go` (dispatch), `server_bits.go` (coil/DI handling), `server_registers.go` (register handling).
- **Internal packages** — `internal/adu` (MBAP, RTU CRC, wire encoding), `internal/transport` (TCP, RTU), `internal/session` (engine, pool, retry), `internal/protocol` (constants, FC, errors, detection), `internal/logging` (prefixed adapter).
- **Codec subpackage** — `codec/` is a standalone public package with `codec.ReadFromClient` / `codec.WriteToClient`, `codec.RegisterLayout`, all codec constructors, runtime codecs, and discovery.
- **SunSpec subpackage** — `sunspec/` is a standalone public package with `sunspec.Detect`, `sunspec.ReadModelHeaders`, `sunspec.Discover`.
- **CLI restructured** — `cmd/modbus-cli/` split into `main.go`, `parser.go`, `execute.go`, `scan.go`, `help.go`.
- **ARCHITECTURE.md** — New document describing the package layout, dependency graph, ownership rules, locking model, and request/response flow.

### Transport-neutral policy

All function codes are supported on every transport (TCP, TLS, UDP, RTU, RTU-over-TCP/UDP). The spec labels FC07, FC08, FC0B, FC0C as "Serial Line only," but gateways make them reachable over any lower layer. The library does not restrict any FC by transport type.

### Protocol validation

- `protocol_validate.go` — Centralised request validation helpers used by client methods.
- `protocol_limits_test.go` — Explicit tests for global Modbus PDU/ADU size limits (MBAP max 254, RTU max 256, PDU max 253, TCP ADU max 260).

### Tests

- `client_diagnostics_test.go` — FC07, FC0B, FC0C client tests (happy path, exceptions, malformed payloads).
- `server_serial_fc_test.go` — Server dispatch tests for FC07/FC0B/FC0C with and without optional handlers.
- `fc43_test.go` — Expanded with conformity level validation, MoreFollows/NextObjectID, individual access constraints, bad object ID behaviour (stream restart from 0, individual exception 02), `SupportsStreamAccess`/`SupportsIndividualAccess` helpers.
- `protocol_limits_test.go` — MBAP bounds, RTU frame max, PDU max, TCP ADU max, protocol ID validation, quantity constants.
- `coverage_extra_test.go` — Additional coverage for edge cases across the codebase.

### Documentation

- **README.md** — Updated FC tables (client and server), transport-neutral policy note, MEI 43/13 note, API tiers table, five-tier architecture description.
- **API.md** — New sections for FC07/FC0B/FC0C, FC08 convenience wrappers, conformity level helpers, FC43 validation rules, MEI 43/13, server optional handler interfaces (FC07/FC0B/FC0C). Updated table of contents.
- **ARCHITECTURE.md** — New file documenting package layout, dependency graph, ownership rules, client locking model, and codec/SunSpec architecture.
- **CODECS.md** — Minor alignment with codec subpackage move.

---

## v0.4.2

**Date:** 2026-03-17
**Previous release:** v0.4.1

## Summary

Patch release: **time codec family** for typed `time.Time` read/write. Three formats are supported — seconds since 2000 (s2000), calendar YMDhms (6 registers), and IEC 60870-5 CP56Time2a (4 registers) — with UTC, local, and default-UTC variants. All time codecs use **CodecFamilyTime** / **CodecValueTime**, strict calendar validation, and consistent **CodecValueError** on invalid values (including CP56 decode failures). Descriptor registration and runtime registry support discovery and CLI use.

## Changes

### Added

- **Time codecs** — `NewDateTime2S2000Codec()` (2 regs, uint32 seconds since 2000-01-01 UTC), `NewDateTime3S2000Codec()` (3 regs, 48-bit seconds), `NewDateTimeYMDhmsUTCCodec()`, `NewDateTimeYMDhmsLocalCodec()`, `NewDateTimeYMDhmsCodec()` (6 regs: year, month, day, hour, minute, second), `NewDateTimeIEC870UTCCodec()`, `NewDateTimeIEC870LocalCodec()`, `NewDateTimeIEC870Codec()` (4 regs, CP56Time2a, 7-byte payload + pad). Stable IDs: `datetime2_s2000`, `datetime3_s2000`, `datetime_ymdhms_utc`, `datetime_ymdhms_local`, `datetime_ymdhms`, `datetime_iec870_utc`, `datetime_iec870_local`, `datetime_iec870`.
- **CodecFamilyTime / CodecValueTime** — New family and value kind for time codecs; used by descriptors and `FindRuntimeCodecs` / discovery.
- **Layout metadata for s2000** — `datetime2_s2000` and `datetime3_s2000` descriptors expose layout 4321 and 654321 for tooling; YMDhms and IEC870 are structural formats and do not expose layout metadata.
- **Strict calendar validation** — Helper `strictDateTime` rejects invalid dates (e.g. Feb 31, April 31, non-leap Feb 29); YMDhms and CP56 decode paths use it. Coarse range checks (month 1–12, day 1–31, etc.) return targeted errors; normalisation failures yield a single “invalid calendar date/time” error.
- **CP56 behaviour** — Decode ignores status/flag bits and uses only timestamp fields; encode writes a clean timestamp (flag bits unset). Eighth byte of the 4-register frame is padding and ignored on decode. Millisecond precision (milliseconds within minute 0–59999) is preserved. Year 2000–2127; decode maps year byte 0→2000, 127→2127.
- **Nil-location guards** — `strictDateTime`, `decodeCP56Time2a`, `encodeCP56Time2a`, and the YMDhms/IEC870 codec `EncodeRegisters` methods reject nil `*time.Location` with a clear error instead of panicking.
- **CP56 decode errors as CodecValueError** — `dateTimeIEC870Codec.DecodeRegisters` wraps CP56 decode failures in `*CodecValueError` so `errors.Is(err, ErrCodecValue)` works for value-validation tests and callers.

### Documentation

- **CODECS.md** — §5 Time codecs: s2000, YMDhms, CP56Time2a; UTC/default/local semantics; DOW written on encode, ignored on decode.
- **README.md** — Supported Go types table includes `time.Time` via time codecs; codec list mentions time codecs.
- **API.md** — Time codec constructors and stable IDs already documented; aligned with CODECS.md.

### Unchanged

- No breaking changes. Serial transport, TCP/TLS, codec API, and all other behaviour unchanged.

---

## v0.4.1

**Date:** 2026-03-17
**Previous release:** v0.4.0

## Summary

Patch release: **serial transport for Modbus RTU** now uses [github.com/otfabric/go-serial](https://github.com/otfabric/go-serial) v0.1.1 instead of goburrow/serial. The RTU serial wrapper is hardened and preserves Modbus RTU defaults unless the caller explicitly overrides.

## Changes

### Dependency

- **Serial library** — Replaced `github.com/goburrow/serial` with `github.com/otfabric/go-serial` v0.1.1. RTU serial open uses `serialmodbus.DefaultModbusRTUConfig(device)` (19200 8E1) as the base; client config (Speed, DataBits, StopBits, Parity) overrides only when explicitly set. Unset parity keeps even parity (Modbus default).

### Serial wrapper behaviour

- **Validation** — Invalid DataBits (not 5–8), StopBits (not 1–2), or Parity (not None/Even/Odd) return an error instead of silently falling back. Nil config guarded in Open().
- **Nil safety** — Open(), Close(), Read(), and Write() guard against nil config or nil port. Close() clears the port reference after Close returns so later Read/Write return ErrSerialPortNotOpen. Close is idempotent when port is already nil.
- **ErrSerialPortNotOpen** — New sentinel returned by Read/Write when the port is not open or has been closed. Use `errors.Is(err, ErrSerialPortNotOpen)` to detect.
- **Double-open** — Open() returns an error if the wrapper already has an open port; call Close() first.
- **Deadline** — Zero deadline means “no deadline yet” (no immediate timeout). Open() resets deadline on success so close/reopen does not carry over an old deadline.
- **Style** — SetDeadline and Read use plain returns; Read/Write share the same sentinel for “not open”.

### Unchanged

- No API or behaviour change for TCP, TLS, RTU-over-TCP, or RTU-over-UDP. Codec API, discovery, and all other client/server behaviour unchanged.

---

## v0.4.0

**Date:** 2026-03-17
**Previous release:** v0.3.0

## Summary

**Breaking release.** The codec-first API is now the only way to perform typed register read/write. Client-wide encoding state and all legacy typed helpers have been removed. Use **ReadRegisters** / **WriteRegisters** and **ReadRawBytes** / **WriteRawBytes** for raw transport; use **ReadWithCodec** / **WriteWithCodec** (and runtime codec APIs) for typed access with explicit layout.

The **decimal limb (M10k) codec family** is built around **DecimalLimbOrder** and **CodecFamilyDecimalLimb**: unsigned and signed M10k codecs use order-based constructors and stable IDs `order:low_to_high` / `order:high_to_low`. Documentation and semantics are tightened (signed packed BCD sign nibble rules, UTF-16 contract, discovery philosophy, codec discipline); README, API, and CODECS are aligned with the codebase.

## Changes

### Removed (breaking)

- **SetEncoding** — No longer exists. Byte and word order are defined by the codec’s `RegisterLayout` (e.g. `NewUint32Codec(Layout32_4321)`).
- **ReadBytes / WriteBytes** — Removed. Use **ReadRawBytes** / **WriteRawBytes** for raw byte transport; use codecs for typed interpretation.
- **Legacy typed read helpers** — Removed: `ReadUint16`, `ReadUint16s`, `ReadUint16Pair`, `ReadUint32`, `ReadUint32s`, `ReadInt16`, `ReadInt16s`, `ReadInt32`, `ReadInt32s`, `ReadFloat32`, `ReadFloat32s`, `ReadUint48`, `ReadUint48s`, `ReadInt48`, `ReadInt48s`, `ReadUint64`, `ReadUint64s`, `ReadInt64`, `ReadInt64s`, `ReadFloat64`, `ReadFloat64s`, `ReadAscii`, `ReadAsciiFixed`, `ReadAsciiReverse`, `ReadBCD`, `ReadPackedBCD`, `ReadUint8s`, `ReadIPAddr`, `ReadIPv6Addr`, `ReadEUI48`. Use **ReadRegisters** / **ReadRawBytes** plus **ReadWithCodec** or **ReadWithRuntimeCodec** with the appropriate codec.
- **Legacy typed write helpers** — Removed: `WriteUint32`, `WriteUint32s`, `WriteInt16`, `WriteInt16s`, `WriteInt32`, `WriteInt32s`, `WriteFloat32`, `WriteFloat32s`, `WriteUint48`, `WriteUint48s`, `WriteInt48`, `WriteInt48s`, `WriteUint64`, `WriteUint64s`, `WriteInt64`, `WriteInt64s`, `WriteFloat64`, `WriteFloat64s`, `WriteAscii`, `WriteAsciiFixed`, `WriteAsciiReverse`, `WriteBCD`, `WritePackedBCD`, `WriteUint8s`, `WriteIPAddr`, `WriteIPv6Addr`, `WriteEUI48`. Use **WriteRegisters** / **WriteRawBytes** plus **WriteWithCodec** or **WriteWithRuntimeCodec** with the appropriate codec.

### Added

- **DecimalLimbOrder** — Type with `DecimalLimbLowToHigh` and `DecimalLimbHighToLow`; `String()` returns `"low_to_high"` / `"high_to_low"`.
- **CodecFamilyDecimalLimb** — Codec family `"decimal_limb"` for base-10000 limb codecs.
- **M10k unsigned codecs** — `NewUint32M10kCodec(order)`, `NewUint48M10kCodec(order)`, `NewUint64M10kCodec(order)` and `MustNew*` variants. Ranges: uint32 0..99_999_999; uint48 0..999_999_999_999; uint64 0..9_999_999_999_999_999.
- **M10k signed codecs** — `NewInt32M10kCodec(order)`, `NewInt48M10kCodec(order)`, `NewInt64M10kCodec(order)` and `MustNew*` variants. Only the most-significant limb is signed (−9999..9999); MS limb as `int16(reg)` on wire. Ranges: int32 −99_990_000..99_999_999; int48 −999_900_000_000..999_999_999_999; int64 −9_999_000_000_000_000..9_999_999_999_999_999.
- **M10k stable IDs** — `uint32_m10k/order:low_to_high`, `uint32_m10k/order:high_to_low`, and similarly for int32, uint48, int48, uint64, int64. Schneider mapping in CODECS.md.
- **Tests** — Signed packed BCD sign nibble rules; UTF-16 full-width with embedded NUL; M10k signed round-trip and runtime-by-ID.

### Changed (breaking for M10k callers)

- **M10k constructors** — Order-based only. Use `NewUint32M10kCodec(DecimalLimbLowToHigh)` or `DecimalLimbHighToLow` (and analogously for Uint48, Uint64, Int32, Int48, Int64). Old per-order names (e.g. `NewUint32M10k4321Codec`) are not provided.
- **M10k stable IDs** — Registry uses `order:low_to_high` and `order:high_to_low`; not `order:4321`, `order:2143`, etc. Update CLI or config that relied on the old IDs.

### Documentation and semantics

- **CODECS.md** — Codec design discipline; discovery philosophy; M10k “not layout, not BCD”; sign-magnitude and signed packed BCD sign nibble rules; UTF-16 contract; packed BCD reverse as byte-order variant; date/time out of scope.
- **API.md** — Discovery subset includes text/UTF-16 and bytes widths 48, 64; ReadRawBytes odd-quantity behaviour; pointers to CODECS for sign-magnitude and UTF-16/signed BCD.
- **README.md** — Supported Go types: decimal limb/M10k row; BCD variants note; discovery example fix.
- **codec_registry.go** — Comment updated for discovery subset.

### Unchanged

- Raw transport: **ReadRegister**, **ReadRegisters**, **ReadRawBytes**, **WriteRegister**, **WriteRegisters**, **WriteRawBytes**.
- Codec API: **ReadWithCodec**, **WriteWithCodec**, all codec constructors, **RegisterLayout**, discovery, runtime codecs, batch decode plans.
- Coils, discrete inputs, bitfield ops (**ReadRegisterBit**, **ReadRegisterBits**, **WriteRegisterBit**, **UpdateRegisterMask**), file records, FC23/FC24, device identification, SunSpec discovery, diagnostics, report server ID.
- **Endianness** and **WordOrder** types remain for layout naming (e.g. CLI); they are not used by the client for encoding.

---

## v0.3.0

**Date:** 2026-03-15
**Previous release:** v0.2.5

## Summary

Introduce a **codec-first API** for typed register read/write with explicit layout and discovery. Codecs own interpretation; transport remains register-native. **Runtime codec** APIs and **batch decode plans** support CLI, descriptor-driven, and query-based workflows. Legacy typed helpers and `SetEncoding` were deprecated and have been removed in v0.4.0.

## Changes

### Added

- **Codec interfaces** — `Decoder[T]`, `Encoder[T]`, and `Codec[T]` with `ID()`, `Name()`, `RegisterSpec()`, `ByteSpec()`, `DecodeRegisters`, `EncodeRegisters`. All codec instances are fixed-width (parameterized at construction).
- **RegisterLayout** — Immutable layout describing byte order across registers (1-based positions: 1 = LSB). `NewRegisterLayout`, `MustNewRegisterLayout`, getters `RegisterCount()`, `BytePositions()`, `String()`. Common vars: `Layout16_21`, `Layout16_12`, `Layout32_4321`, `Layout32_2143`, `Layout48_654321`, `Layout48_214365`, `Layout64_87654321`, `Layout64_21436587`.
- **Transport** — Package-level generic `ReadWithCodec[T](mc, ctx, unitID, addr, regType, codec)` and `WriteWithCodec[T](mc, ctx, unitID, addr, value, codec)`. Wire order (big-endian per register); codec owns layout. Convenience: `ReadUint32WithLayout`, `WriteUint32WithLayout`.
- **Numeric codecs** — `New*Codec(layout)` and `MustNew*Codec(layout)` for uint16, int16, uint32, int32, uint48, int48, uint64, int64, float32, float64. Constructors validate layout and return `(Codec[T], error)` or panic for `Must`.
- **Text codecs** — `NewAsciiCodec`, `NewAsciiFixedCodec`, `NewAsciiReverseCodec`, `NewBCDCodec`, `NewPackedBCDCodec` (register count = width). Full ASCII validation on encode; overlong input truncated; BCD truncation keeps rightmost digits.
- **Bytes and network codecs** — `NewBytesCodec(byteCount)`, `NewUint8SliceCodec(byteCount)` (even byte count required); `NewIPAddrCodec()`, `NewIPv6AddrCodec()` (IPv6 rejects IPv4), `NewEUI48Codec()`.
- **Offline helpers** — `DecodeRegisters`, `EncodeRegisters`, `ValidateRegisterSpec(spec, regs, codecID)`, `ValidateByteSpec(spec, b, codecID)` for tests and tooling.
- **Discovery (registry)** — `CodecDescriptor`, `CodecCandidate`, `CodecQuery`. `AvailableCodecDescriptors()`, `CodecDescriptorsForRegisterCount`, `CodecDescriptorsForByteCount`, `CodecDescriptorByID`, `CodecCandidatesForRegisterCount`, `CodecCandidatesForByteCount`, `FindCodecDescriptors`. Returned descriptors are deep-copied. Discovery exposes a curated subset of common widths; constructors accept any valid width.
- **Codec errors** — Sentinels: `ErrCodecRegisterCount`, `ErrCodecLayout`, `ErrCodecValue`, `ErrEncodingError`. Typed: `*CodecRegisterCountError`, `*CodecLayoutError`, `*CodecByteCountError`, `*CodecValueError` (all unwrap to the appropriate sentinel). `ReadWithCodec` returns `*CodecRegisterCountError` when `spec.Count == 0`.
- **Runtime codec API** — Type-erased `RuntimeDecoder`, `RuntimeEncoder`, `RuntimeCodec` for CLI and descriptor-driven use. Adapters: `AsRuntimeDecoder`, `AsRuntimeEncoder`, `AsRuntimeCodec`. Package helpers: `DecodeRegistersAny`, `EncodeRegistersAny`. Transport: `ReadWithRuntimeCodec`, `WriteWithRuntimeCodec`. Offline: `DecodeWithDescriptor`, `EncodeWithDescriptor`.
- **Runtime registry** — `RuntimeCodecFromDescriptor`, `RuntimeCodecByID`, `MustRuntimeCodecByID`; discovery: `RuntimeCodecsForRegisterCount`, `RuntimeCodecsForByteCount`, `FindRuntimeCodecs` returning `[]RuntimeCodec`. Every built-in descriptor is instantiable as a runtime codec.
- **Batch decode plan** — Single-window read with multiple decode items: `ReadWindow`, `RuntimeDecodeItem`, `RuntimeDecodePlan`, `RuntimeDecodedValue`, `RuntimeDecodeResult`. `ValidateRuntimeDecodePlan`, `ExecuteRuntimeDecodePlan` (online), `ExecuteRuntimeDecodePlanOffline`. Per-item decode failures are recorded without aborting the plan.

### Deprecated (will be removed in a future major version)

- **ReadBytes / WriteBytes** — Use `ReadRawBytes` / `WriteRawBytes` for raw byte transport and codecs for typed interpretation.
- **Legacy typed read/write helpers** — All of `ReadUint16(s)`, `ReadUint16Pair`, `ReadUint32(s)`, `ReadInt16(s)`, `ReadInt32(s)`, `ReadFloat32(s)`, `ReadUint48(s)`, `ReadInt48(s)`, `ReadUint64(s)`, `ReadInt64(s)`, `ReadFloat64(s)`, `ReadAscii`, `ReadAsciiFixed`, `ReadAsciiReverse`, `ReadBCD`, `ReadPackedBCD`, `ReadUint8s`, `ReadIPAddr`, `ReadIPv6Addr`, `ReadEUI48`, and the matching write helpers. **Migration:** Use `ReadRegisters`/`WriteRegisters` or `ReadRawBytes`/`WriteRawBytes` for raw access; use `ReadWithCodec`/`WriteWithCodec` for typed access; use runtime codec APIs for descriptor/CLI/query workflows.
- **SetEncoding** — Explicit layouts belong to codecs. Use codecs with the desired `RegisterLayout` or runtime codecs; do not depend on client-wide encoding state.

### Unchanged

- SunSpec discovery, bitfield ops (`ReadRegisterBit`, `WriteRegisterBit`, `UpdateRegisterMask`), and all existing client/server behaviour unchanged. Raw transport (`ReadRegisters`, `WriteRegisters`, `ReadRawBytes`, `WriteRawBytes`) unchanged.

---

## v0.2.5

**Date:** 2026-03-14
**Previous release:** v0.2.4

## Summary

Add bitfield and masked-register operations for devices that expose booleans and enums inside holding or input registers (status bits, alarm words, control words, mode enums). Read single or multiple bits from a register; write one bit or update a masked field without clobbering adjacent bits.

## Changes

### Added

- **ReadRegisterBit(ctx, unitID, addr, bitIndex, regType)** — Reads one register (FC03/FC04) and returns the bit at `bitIndex` (0 = LSB, 15 = MSB). Supports both holding and input registers.
- **ReadRegisterBits(ctx, unitID, addr, bitIndex, count, regType)** — Reads one register and returns `count` bits (1–16) starting at `bitIndex`. Use for multi-bit mode enums.
- **WriteRegisterBit(ctx, unitID, addr, bitIndex, value)** — Read-modify-write: reads holding register, sets or clears one bit, writes back (FC03 + FC16). Other bits unchanged.
- **UpdateRegisterMask(ctx, unitID, addr, mask, value)** — Read-modify-write: `newVal = (old & ^mask) | (value & mask)`. Only bits set in `mask` are updated; use for control words without affecting adjacent bits.

Invalid `bitIndex` (> 15) or invalid `ReadRegisterBits` range returns `ErrUnexpectedParameters`.

### Unchanged

- Coils and discrete inputs unchanged. New methods are additive.

---

## v0.2.4

**Date:** 2026-03-14
**Previous release:** v0.2.3

## Summary

Add typed write helpers that mirror the existing read helpers: signed integers (Int16/32/48/64), ASCII (normal, fixed-width, reverse), BCD and packed BCD, and raw/address types (Uint8s, IPAddr, IPv6Addr, EUI48). All use FC16 (Write Multiple Registers) with the same encoding conventions as the corresponding read methods.

## Changes

### Added

- **Signed integer writes** — `WriteInt16`, `WriteInt16s`, `WriteInt32`, `WriteInt32s`, `WriteInt48`, `WriteInt48s`, `WriteInt64`, `WriteInt64s`. Encoding follows `SetEncoding`; empty slice returns `ErrUnexpectedParameters`.
- **ASCII writes** — `WriteAscii` (trim trailing spaces, same layout as ReadAscii), `WriteAsciiFixed` (no trim), `WriteAsciiReverse` (same layout as ReadAsciiReverse).
- **BCD writes** — `WriteBCD` (one byte per digit), `WritePackedBCD` (two digits per byte; odd byte count padded for register alignment). Non-digit characters return an error.
- **Raw and address writes** — `WriteUint8s` (raw bytes, no reordering), `WriteIPAddr` (4 bytes from `net.IP.To4()`), `WriteIPv6Addr` (16 bytes), `WriteEUI48` (6 bytes from `net.HardwareAddr`). Invalid input returns `ErrUnexpectedParameters`.
- **Encoding helpers** (internal) — `uint48ToBytes`, `asciiToBytes`, `asciiToBytesReverse`, `bcdToBytes`, `packedBCDToBytes` for use by the write methods.

### Unchanged

- Existing write and read behaviour unchanged. New methods are additive.

---

## v0.2.3

**Date:** 2026-03-12
**Previous release:** v0.2.2

## Summary

Align the library with common Modbus/TCP and Wireshark dissector behaviour: spec-compliant MBAP length validation, standard port constants, additional function-code coverage, optional transaction-ID diagnostics, and clearer protocol error reporting.

## Changes

### Added

- **Standard port constants** — `PortModbusTCP` (502) and `PortModbusTLS` (802) for use in URLs or documentation. Modbus RTU over TCP has no standard port.
- **MBAP length validation** — TCP transport rejects MBAP length &lt; 2 or &gt; 254 and returns an error wrapping `ErrInvalidMBAPLength` (received length included in the message). Validation applied on both receive and send.
- **Function codes** — `FCReadExceptionStatus` (0x07), `FCGetCommEventCounters` (0x0B), `FCGetCommEventLog` (0x0C) added to known FCs and `KnownFunctionCodes()`. FC07 supported in RTU response length handling.
- **LastObservedTransactionID()** — Client method returns the MBAP transaction ID of the last successful TCP response (0 for RTU/non-TCP). Useful for diagnostics and correlating with packet captures. (Renamed from `LastTransactionID()` for clarity.)
- **RTU PDU length rules** — Comment block in `expectedResponseLenth` documents response length rules per FC for spec/dissector alignment.

### Changed

- **TCP receive** — Frames with invalid MBAP length now return `ErrInvalidMBAPLength` (with value) instead of generic `ErrProtocolError`; log message includes expected range 2–254.
- **TCP send** — Requests that would produce MBAP length &gt; 254 are rejected before send with `ErrInvalidMBAPLength`.

### Unchanged

- All existing client/server behaviour and API contracts unchanged. New constants and `LastObservedTransactionID()` are additive.

---

## v0.2.2

**Date:** 2026-03-12
**Previous release:** v0.2.1

## Summary

Export SunSpec protocol constants so downstream consumers (e.g. strategies parsing raw `ScanResult.Data`) can reference the canonical marker, end-model sentinel, and default base address values directly instead of maintaining mirrored copies.

## Changes

### Changed

- **SunSpec constants** — The following previously-unexported values are now exported:
  - `SunSpecMarkerReg0` (`0x5375`) / `SunSpecMarkerReg1` (`0x6E53`) — "SunS" marker registers.
  - `SunSpecEndModelID` (`0xFFFF`) / `SunSpecEndModelLength` (`0`) — end-of-chain sentinel.
  - `SunSpecDefaultBaseAddresses` (`[]uint16{0, 40000, 50000, 1, 39999, 40001, 49999, 50001}`) — default probe addresses.

### Unchanged

- All SunSpec discovery methods, types, and behaviour unchanged. This is a purely additive API change.

---

## v0.2.1

**Date:** 2026-03-12
**Previous release:** v0.2.0

## Summary

Relax SunSpec discovery **UnitID** handling so the full range **0–255** is accepted. SunSpec-enabled devices behind a Modbus gateway may use unit IDs outside the classic 1–247 range; validation no longer rejects them.

## Changes

### Changed

- **SunSpec options** — Removed UnitID range check (was 1–247). `SunSpecOptions.UnitID` now accepts 0–255. Zero still defaults to 1 for scanner ergonomics. Docs and API comments updated; invalid-options text no longer mentions UnitID.

### Unchanged

- All other SunSpec and FC03/FC04 helper behaviour unchanged.

---

## v0.2.0

**Date:** 2026-03-12
**Previous release:** v0.1.0

## Summary

Add minimal, transport-level **SunSpec discovery** APIs so callers can detect SunSpec devices, discover the SunSpec map base address, and enumerate **SunSpec model headers** (not full model metadata: no point decoding, names, or schema) without external SunSpec JSON or schema. These APIs are **read-only discovery helpers** and do not modify device state. Intended for device fingerprinting, protocol detection, and as a foundation for higher-level SunSpec libraries.

Default probe addresses are the official protocol candidates **0, 40000, 50000**, plus adjacent compatibility offsets (**1, 39999, 40001, 49999, 50001**) to tolerate 0-based vs 1-based addressing confusion found in vendor documentation and tooling. Reaching **MaxModels** stops enumeration and returns the models collected so far **without error** (normal truncation).

## Changes

### Added

- **SunSpec discovery (client)**  
  - `DetectSunSpec(ctx, opts)` — Probes candidate base addresses for the "SunS" marker; returns a structured result. "Not SunSpec" is not an error (`Detected: false`, `error == nil`). Uses the same request path as other client methods (lock per read, retries, metrics).
  - `ReadSunSpecModelHeaders(ctx, opts, baseAddress)` — Walks the model chain from `baseAddress+2`, returning model ID, length, and address ranges. Stops at end model (0xFFFF/0) or when guards trigger. Reaching MaxModels returns collected models without error. Malformed or non-progressing chains return partial results plus `ErrSunSpecModelChainInvalid`; exceeding `MaxAddressSpan` returns `ErrSunSpecModelChainLimitExceeded`. Invalid options (unsupported RegType, empty BaseAddresses) return `ErrUnexpectedParameters`.
  - `DiscoverSunSpec(ctx, opts)` — Convenience: runs detection then model-header enumeration; returns combined result. Includes partial model results when the chain read fails partway.
- **Types:** `SunSpecOptions`, `SunSpecProbeAttempt`, `SunSpecDetectionResult`, `SunSpecModelHeader`, `SunSpecDiscoveryResult`.
- **Sentinels:** `ErrSunSpecModelChainInvalid`, `ErrSunSpecModelChainLimitExceeded`.
- UnitID zero defaults to 1 for scanner ergonomics (documented tradeoff).
- **FC03/FC04 convenience read helpers** — Generic read helpers usable for SunSpec and other fixed-field protocols (no SunSpec-specific logic):
  - `ReadUint16Pair` — Exactly two registers as `[2]uint16`.
  - `ReadAsciiFixed` — Same ASCII layout as `ReadAscii` but trailing spaces preserved.
  - `ReadUint8s` — Raw bytes in wire order (no `SetEncoding`).
  - `ReadIPAddr` — 4 bytes as IPv4 `net.IP`.
  - `ReadIPv6Addr` — 16 bytes as IPv6 `net.IP`.
  - `ReadEUI48` — 6 bytes as MAC/EUI-48 `net.HardwareAddr`.
  Address and byte helpers use raw wire order and are unaffected by `SetEncoding`.

### Unchanged

- No point decoding, scale factors, or schema-driven parsing; no JSON model definitions. SunSpec semantics remain the responsibility of a separate SunSpec library.

---

## v0.1.0

**Date:** 2026-03-12
**Previous release:** v0.0.0

## Summary

Initial release.

---
