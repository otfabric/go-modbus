# Limitations

What go-modbus does not do, or does differently from what one might expect.
What it implements, function by function, is in
[INTEROPERABILITY.md](INTEROPERABILITY.md).

## Scope not implemented

- **Server transports.** Since v1.35.0 the server serves every scheme the
  client has: Modbus TCP, TLS and UDP, RTU and ASCII on a serial line, and RTU
  and ASCII frames over TCP and UDP (`asciioverudp` exists on neither side).
  No specification defines MBAP over UDP or RTU or ASCII frames over TCP or
  UDP: those servers follow this library's client framing
  ([API.md](API.md#311-server-transports)).
- **UDP servers admit no source.** A `udp` or `rtuoverudp` server cannot tell
  a spoofed source address from a real one, so it keeps no per-source limit,
  and its answers can be sent to a forged source: up to about 32 times the
  size of the request on `udp` and about 64 times on `rtuoverudp` (Report
  Server ID, FC17), depending on the function codes the handler serves. It is
  for trusted networks. `ServerConfig.Authorizer` can refuse requests by
  `ClientAddr`, but that authenticates nothing: it can refuse sources, never
  grant them, since a datagram that forges an allowed source has its writes
  executed. Every datagram is still read.
- **RTU over TCP cannot resynchronise.** An `rtuovertcp` frame whose CRC does
  not match closes the connection, as there is no silence on a stream to find
  the next frame by. A Return Query Data request, a reserved or vendor
  Diagnostics sub-function, or a function code the server does not frame ends
  at the first length whose CRC matches, which data that contains its own CRC
  can end early (1 in 65536 per length tried).
- **An `rtu://` server without `UnitIDs` does not conform on a shared line.**
  As up to v1.34.x it serves every unit id, so on a line with other slaves it
  answers their requests (a function its handler lacks with Illegal Function,
  a malformed request with Illegal Data Value), which only the addressed slave
  may do (MODBUS over Serial Line V1.02, 2.2). Set `ServerConfig.UnitIDs`
  there; `ascii://` requires it. The tunnels (`rtuovertcp`, `asciiovertcp`,
  `rtuoverudp`) serve every unit without it, as a gateway does.
- **The ASCII end of frame is LF.** The server does not honour Change ASCII
  Input Delimiter (FC08 sub-function 00 03, MODBUS over Serial Line V1.02,
  2.5.2.1): the request reaches the handler, which should answer it with
  `ErrIllegalFunction`.
- **Vendor and user-defined function codes.** The client has no call that
  sends an arbitrary PDU, and the server answers them with exception 1
  (illegal function).
- **FC43 sub-type 13.** The CANopen general reference is not supported
  ([API.md](API.md)); only MEI type 14 is.
- **SunSpec points.** The `sunspec` package detects the marker and lists model
  headers. It does not decode points or schemas: that is
  [go-sunspec](https://github.com/otfabric/go-sunspec).
- **CP56Time2a flags.** The codec ignores the status bits on decode and writes
  them as zero ([CODECS.md](CODECS.md)).

## Verification

- Run against eight independent implementations in CI (libmodbus, PyModbus,
  digitalpetri/modbus, NModbus, tokio-modbus, j2mod, jsmodbus,
  modbus-esp8266) and a ninth, modbus4j, from a local build only, because
  its image is GPL-3.0 and not published. Versions and gaps are in
  [INTEROPERABILITY.md](INTEROPERABILITY.md).
- Both directions on Modbus TCP. The client only on Modbus UDP (j2mod,
  modbus4j) and RTU over TCP (j2mod, jsmodbus, modbus-esp8266, modbus4j):
  the servers of `udp`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp` and
  `ascii` (since v1.35.0) are not verified against an independent client.
- TLS, RTU and ASCII on a serial line (the RTU and ASCII servers too), RTU
  over UDP and ASCII over TCP (both directions), and the UDP and RTU over TCP
  servers are covered by this repository's own tests, against its own
  client, not by an independent implementation in this repository's CI.
- No pinned reference server serves FC12, so the client's check of its byte
  count (at most 70) is covered by this repository's tests only. That the
  server closes the connection after it answers a PDU length error with
  exception 3 is checked by this repository's tests, not by a reference
  client, which opens a connection per operation.
- Certification: none. No conformance test of the Modbus Organization has been
  attempted, and nothing here is a claim of conformance.

## Security

Only `tcp+tls://` protects the connection. Authorization on the server is the
application's: `ServerConfig.ConnectionAuthorizer` (which verified clients
connect), `ServerConfig.Authorizer` or the handlers decide; the library gives
roles no meaning. See [SECURITY.md](SECURITY.md).

A `tcp+tls://` server counts a connection against `MaxClients` before its TLS
handshake. When every slot is taken, a new connection replaces the oldest one
still handshaking (from the host with the most of them), never one that
completed its handshake. Since v1.28.0 one source (an IPv4 address or an IPv6
/64) runs at most its share of admissions at once (`MaxPendingPerHost`, by
default max(1, MaxClients/8)) and cannot keep a source below its share from
being admitted; peers that keep opening connections without handshaking still
delay clients from the same source, whose handshakes wait for their turn.
Many sources (eight at their share by default) can still deny admission, and
crowd out a client whose handshake is slow. `MaxClientsPerHost` (opt-in, off
by default) bounds all the connections of one source.

- **No connection-rate limit.** The server does not limit how fast connections
  are accepted, per host or overall; that belongs at the network edge.
- **No defaults for the hardening settings.** `MaxClientsPerHost`,
  `FirstRequestTimeout`, `FrameTimeout`, `Authorizer` and
  `ConnectionAuthorizer` are off unless set. The share of a source in
  admission (`MaxPendingPerHost`) is on by default since v1.28.0.
- **Connection authorization is tcp+tls only.** `ConnectionAuthorizer` needs a
  verified certificate; setting it on a `tcp://` server is a configuration
  error. It runs after the TLS handshake completed, so a refused client has
  completed its handshake and sees its connection closed, not a TLS alert.
  The library checks no CRL or OCSP itself: revocation is the application's,
  in the authorizer or in a `VerifyConnection` set through `ConfigureTLS`
  (since v1.24.0).
- **A connection is authorized once.** `ConnectionAuthorizer` is not asked
  again while the connection is open, also not when the client's certificate
  expires or is revoked meanwhile. The application ends a connection it no
  longer accepts with `Server.CloseConnection` (since v1.24.0); nothing does
  it periodically.
- **A bounded decision still runs.** Since v1.32.0 the server waits for
  `AllowClient`, `ConnectionAuthorizer` or `Authorizer` at most its timeout
  (default 5 s, at most 1 min) and then fails closed, but it cannot stop a
  call that ignores its context: the call goes on, and its connection keeps
  its `MaxClients` slot and per-host count until it returns
  (`Server.DecisionStats`). A decision that allows after the server stopped
  or the connection was closed refuses (since v1.24.0). Up to v1.31.0 the
  connection waited for the decision without a bound (for `AllowClient`
  since v1.27.0; up to v1.26.0 it held the accept loop, and with it every
  new connection).
- **TLS configuration within MBAPS.** `ConfigureTLS` (since v1.24.0) can add
  to the `tls.Config` but not remove client-certificate verification on the
  server, server verification on the client, or TLS 1.2 as the minimum, and
  not choose a configuration per handshake (`GetConfigForClient`). Before
  v1.24.0 neither the server nor the client accepted any TLS setting beyond
  the certificate and the roots.
- **Request sequence numbers are per connection.** `RequestSeq` (since
  v1.23.0) counts the requests the server read from one connection, from 1; it
  identifies a request only together with its `ConnectionID`, is not exchanged
  on the wire, and starts over on every connection. The MBAP transaction ID
  beside it is the client's and may repeat. Neither is meant as a metric
  label.
- **A context's cause is its first.** Since v1.25.0 the cause of a handler's
  context says why it was cancelled (`ErrServerStopped`,
  `ErrConnectionClosed`, `ErrConnectionEnded`), and keeps the first event: a
  handler whose client left and whose server then stopped still sees
  `ErrConnectionEnded`. `DecisionEnded` reports the later stop. The cause does
  not say which of a client's leaving, a reset or a timeout ended the
  connection beyond the error it wraps; `ConnectionCloseMetrics` reports the
  reason.
- **Decisions only of the authorizer.** `AuthorizationDecisionMetrics` reports
  the decisions of `ServerConfig.Authorizer`; a request the server answers
  itself (malformed, unserved function code) is never decided and is reported
  through `ServerMetrics.OnError`, `ProtocolViolationMetrics` and
  `ServerConfig.PDUTap` only. The authorizer sees the addresses and quantities
  a request writes, not the values: a decision on values is the handler's.
- **Optional interfaces are found by type assertion.** The extensions of
  `ServerMetrics` and `ClientMetrics` are found on the configured value once,
  at construction; a wrapper that does not forward them hides them without an
  error. `Server.MetricsExtensions` and `ClientInfo.MetricsExtensions` say
  what was found (since v1.24.0).
- **Per-host means per source.** A source is an IPv4 address or an IPv6 /64
  (since v1.28.0; before, every IPv6 address). Clients behind one NAT or
  proxy, or in one /64, share a `MaxClientsPerHost` budget and an admission
  share; a client with addresses in several /64 prefixes, or behind several
  IPv4 addresses, counts as several sources.
- **No detection.** The observation hooks report facts (handshakes,
  violations, refusals, closes, client-side skipped frames); they classify
  nothing as an attack, assign no severity and keep no history. go-modbus is
  not an IDS, IPS or SIEM ([SECURITY.md](SECURITY.md)).
- **Connection IDs are per process.** Since v1.22.0 the structured reports
  carry a `ConnectionID`, unique within the process while it runs; it is not
  stable across restarts, is not shared by the two ends of a connection, and
  is not exchanged on the wire. The positional callbacks
  (`ConnectionMetrics`, `ConnectionLifecycleMetrics`, `ConnectionCloseMetrics`)
  still identify a connection by its remote `host:port`; use
  `ServerConnectionMetrics` for the identifier.
- **No replacement pairs.** `ClientConnectionMetrics` reports a pool's discard
  and its later on-demand dial as separate events: the pool does not dial for
  a given connection, so it cannot say which one replaced which.
- **Not reported.** The server's own exception for an
  out-of-range value or an unserved function code goes to
  `ServerMetrics.OnError`, not to `ProtocolViolationMetrics`. The serial
  framings' discarded bytes (`ResponseAnomalyMetrics`) are counted when the
  client reads them, before the next request, so bytes that arrive later and
  are dropped with a failed response are reported through that request's
  error instead.
- **FrameTimeout and the variable-length function codes.** The server reads
  what the MBAP length announces; an overcounting length waits for bytes of
  the next request, and `FrameTimeout` then bounds that wait as for any
  incomplete request.

## Custom dialer

- `Config.Dialer` covers the network transports only; `rtu` and `ascii` open
  their serial device directly.
- `Open` takes no context: its dials are bounded by `DialTimeout` (or its
  default) and cannot be cancelled. `OpenContext` is `Open` with a context that
  ends its dials. The dials that replace a lost connection during a request run
  under the request's context as well.
- `Close` does not end an `Open` or `OpenContext` that is in progress. Called
  while either is still dialling it returns nil and closes nothing; the open
  then completes and the client is open. A shutdown path that may race an open
  cancels the context of its `OpenContext`, or calls `Close` again after `Open`
  has returned.
- A dialer ends its dial when the context of `OpenContext` ends only if it
  honours its context. When the dial succeeds although the context has ended,
  `OpenContext` closes the connection and returns the context's error.
- The serial lines (`rtu`, `ascii`) open their device without a context:
  `OpenContext` checks its context before and after, not during.
- For `udp` and `rtuoverudp`, a connection from the dialer must keep datagram
  boundaries (one `Read` per datagram, one datagram per `Write`); a stream
  connection, such as most proxies give, will not frame Modbus/UDP correctly.
- `modbus-cli` has no option for a dialer or a proxy.
- The methods of a `Dialer` connection (`Read`, `Write`, `SetDeadline`, …) run
  on goroutines of the connection's own while the request holds the
  connection (since v1.30.0). The library bounds them: the request sets its
  deadline (`Config.Timeout`, or its context's) with `SetDeadline` and waits
  at most until that deadline plus 100 ms. A connection whose `Read` or
  `Write` has not returned then is abandoned: the request fails with
  `ErrRequestTimedOut`, the connection's `Close` runs on a goroutine of its
  own, and the next request dials a new connection. The library cannot stop
  the abandoned call: it keeps its goroutine until it returns, counted in
  `ClientInfo.AbandonedConns`. While `MaxConns`+1 of them (2 for a single
  connection) still run, a request that needs a new connection fails at once
  with `ErrRequestTimedOut` instead of dialling, so a connection that never
  returns holds at most a few goroutines, not one per request. Up to v1.29.0
  such a connection held the turn or slot until it returned. Since v1.31.0
  the bound counts the connections in use and being dialled with the
  abandoned ones, so it holds for a pool too (up to v1.30.0 a pool could
  leave 2×`MaxConns`).
- A request whose `Dialer` connection is abandoned while its `Write` still
  runs fails with an error matching `ErrOutcomeUnknown` (and
  `ErrRequestTimedOut`). The library cannot take the write back: it may still
  complete, and the device may then receive the abandoned request **after**
  requests the client sent later on a new connection, for example an older
  value written over a newer one. A write request that fails with
  `ErrOutcomeUnknown` must be treated as possibly applied, at an unknown
  time; read the value back, or serialise writes to one register in the
  application, before relying on its state. Since v1.31.0 (up to v1.30.0 the
  error matched `ErrRequestTimedOut` only, which reads as "not applied").
- `Open`, the pre-warm of `MinConns` connections and a dial of the pool wait
  for a `Dialer` at most `DialTimeout` (since v1.31.0): the dial goes on, on
  a goroutine of its own, and a connection it brings later is closed, not
  used. A pool request that stops waiting for its dial gives its slot back
  at once.
- Error methods: the `Error`, `Timeout`, `Is`, `As` and `Unwrap` methods of an
  error that a `Dialer` connection returns are called on the connection's
  goroutine, within the same bound as the method that returned it (since
  v1.31.0). The client matches the result against its own sentinels there;
  `errors.Is` and `errors.As` reach the application's error once the request
  has let its connection go. An error method that blocks therefore holds its
  request until the bound, never another request.
- A request the client cannot recognise as made from its own transport code
  (a context not derived from the `Dialer`'s, whatever goroutine it is made
  on: since v1.32.0 the client does not identify goroutines) is not refused
  with `ErrReentrantRequest`: it waits within its own context, and the
  request it runs in ends at its own bound (`DialTimeout`, or the
  connection's deadline plus 100 ms) and gives the turn up.
- A re-dial that does not return stays the client's one re-dial until it
  does (`ClientInfo.AbandonedDial`): the requests that need a connection
  meanwhile fail at `DialTimeout`, or at their context's end. A `Dialer` that
  honours its context does not stay: `Close` cancels it. A `Dialer` that
  calls `runtime.Goexit` ends the re-dial with `ErrCallbackExited` (since
  v1.31.0).
- `Close` is an abort with a bounded graceful drain (Modbus has no release
  service): it lets the requests in flight finish within `Config.Timeout`,
  closes the connections under the ones still running then, counts them in
  `ClientInfo.AbandonedRequests`, and gives the connections another
  `Config.Timeout` to close, so it returns within twice `Config.Timeout`.
  A request abandoned this way may still have reached the device. Since
  v1.31.0. Within the same bound it waits for the client's delivery lanes
  and counts a callback still running there (`AbandonedDeliveries`; since
  v1.32.0).
- An attempt whose outcome is unknown (`ErrOutcomeUnknown`) is never retried
  (since v1.32.0); the application decides, after reading back.
- `Config.Timeout` is at most `MaxTimeout` (10 min), and a decision hook's
  bound at most `MaxDecisionTimeout` (1 min). `Config.DialTimeout` and
  `ServerConfig.TLSHandshakeTimeout` are at most `MaxTimeout` too (since
  v1.33.0). An `ExponentialBackoff` with
  `MaxAttempts` zero retries `DefaultMaxAttempts` (3) times. Since v1.32.0.
- `tcp+tls` and `Config.ConfigureTLS`: a configuration that would make
  crypto/tls run the application's code while a request reads or writes is
  refused by `New` (`Renegotiation` other than `tls.RenegotiateNever`, `Rand`,
  `Time` with a `ClientSessionCache`). The `Put` of a `ClientSessionCache`
  runs on a goroutine of the client's, in order; a ticket that arrives while
  16 wait is dropped and counted in `ClientInfo.EventsDropped`, so a cache
  that blocks loses tickets rather than requests. Since v1.31.0.

## Known deviations

- The server's exception order: a request for a unit the handler would reject
  with exception 11 is answered with exception 1 or 3 when it also has an
  unknown function code or an invalid quantity, because the handler sees a
  request only after those checks. The specification leaves this open;
  libmodbus, PyModbus, digitalpetri/modbus, NModbus and tokio-modbus
  servers answer 11 ([INTEROPERABILITY.md](INTEROPERABILITY.md)).
- The server does not filter unit identifiers: that is the handler's job.
- A request PDU whose length disagrees with its function code or byte count
  is answered with exception 3 and the connection is then closed: on a TCP
  stream it cannot be told from an MBAP length that is wrong. The answer is a
  best effort: a client may see the close before it reads it. A client keeps
  its connection after an exception, so its next request on it fails once
  (the next one reconnects). Requests the client pipelined behind the bad
  one are not served. For the variable-length function codes (FC08, FC15,
  FC16, FC20, FC21, FC23, FC43) the server reads what the MBAP length
  announces before it can check, so an overcounting length still waits for,
  and takes, bytes of the next request. A request whose function code has
  the exception bit set (`0x80`..`0xFF`) is not answered. The Modbus Messaging
  on TCP/IP Implementation Guide was not consulted for either
  ([INTEROPERABILITY.md](INTEROPERABILITY.md)).
- FC07, FC11, FC12 and FC17 with data are answered with exception 3 under
  section 7 of V1.1b3, although the exception lists of sections 6.7, 6.9,
  6.10 and 6.13 name only 1 and 4.
- The server keeps no Listen Only Mode of its own (FC08 0x0004): a handler
  that emulates one decides which later requests it answers.
- FC17: where the Server ID ends cannot be told from a response, so the
  client's `RunIndicatorStatus` is a guess from the last byte and the server
  does not check the run indicator. `ReportServerIDResponse.RunIndicator`
  needs the Server ID length from the device's documentation.
- FC43 client: a device that counts Number Of Objects over the whole
  identification (as the two-page worked example of V1.1b3 section 6.21
  does) is reported as a protocol error. No such device is recorded in
  INTEROPERABILITY.md; there is no lenient mode. A lower stream ReadDevId
  code in the response, which 6.21 does not allow, is tolerated.
- FC43 server: the mandatory basic objects (0x00–0x02) are not checked; a
  handler without them is served as it is.
- RTU (`rtu`, `rtuovertcp`, `rtuoverudp`): an FC08 response, or an FC43
  response of an MEI type other than Read Device Identification, has no length
  in its frame, so the client ends it after t3.5 of silence (1.75 ms on the
  tunnelled framings). A device or a network path that pauses longer than that
  inside the frame splits it, and the client reports `ErrBadCRC`. FC43/14 Read
  Device Identification is read by its structure and does not depend on
  timing.
- FC01/FC02: nonzero padding bits in a response are not reported (a
  deliberate tolerance; sections 6.1 and 6.2 say "zero filled").
- FC20: the 0x07 minimum of the response table (section 6.14) is not
  enforced; it contradicts the worked example.
- `ServerConfig.AllowClient` sees only the remote address, at accept: on
  `tcp+tls` it runs before the handshake, so it cannot decide on the client
  certificate (`TLSClientCAs` and the client's role do that).
- A failed `tcp+tls` handshake is logged and reported to `TLSHandshakeMetrics`
  only: the connection was never served, so `ConnectionCloseMetrics` does not
  report it.
- `ServerConfig.PDUTap` reports the answer the server decided on, before it is
  written: a response whose write then fails is reported as sent
  (`CloseWriteFailed` says it was not).
- `Server.Stop` and `Server.Shutdown` called from a handler method, a
  `ServerMetrics` method or a method of one of its optional extensions,
  `ServerConfig.AllowClient`, `ServerConfig.Authorizer`,
  `ServerConfig.ConnectionAuthorizer`, `ServerConfig.PDUTap` or the `Logger`
  do not wait for
  the connection (or the goroutine that delivers the accept loop's reports
  or its log entries) they were called on: when they return,
  that connection's goroutines are still finishing the request in progress (its
  outcome hook included) and end afterwards
  ([API.md § 3.2](API.md#32-lifecycle)). Only the first `Stop` or `Shutdown`
  waits: after a `Shutdown` whose context ended, nothing waits for the handlers
  that are still running, and `Server.AbandonedCallbacks` counts them (since
  v1.29.0). `Stop`, and `Shutdown` whatever its context, wait at most
  `ServerConfig.StopTimeout` (default 10 s, at most 10 min; since v1.31.0)
  and then abandon and count what still runs in the same way. Since v1.32.0
  a `Stop` or `Shutdown` from a callback cannot tell which callback it runs
  in (no goroutine identity): it waits until at most one share of the
  server's goroutines runs and counts that one, the caller's included, in
  `AbandonedCallbacks` until it returns; from a callback of another server
  or client it does not wait for that server's last share either. The library cannot stop them: each keeps its connection's
  `MaxClients` slot until it returns, also after the server was started again.
- The guard on the application's code stops a call that panics. A server
  callback that calls `runtime.Goexit` cannot be stopped: its goroutine ends,
  and the server releases what it held and reports it (`CloseCallbackExited`,
  `ErrCallbackExited`; since v1.24.0). On the client, `runtime.Goexit` in a
  callback ends the caller's goroutine, except in the methods of a
  `Config.Dialer` connection, which run on goroutines of their own: the
  method fails with `ErrCallbackExited` (since v1.30.0). The methods
  of errors a `Config.Dialer` or its connections return, and the interfaces of
  `batch`, `sunspec` and `codec`, run on the caller's goroutine unguarded
  ([OBSERVABILITY.md](OBSERVABILITY.md#callbacks-that-do-not-return-normally)).
- The serial framings (`rtu`, `ascii`, `rtuovertcp`, `rtuoverudp`,
  `asciiovertcp`) carry no transaction ID. The tunnelled ones replace their
  socket after a timeout, a cancelled request or a response that does not match
  its request, so an earlier answer cannot reach a later request. On a serial
  line (`rtu`, `ascii`) the client instead discards what the line delivers
  before the next request (at least 3 × t3.5 for RTU or 20 ms for ASCII, and
  until the line is quiet, bounded by `Timeout`). An answer that arrives later
  than that can still be read as the answer to the next request when it has
  the same unit, function code and length: nothing else tells them apart. The
  requests that follow a discard first check that the line is quiet (and
  discard again if it is not), and a response that does not match its request
  is reported as an error and discards the line too, so one late answer does
  not shift the answers of later requests; the check may miss an answer that
  is still on its way when the next request starts. On a serial line prefer `MaskWriteRegister` (FC22), which the
  device applies atomically, over a client-side read-modify-write
  (`UpdateRegisterMask`, `WriteRegisterBit` and similar), which writes back a
  value computed from what was read.
- Modbus/UDP is not standardised: `udp` and `rtuoverudp` assume one ADU per
  datagram. Bytes left in a datagram are dropped when the next request is
  written, and a datagram longer than 260 bytes is cut off by the socket.
