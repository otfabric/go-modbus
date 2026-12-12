# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in `go-modbus`, please report it responsibly.

**Do not open a public GitHub issue for security vulnerabilities.**

Instead, please email **security@otfabric.io**, or open a private advisory on GitHub (the [Security](https://github.com/otfabric/go-modbus/security) tab → **Advisories** → **Report a vulnerability**), with:

- A description of the vulnerability
- Steps to reproduce the issue, ideally a minimal program or test
- The affected version(s)
- Any potential impact you've identified

We will acknowledge your report within 48 hours and aim to provide a fix or mitigation within 7 days for critical issues.

## Supported Versions

| Version | Supported |
|---------|-----------|
| Latest release | Yes |
| Older releases | Best effort |

## Security Considerations

### Modbus Has No Built-In Security

Modbus TCP, UDP, RTU and ASCII carry no authentication and no encryption: anyone who can reach a device can read and write it, and anyone on the path can read or alter the traffic. Of the transports this library offers, only `tcp+tls://` (Modbus Security, MBAPS) protects the connection.

- **Keep plain Modbus traffic on isolated, trusted networks**; never expose port 502 to the Internet
- **Use `tcp+tls://` across untrusted networks**, or put a VPN or secured gateway in front of the device

### TLS (`tcp+tls://`)

- Both sides authenticate: the client requires a client certificate (`TLSClientCert`) and the CA or server certificates it trusts (`TLSRootCAs`); the server requires a server certificate and the CAs it accepts client certificates from. A configuration without them is rejected
- TLS 1.2 is the minimum version
- Keep private keys out of source control and give key files restrictive permissions (`chmod 600`)
- The server passes the role from the client certificate's Modbus role extension to handlers as `ClientRole`. The library attaches no meaning to a role: what a role may do is the application's decision, made in `ServerConfig.Authorizer` (below) or in the handlers. A certificate whose role extension the server cannot use (more than one, or not exactly one DER UTF8String) is served with no role; `TLSHandshakeMetrics` reports it with `RoleErr` wrapping `ErrInvalidRole`, and the authorizer sees the same error in `AuthorizationRequest.ClientRoleErr`, so a policy can refuse such a client while still serving one without a role
- Certificate verification against `TLSClientCAs` decides whether a client may complete the handshake; `ServerConfig.ConnectionAuthorizer` (since v1.23.0, below) decides whether a verified client may connect at all

### Restricting Destinations

`Config.Dialer` sets the function that opens every network connection of a client (`tcp`, `tcp+tls`, `udp`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`), including the ones it dials again after a lost connection and the connections of the pool. An application that lets users reach only approved hosts should enforce the allowlist there, for example in a `net.Dialer.Control` hook, which sees the resolved IP right before connecting; checking the host name in `Config.URL` before `New` leaves a DNS-rebinding gap. The serial transports (`rtu`, `ascii`) do not dial, and `modbus-cli` does not set a dialer. On Windows they open a device name only (`COM3`, `\\.\COM10`, a device interface name); `Config.SerialUncheckedAddress` opens the device of the URL as given, so set it only for a device from a trusted source. For `tcp+tls` the TLS handshake and certificate checks run on the connection the dialer returns, against the host name of the URL, so a dialer that sends the connection elsewhere (a proxy, a pinned address) does not weaken them. See [API.md § 2.1](API.md#21-config).

### Running a Server

- A plain `tcp://` server accepts any client that can reach it. Bind it to a specific interface rather than all interfaces where you can, and restrict access at the network level
- A `udp://` or `rtuoverudp://` server (since v1.35.0) answers any datagram that reaches it, to the source address the datagram names, which nothing authenticates. An answer can be much larger than its request: up to about 32 times on `udp` (Report Server ID, FC17: a request of 8 bytes, an answer of up to 260) and about 64 times on `rtuoverudp` (FC17: 4 bytes, up to 256), depending on the function codes the handler serves and what it answers. A server reachable from untrusted hosts can therefore be used to amplify traffic towards a third party whose address they forge. It keeps no per-source limit for the same reason: a forged source would spend another's. Serve UDP only on a trusted network, behind a firewall that drops datagrams from elsewhere. `ServerConfig.Authorizer` sees `ClientAddr` and can refuse requests, but a decision on it authenticates nothing on UDP: it can refuse sources, never grant them, since a datagram that forges an allowed source has its writes executed without the forger seeing the answer. Every datagram is still read. Its work is bounded: one goroutine reads the socket, 16 serve requests and 16 more requests wait; datagrams beyond them, and those that are not one well-formed request, are dropped and counted (`Server.FramesDropped`), never answered
- An `rtuovertcp://`, `asciiovertcp://` or `ascii://` server, like `rtu://`, carries no authentication either; the connection settings and `AllowClient` of `tcp://` apply to the two that accept connections. On a serial line shared with other slaves set `ServerConfig.UnitIDs` (required on `ascii://`), so that the server answers only its own address
- `ServerConfig.AllowClient` refuses a `tcp` or `tcp+tls` client by its remote address before anything is read from it. Since v1.27.0 it runs on the connection's own goroutine, after the connection took its `MaxClients` slot and `MaxClientsPerHost` count, which it holds until `AllowClient` returns: one that blocks (a remote allow-list that hangs) holds those slots, not the accept loop, and a flood of connections finds the slots taken and is refused, counted, without asking it. Since v1.28.0 it is asked about at most the share of each source at once (`MaxPendingPerHost`, below): one source's flood cannot hold the slots against another source. Up to v1.26.0 it ran on the accept loop, and one that blocked held every new connection. It is an allow-list inside the process, not a substitute for network-level filtering: the TCP connection has been established when it runs, a source address can be spoofed on a network you do not control, and on `tcp+tls` it runs before the handshake, so it cannot decide on the client certificate
- Set `MaxClients` and `Timeout` so that idle or excess connections cannot exhaust the server. A client that sends requests but does not read the answers is disconnected once a response cannot be written within `Timeout`
- On a `tcp+tls://` server a connection counts against `MaxClients` from accept, before its TLS handshake, which must complete within `TLSHandshakeTimeout` (default 10 s). When every slot is taken, a new connection replaces the oldest one that has not completed its handshake, taken from the host with the most such connections; connections that completed their handshake are never closed to make room. Since v1.28.0 each source (an IPv4 address or an IPv6 /64) runs at most its share of admissions at once (`MaxPendingPerHost`, by default max(1, MaxClients/8)), its replaced handshakes whose callbacks or signer still run included; its further connections wait in their slots without running application code, and with every slot taken a connection from a source below its share replaces one of them. One source can then neither keep another below its share from being admitted nor fill the places of replaced handshakes: denying admission takes at least eight sources at their share by default. Many sources can still crowd out a client whose handshake is slow: limit connection rates at the network edge (firewall, rate limiter) where untrusted hosts can reach the listener
- Handlers receive data from the network: validate addresses, quantities and values before acting on them, especially for writes that drive physical equipment. A handler that panics is stopped there and answered with a Server Device Failure exception, but that is not a substitute for validation. A callback that calls `runtime.Goexit` ends its connection, which is closed and reported with `CloseCallbackExited` (since v1.24.0; before, its `MaxClients` slot was held until `Stop`)
- `ServerMetrics` hooks receive the unit ID and the function code as the client sent them, `OnRequest` for every request read, before the server has checked, authorized or handled it: bound them before using them as an index or a label, and do not count `OnRequest` as a handler call. A hook that panics is logged with its stack, and the request is answered as usual
- A `ServerConfig.Metrics` value that wraps another one hides the optional interfaces of the wrapped value unless it implements and forwards them: assert them at compile time (`var _ modbus.AuthorizationDecisionMetrics = (*T)(nil)`) and check `Server.MetricsExtensions` at start (since v1.24.0), as [examples/security_hooks](examples/security_hooks/security_hooks.go) does
- When the listener cannot accept (no file descriptors left, for example), the server retries with a wait that grows from 5 ms to 1 s between attempts and logs each failure; `AcceptErrorMetrics` reports each one
- A handler that serves state shared between connections returns a copy of it: the server encodes the returned slice after the handler has returned ([API.md § 13](API.md#13-ownership-of-slices))

### Opt-in Server Hardening

Since v1.21.0. Every setting here is off by default, and the library chooses no thresholds: the right values depend on the clients, the network and the device. Left at zero, the server behaves as before. (The share of a source in admission, `MaxPendingPerHost`, is on by default since v1.28.0; see Running a Server.)

| Setting | Bounds | Reported as |
|---|---|---|
| `MaxClientsPerHost` | connections at once from one source (an IPv4 address, or since v1.28.0 an IPv6 /64), handshaking ones included; refused at accept, before anything is read | `RejectPerHostLimit` |
| `FirstRequestTimeout` | time from the start of serving (after the TLS handshake) to the first complete request: a client that connects and stays silent | `CloseFirstRequestTimeout` |
| `FrameTimeout` | time from a request's first byte to its last: a client that trickles a request in, byte by byte, to hold the connection | `CloseFrameTimeout` |
| `Authorizer` | which requests reach the handlers (below) | `ServerMetrics.OnError` with `ErrNotAuthorized`; each decision with its inputs to `AuthorizationDecisionMetrics` (since v1.23.0) |
| `ConnectionAuthorizer` | which verified `tcp+tls` clients are served at all, after the handshake and before any request (below; since v1.23.0) | `RejectNotAuthorized`, with `ServerConnectionEvent.Err` |

- `MaxClientsPerHost` counts sources: clients behind one NAT, proxy or gateway, or in one IPv6 /64, share one, so size it for the largest legitimate group, or leave it off where that is unknown
- `FrameTimeout` well above the round-trip time of the slowest legitimate client avoids cutting off a request split over several TCP segments; it runs alongside `Timeout`, and the earlier of the two ends the wait
- There is no rate limit on new connections: a global rate would let one peer lock out every client, and per-peer rates need state that belongs in a firewall or a rate limiter in front of the listener

### Request Authorization

`ServerConfig.Authorizer` is asked about every request before a handler serves it, with the client's address and role, the unit, the function code, whether it reads, writes or diagnoses, and the addresses and quantities it touches ([API.md § 3.6](API.md#36-request-authorization)). A refused request never reaches the handler, so it has no effect on the device; the client is answered with Illegal Function (01), or the exception the authorizer chose. An authorizer that panics refuses the request (Server Device Failure), one that calls `runtime.Goexit` refuses it and ends the connection: a failed authorizer never lets a request through. Since v1.24.0 an authorizer that allows after the server stopped, or after the application closed the connection, has refused too (`ErrDecisionEnded`); a client that disconnects does not end a decision, so the requests it sent before are still decided and served. The authorizer is supplemental: it comes after the server's own checks and can only refuse. It grants one request and sees addresses and quantities, not the values written; a policy on values belongs in the handler. A handler that makes such a decision itself, and may return it late, refuses when `DecisionEnded(ctx)` is not nil, so that it grants nothing after the server stopped or the connection was closed, as the authorizer does (since v1.25.0; `context.Cause(ctx)` says which event ended the context first, [API.md § 3.3](API.md#33-requesthandler-interface)). Typical policies: read-only for clients without an operator role, no writes to unit 0, writes only to an address range. `AccessDiagnostic` is not read-only: FC08 sub-functions restart the communications port, change the ASCII delimiter, force Listen Only Mode or clear counters (V1.1b3 section 6.8.1), so a read-only policy checks `SubFunction`, as [examples/security_hooks](examples/security_hooks/security_hooks.go) does.

The authorizer is a check inside the process. Role-based decisions are only as strong as the certificate that carries the role: they are meaningful on `tcp+tls://`, where the role comes from a verified certificate; on `tcp://` the address is all there is, and it can be spoofed on a network you do not control.

### Connection Authorization

Since v1.23.0. `ServerConfig.ConnectionAuthorizer` runs on a `tcp+tls://` server once a client's certificate chain has been verified against `TLSClientCAs`, before any request of the connection is read ([API.md § 3.7](API.md#37-connection-authorization)). It receives what `TLSHandshakeMetrics` reports: the peer certificates, the verified chains, the Modbus Role and `RoleErr`, the addresses and the `ConnectionID`. An error refuses the connection: it is closed without serving a request and reported as `RejectNotAuthorized`. An authorizer that panics refuses it too: it fails closed. Typical policies: accept only chains that end at one pinned CA when `TLSClientCAs` holds several, refuse certificates the application has revoked (the library checks no CRL or OCSP), refuse an unusable Role extension outright, require a subject or a SAN. The library imposes no model of users, tenants or roles; [examples/security_hooks](examples/security_hooks/security_hooks.go) pins a CA and keeps a revocation list.

The connection holds its `MaxClients` slot and its `MaxClientsPerHost` count while the authorizer runs, and is not evicted for a newer one: keep it fast and non-blocking (look up in memory, not over the network). The server sets no deadline for it; it ends with `Stop` or `Shutdown` and with `Server.CloseConnection`, and an allow after either refuses the connection (since v1.24.0; before, a connection allowed after `Stop` was served). It is not available on `tcp://`, which has no verified identity; `AllowClient` decides by address there and on `tcp+tls://` before the handshake.

A connection decision grants the connection for its life: it is not asked again, also not when the client's certificate expires or is revoked while the connection is open. To end what it granted, an application closes the connection with `Server.CloseConnection` and the `ConnectionID` of the decision (since v1.24.0): no request of the connection is dispatched after it, the one in progress is not answered, and the close is reported as `CloseByApplication`. A `RequestAuthorizer` can do the same for the connection of a request it refuses.

### TLS Configuration

Since v1.24.0 `ServerConfig.ConfigureTLS` and `Config.ConfigureTLS` add to the `tls.Config` the library builds: cipher suites and curves, a certificate that is rotated (`GetCertificate`, `GetClientCertificate`), checks of the application's own during the handshake (`VerifyPeerCertificate`, `VerifyConnection`, for example a CRL or OCSP check), another `ServerName` for an endpoint given by its address. They can restrict, not widen: `NewServer` and `New` refuse a result without a verified client certificate on the server, with `InsecureSkipVerify`, nil `RootCAs` or an empty `ServerName` on the client, below TLS 1.2, or with `GetConfigForClient`, with a configuration error.

### Audit Records

`AuthorizationDecisionMetrics` (since v1.23.0) reports each decision of `ServerConfig.Authorizer` with the request it was asked about. Every server report of a request carries the `ConnectionID` and a per-connection `RequestSeq`, so that a decision, its PDU record (`ServerConfig.PDUTap`) and a protocol violation can be joined into one audit record. What an audit record contains, how it is protected and where it is kept are the application's: the callbacks run synchronously on the connection's goroutine, so hand the facts to a buffered channel without blocking and count what is dropped, as the example does. `ServerConfig.PDUTap` sees register values and write payloads: treat an audit trail built from it as sensitive.

### What the Library Is Not

The observation hooks ([OBSERVABILITY.md](OBSERVABILITY.md), "Security-relevant facts") report what the library sees: refused and closed connections and why, TLS handshakes and their certificates, framing violations, refused requests. go-modbus is not an intrusion detection or prevention system, nor a SIEM: it has no detection rules, no severities, no event schema, no alerting and no dependency on a monitoring product. Deciding what is suspicious, correlating it and forwarding it is the application's. The facts are not a complete record of what reached the host: what the operating system or the TLS stack dropped before the library saw it is not reported.

### Writing to Devices

- Writes change the state of physical equipment. Validate what your application writes and to which unit
- With a `RetryPolicy`, a write can be delivered more than once if the response is lost after the request was sent. Do not enable retries for writes that are not safe to repeat (see [API.md](API.md))

### Logging and Metrics

- Logging is off by default. Debug-level logging prints every frame sent and received, including register values; treat such logs as sensitive operational data (see [OBSERVABILITY.md](OBSERVABILITY.md))
- A `PDUTap`, on the client or the server (`ServerConfig.PDUTap`), receives every request and response PDU, register values and write payloads included: treat what it records the same way. On the server the request PDUs are what clients sent, at most 253 bytes each, and the tap sees requests the handlers will reject: bound and validate them before using them as an index or a label

### Dependencies

`make check` runs `govulncheck`. Vulnerabilities reported in the Go standard library are fixed by building with a patched Go release.
