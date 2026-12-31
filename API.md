# `github.com/otfabric/go-modbus` — Public API Reference

This document covers every exported type, function, and interface in the library.
All examples assume `import "github.com/otfabric/go-modbus"`.

For a short error taxonomy see **[ERRORS.md](ERRORS.md)**. For logging and metrics
defaults see **[OBSERVABILITY.md](OBSERVABILITY.md)**.

---

## Table of Contents

1. [Transport modes and URL schemes](#1-transport-modes-and-url-schemes)
2. [Client](#2-client)
   - [Configuration](#21-config)
   - [Lifecycle](#22-lifecycle)
   - [Read operations](#23-read-operations)
   - [Write operations](#24-write-operations)
   - [Advanced register operations (FC20/21/23/24)](#25-advanced-register-operations-fc20212324)
   - [Device identification (FC43)](#26-device-identification-fc43)
   - [Modbus device detection](#27-modbus-device-detection)
   - [SunSpec discovery](#28-sunspec-discovery)
   - [Serial-line FCs and Diagnostics (FC07/FC08/FC0B/FC0C/FC11)](#29-serial-line-function-codes-and-diagnostics-fc07fc08fc0bfc0cfc11)
3. [Server](#3-server)
   - [Configuration](#31-serverconfig)
   - [Lifecycle](#32-lifecycle)
   - [RequestHandler interface](#33-requesthandler-interface)
   - [Request types](#34-request-types)
   - [Optional handler interfaces (FC07, FC08, FC0B, FC0C, FC17, FC20–FC24, FC43)](#35-optional-handler-interfaces)
   - [Request authorization](#36-request-authorization)
   - [Connection authorization](#37-connection-authorization)
4. [Errors](#4-errors) — also [ERRORS.md](ERRORS.md)
5. [Logging](#5-logging) — also [OBSERVABILITY.md](OBSERVABILITY.md)
6. [Metrics](#6-metrics) — also [OBSERVABILITY.md](OBSERVABILITY.md)
7. [Retry policy](#7-retry-policy)
8. [Connection pool](#8-connection-pool)
9. [TLS helpers](#9-tls-helpers)
10. [Type constants](#10-type-constants)
11. [Codec API](#11-codec-api)
12. [Batch reads (package batch)](#12-batch-reads-package-batch)
13. [Ownership of slices](#13-ownership-of-slices)

---

## 1. Transport modes and URL schemes

The `URL` field in both `Config` and `ServerConfig` encodes the
transport type and the address using the `<scheme>://<address>` format.

| Scheme | Transport | Client | Server |
|---|---|---|---|
| `rtu://<device>` | Modbus RTU over serial | ✓ | ✓ |
| `rtuovertcp://<host:port>` | Modbus RTU framing over TCP | ✓ | ✓ (since v1.35.0) |
| `rtuoverudp://<host:port>` | Modbus RTU framing over UDP | ✓ | ✓ (since v1.35.0) |
| `ascii://<device>` | Modbus ASCII over serial | ✓ | ✓ (since v1.35.0) |
| `asciiovertcp://<host:port>` | Modbus ASCII framing over TCP | ✓ | ✓ (since v1.35.0) |
| `tcp://<host:port>` | Modbus TCP (MBAP) | ✓ | ✓ |
| `tcp+tls://<host:port>` | Modbus TCP over TLS (MBAPS) | ✓ | ✓ |
| `udp://<host:port>` | Modbus TCP framing over UDP | ✓ | ✓ (since v1.35.0) |

**Standard ports:** `PortModbusTCP` (502) and `PortModbusTLS` (802) are package constants for use in URLs or documentation. Modbus RTU over TCP has no standard port.

---

## 2. Client

### 2.1 `Config`

```go
type Config struct {
    // URL encodes the transport type and target address (required).
    // Examples: "tcp://plc.local:502", "rtu:///dev/ttyUSB0", "tcp+tls://plc.local:802"
    URL string

    // Speed is the serial baud rate (rtu and ascii only). Default: 19200.
    Speed uint

    // DataBits is the number of data bits per character (rtu and ascii only).
    // Default: 8 for rtu, 7 for ascii.
    DataBits uint

    // Parity is the serial parity mode (rtu and ascii only). Default: ParityNone.
    Parity Parity

    // StopBits is the number of serial stop bits (rtu and ascii only).
    // Default: 2 when ParityNone, 1 otherwise.
    StopBits uint

    // SerialVerifySettings reads the line settings back after the port is
    // opened and fails the open when the port did not take them (rtu and
    // ascii only; go-serial Config.VerifySettings). Default: false.
    // See "Serial port checks" below.
    SerialVerifySettings bool

    // SerialUncheckedAddress opens the device of URL on Windows as given,
    // instead of accepting a device name only (rtu and ascii only; go-serial
    // Config.UncheckedAddress). Default: false. See "Serial port checks" below.
    SerialUncheckedAddress bool

    // SerialFlowControl is the serial line's flow control (rtu and ascii
    // only; go-serial Config.FlowControl). Default: none. See "Serial line"
    // below. Since v1.34.0.
    SerialFlowControl serial.FlowControl

    // SerialRS485 puts the port in RS-485 mode, RTS driven around each frame
    // sent (rtu and ascii only; go-serial Config.RS485). Default: off. See
    // "Serial line" below. Since v1.34.0.
    SerialRS485 serial.RS485Config

    // BroadcastDelay makes unit id 0 the line's broadcast address (rtu and
    // ascii only): a write to it awaits no answer. Default: off. See
    // "Broadcasts" below. Since v1.36.0.
    BroadcastDelay time.Duration

    // Timeout is the per-request I/O deadline. If 0, a sensible default is applied:
    // 300 ms for RTU, 1 s for all TCP/UDP modes. A context deadline that comes
    // earlier ends the request earlier; a later one does not extend it. On tcp and tcp+tls the connection a
    // request timed out on is closed; the next request dials a new one (see 2.2).
    // Above MaxTimeout (10 min) is a configuration error (since v1.32.0).
    Timeout time.Duration

    // DialTimeout is the maximum time to establish a connection (TCP dial, TLS
    // handshake, UDP dial). 0 uses a sensible default: 5 s for TCP/UDP, 15 s for TLS.
    // Does not apply to serial (rtu, ascii) transports. Above MaxTimeout
    // (10 min) is a configuration error (since v1.33.0).
    DialTimeout time.Duration

    // Dialer opens the network connections of the client. Nil (default) uses
    // net.Dialer. Every network transport uses it; tcp+tls runs its TLS
    // handshake on the connection it returns. Not used by rtu and ascii.
    // See "Custom dialer" below.
    Dialer Dialer

    // TLSClientCert is the client-side TLS certificate and private key (tcp+tls only).
    // Required: mutual TLS authentication is mandatory per the MBAPS spec.
    TLSClientCert *tls.Certificate

    // TLSRootCAs contains CAs (or leaf certs for pinning) used to verify the server
    // certificate (tcp+tls only). Required.
    TLSRootCAs *x509.CertPool

    // ConfigureTLS, when set, is asked once by New to add to the tls.Config
    // of every tcp+tls connection (suites, curves, GetClientCertificate,
    // VerifyPeerCertificate, VerifyConnection, another ServerName). A result
    // with InsecureSkipVerify, nil RootCAs, an empty ServerName, no
    // certificate or below TLS 1.2 is a configuration error; so is setting
    // it on another scheme. Since v1.24.0. Since v1.31.0 so is one that would
    // run the application's code while a request reads or writes
    // (Renegotiation other than tls.RenegotiateNever, Rand, Time with a
    // ClientSessionCache); a ClientSessionCache's Put runs on a goroutine of
    // the client's, a ticket beyond 16 waiting is dropped (EventsDropped).
    ConfigureTLS TLSConfigurer

    // Logger is the sink for log output. If nil (default), logging is disabled
    // (no-op logger). Build a value with NewStdLogger, NewSlogLogger, or NopLogger.
    Logger Logger

    // RetryPolicy controls automatic retry of failed requests.
    // Nil (default) is equivalent to NoRetry().
    // Applies to reads and writes; see § 7 for at-least-once write semantics.
    // An attempt whose outcome is unknown (ErrOutcomeUnknown) is never retried
    // (since v1.32.0).
    RetryPolicy RetryPolicy

    // RetryDecisionTimeout bounds each call of the ShouldRetry of a
    // RetryPolicy of the application: past it the request is not retried and
    // fails with its attempt's error and ErrDecisionTimedOut; the call is
    // counted in ClientInfo.RetryDecisions. At most MaxConns+1 calls run at
    // once, abandoned or not (since v1.33.0); a request that would start one
    // more fails closed without calling it (NotCalled). 0 means
    // DefaultDecisionTimeout (5 s); above MaxDecisionTimeout (1 min) or
    // negative is a configuration error. Since v1.32.0.
    RetryDecisionTimeout time.Duration

    // Metrics receives callbacks for every request outcome.
    // Nil (default) disables collection.
    Metrics ClientMetrics

    // PDUTap receives the raw request and response PDUs of every answered
    // request, with the receive time. Nil (default) disables it.
    // See § 6 "PDUTap".
    PDUTap PDUTap

    // AllowedFunctionCodes restricts the function codes the client sends.
    // Nil or empty (default) means no restriction. A request with any other
    // function code fails with ErrFunctionCodeNotAllowed and is not sent.
    // See "Function code allow-list" below.
    AllowedFunctionCodes []FunctionCode

    // MinConns is the number of connections pre-warmed during Open().
    // Applies to TCP-based transports only. 0 = no pre-warming.
    MinConns int

    // MaxConns is the pool size. 0 or 1 = single connection (default).
    // Values > 1 enable the connection pool for concurrent goroutines.
    // Applies to TCP-based transports only.
    MaxConns int
}
```

**Configuration grouping** — for larger setups, use grouped sub-structs:

```text
type TransportConfig struct {
    URL, Speed, DataBits, Parity, StopBits, DialTimeout, Dialer, TLSClientCert, TLSRootCAs,
    SerialVerifySettings, SerialUncheckedAddress, SerialFlowControl, SerialRS485,
    BroadcastDelay
}

type ExecutionConfig struct {
    Timeout, RetryPolicy, MinConns, MaxConns, AllowedFunctionCodes
}

type ObservabilityConfig struct {
    Logger, Metrics, PDUTap
}

func NewConfig(tc TransportConfig, ec ExecutionConfig, oc ObservabilityConfig) Config
```

**Function code allow-list** — `AllowedFunctionCodes` limits what a client can
send, for example to make it read-only:

```go
client, err := modbus.New(modbus.Config{
    URL: "tcp://plc:502",
    AllowedFunctionCodes: []modbus.FunctionCode{
        modbus.FCReadHoldingRegisters, modbus.FCReadInputRegisters,
    },
})
// client.WriteRegister(...) now fails with modbus.ErrFunctionCodeNotAllowed.
```

- The check is made at the one place every request passes on its way to the
  transport, on every transport. It covers every client method, the probe
  helpers (`SupportsFunction`, `SupportsDeviceIdentification`, `ProbeFunction`),
  and the `sunspec` and `codec` helpers, which read and write through the client.
- A refused request fails with an error that wraps `ErrFunctionCodeNotAllowed`
  and names the function code. Nothing is sent, no connection is dialled, the
  `RetryPolicy` is not consulted, and the client and its connections are left as
  they were. The refusal does not depend on the client being open.
- Each request is checked on its own. `WriteRegisterBit` and `UpdateRegisterMask`
  read a register (FC03) and then write it (FC06): with only the reads allowed,
  the read is sent and the write is refused.
- Arguments are validated first: a call with invalid arguments fails with its
  `*ParameterError`, as it does without a list.
- Metrics: a refused request is reported as `OnRequest` followed by `OnError`
  with the wrapped `ErrFunctionCodeNotAllowed`. `AttemptMetrics` sees nothing,
  as there is no transport attempt.
- `New` copies the list, and rejects (`*ConfigurationError`) a list that holds
  0x00 or a code with the exception bit set (0x80..0xFF). Any code from 0x01 to
  0x7F is accepted.

**Custom dialer** — `Dialer` replaces how the client opens its network
connections, for example to check the resolved address against an allowlist,
to dial through a SOCKS or HTTP proxy, or to hand the client an in-memory
connection in tests:

```go
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
```

```go
allow := func(ip netip.Addr) bool { return ip == netip.MustParseAddr("10.0.0.7") }
d := net.Dialer{
    // Control sees the resolved address right before connecting, so a name
    // that resolves to another host later (DNS rebinding) is still refused.
    Control: func(_, address string, _ syscall.RawConn) error {
        ap, err := netip.ParseAddrPort(address)
        if err != nil || !allow(ap.Addr().Unmap()) {
            return fmt.Errorf("destination %s not allowed", address)
        }
        return nil
    },
}
client, err := modbus.New(modbus.Config{URL: "tcp://plc.local:502", Dialer: d.DialContext})
```

| Transport | `network` | After the dial |
|---|---|---|
| `tcp`, `rtuovertcp`, `asciiovertcp` | `"tcp"` | used as is |
| `tcp+tls` | `"tcp"` | TLS handshake on the connection (`tls.Client`), server name = host of the URL |
| `udp`, `rtuoverudp` | `"udp"` | each `Read` must return one datagram and each `Write` send one |
| `rtu`, `ascii` | — | not used |

- `addr` is the `host:port` of the URL as written, not resolved.
- The context carries the dial timeout (`DialTimeout` or its default); for
  `tcp+tls` the same deadline also bounds the handshake. When the dial
  replaces a lost connection during a request (see "An open client stays open"
  below), the context is also the request's: cancelling the request ends the
  dial. `Open` dials with the dial timeout only; `OpenContext` with the dial
  timeout and its own context. The context ends once the dial (and handshake)
  returns, so the connection must not depend on it.
- The dialer must return a connection exactly when the error is nil. A
  connection returned together with an error is closed. A nil connection
  without an error fails the dial.
- A failed dial or handshake returns an error that starts with
  `modbus: dial <network> <addr>:` or `modbus: tls handshake tcp <addr>:` and
  wraps the cause: `errors.Is` and `errors.As` reach the dialer's own error.
  When the cause is a `*net.OpError` for the same dial (same network and
  address), the address is not repeated:
  `modbus: dial tcp 10.0.0.5:502: connect: connection refused`. A host name
  that resolved to another address keeps both:
  `modbus: dial tcp plc.local:502: dial tcp 10.0.0.5:502: …`.
  It reports `Timeout()` when the cause does. A re-dial during a request that
  times out also matches `ErrRequestTimedOut`.
- The pool (`MaxConns > 1`) dials every connection through it, pre-warmed or
  not.
- A dialer that does not return normally fails the dial with an error that
  says so (`Config.Dialer did not return normally: …`), logged at error level
  with its stack. So does a method of a connection it returned: that method
  fails with such an error, the request using it fails and the connection is
  not used again; `LocalAddr` and `RemoteAddr` return nil then, and `Close`
  returns the error. This holds on the client's own goroutines too, such as the
  one that interrupts the I/O of a request whose context ended. The methods of
  the errors its connections return run once, on the connection's goroutine,
  within the connection's bound (since v1.31.0); once the request has let the
  connection go, `errors.Is` and `errors.As` on the request's error reach the
  application's error, on the caller's goroutine.
- Everything that runs on a client goes through it: the probe and detection
  helpers, `batch`, `codec` and `sunspec`. `modbus-cli` does not set one.

**Serial port checks** — `rtu` and `ascii` open their device with
[go-serial](https://github.com/otfabric/go-serial). Two of its settings are
passed through to its `serial.Config`. Both are false by default, and a
`Config` without them opens the port as before:

| Field | go-serial field | When true |
|---|---|---|
| `SerialVerifySettings` | `serial.Config.VerifySettings` | After the port is opened, its speed, data bits, stop bits and parity are read back from the driver. A setting the port did not take fails the open with a `*serial.ConfigError` that wraps `serial.ErrInvalidConfig` and names the setting in `Field`, and the port is closed. Linux, macOS and the BSDs only; no effect on Windows, where the open already fails when the driver refuses a setting |
| `SerialUncheckedAddress` | `serial.Config.UncheckedAddress` | On Windows the device of `URL` is opened as given, as go-modbus v1.16.1 and earlier did. Without it, Windows takes a device name only (`COM3`, `COM3:`, `COM10`, `\\.\COM10`, a `\\?\` device interface name, `\\.\Global\NAME`, `\\.\GLOBALROOT\Device\NAME`), and any other form fails the open with a `*serial.ConfigError` before anything is opened. Set it only for a device from a trusted source. No effect on other systems |

- `Open` and `OpenContext` return the error as go-serial gave it, and so does
  the request that opens the port again after the port failed:
  `errors.As(err, &cfgErr)` with `var cfgErr *serial.ConfigError` reaches it.
- A pseudo-terminal on Linux takes 8 data bits without parity whatever is
  asked. With `SerialVerifySettings`, any other data bits or a parity fail
  there: an RTU line at 8E1 through socat, for example, or `ascii` with its
  default of 7 data bits. A macOS pseudo-terminal keeps the settings.

**Serial line** — two more go-serial settings reach the port of `rtu` and
`ascii` as they are (since v1.34.0). `New` and `ValidateConfig` refuse what
the port cannot take with a `*ConfigurationError` (`ErrConfigurationError`)
naming the field, before anything is opened:

| Field | go-serial field | What it does | Refused |
|---|---|---|---|
| `SerialFlowControl` | `serial.Config.FlowControl` | `serial.FlowRTSCTS` (hardware, RTS and CTS), `serial.FlowXONXOFF` (software) or `serial.FlowDTRDSR` (Windows only; elsewhere the open fails with `serial.ErrUnsupportedPlatform`). Empty or `serial.FlowNone`: none | A value go-serial does not name; `serial.FlowRTSCTS` with `SerialRS485.Enabled`, as RS-485 drives RTS |
| `SerialRS485` | `serial.Config.RS485` | With `Enabled`, the driver raises and drops RTS around each frame sent: `RtsHighDuringSend` and `RtsHighAfterSend` are RTS's level while and after a frame is sent, `DelayRtsBeforeSend` and `DelayRtsAfterSend` the time between RTS and the frame, `RxDuringTx` keeps the receiver on while sending. Linux and the BSDs whose driver supports it; elsewhere the open fails with `serial.ErrUnsupportedPlatform` | A delay below 0 or above `serial.MaxRS485Delay`, with `Enabled` |

**Broadcasts** — with `Config.BroadcastDelay` set, on `rtu` and `ascii`, unit
id 0 is the broadcast address of the serial line (MODBUS over Serial Line
V1.02, 2.1 and 2.2; since v1.36.0). A write to it (`WriteCoil`, `WriteCoils`,
`WriteRegister`, `WriteRegisters`, `MaskWriteRegister`, `WriteFileRecords`) is
sent once, no answer is awaited, since no slave sends one, and the line stays
quiet for `BroadcastDelay`, the turnaround delay in which the slaves process it
(2.4.1: typically 100 to 200 ms). It then succeeds, which says that it was sent
and not that a slave took it. A context that ends within the delay ends the
write with the context's error, although it was sent. A read of unit 0 is no
broadcast and waits for an answer. Without it (the default) unit 0 has no
meaning of its own and a write to it waits for an answer too. Another scheme, a
negative value and one above `MaxTimeout` are refused with a
`*ConfigurationError`.

### 2.2 Lifecycle

```go
func New(conf Config) (*Client, error)
func ValidateConfig(conf Config) error
func NewConfig(tc TransportConfig, ec ExecutionConfig, oc ObservabilityConfig) Config
func (mc *Client) Open() error
func (mc *Client) OpenContext(ctx context.Context) error
func (mc *Client) Close() error
func (mc *Client) Info() ClientInfo
func (mc *Client) LastObservedTransactionID() uint16
func (mc *Client) SerialPort() serial.Port
```

`New` validates the URL and configuration but does **not** open a network
connection. It returns typed `*ConfigurationError` values on failure.
`ValidateConfig` runs the same validation without creating a client — useful
for CLIs and config-driven systems. `NewConfig` builds a `Config` from grouped
sub-configurations — a convenience alternative to the flat struct literal.
Call `Open` to establish the transport. `Open` is idempotent — calling it on an
already-open client is a no-op. `Close` closes all connections, including the
ones requests are running on.

`SerialPort` returns the go-serial port of an `rtu` or `ascii` client while it
is open, and nil otherwise (another transport, or no connection open). It is for
reading the port's state when a request failed: its modem lines
(`serial.ModemLines`, e.g. CTS held low under RTS/CTS flow control) or what its
receiver flagged. Reading, writing or closing it takes bytes from the client or
ends its connection. The port is lent: it stays valid until the client's
connection closes, and a later `Open` opens a new one.

**`Close` drains, then aborts (since v1.31.0).** Modbus has no release service,
so `Close` is an abort with a bounded graceful drain. Callers waiting for the
connection or a slot of the pool, and requests sleeping between two retry
attempts, return at once with `ErrClientNotOpen`, and no new attempt starts.
The requests in flight are let finish within `Config.Timeout`: one that ends
then returns its own outcome (a failure also matching `ErrClientNotOpen`).
The connections are then closed, under the requests still running: those fail
with `ErrClientNotOpen` and are counted in `ClientInfo.AbandonedRequests`.
Closing the connections has another `Config.Timeout` (below), so `Close`
returns within twice `Config.Timeout`. Up to v1.30.0 `Close` closed the
connections under the requests in flight at once.

**`Close` is bounded (since v1.26.0).** The client is closed as soon as `Close` is
called; once the drain has ended, its connections are closed on a goroutine of the library, because the
`Close` of a `Config.Dialer` connection is the application's code. `Close` waits for
that at most `Config.Timeout`. The closes are reported to `ClientConnectionMetrics`,
and the failures of the connections' methods logged, on goroutines of the library
(since v1.31.0): an observer or a `Logger` that blocks does not hold `Close`. When the connections are still closing then, it
returns an error matching `os.ErrDeadlineExceeded`; the close goes on, and the
closes it ends are reported to `ClientConnectionMetrics` from that goroutine once it
has. A `Close` called while another one is closing (also one that the `Close` of a
`Dialer` connection makes) returns nil when that close ends, or at the same deadline.
The client can be opened again at once. Up to v1.25.0 `Close` waited for the
connections without a bound, and a `Close` made from the `Close` of a `Dialer`
connection never returned (see [docs/upgrading.md](docs/upgrading.md)).

**`Close` during `Open`.** `Open` takes no context, and `Close` does not end an
`Open` that is in progress. A `Close` called while `Open` is still dialling finds
nothing to close and returns nil; `Open` then completes, and the client is open on
the connection it dialled. To end up with a closed client, call `Close` after
`Open` has returned; its dials are bounded by `DialTimeout`.

**`OpenContext`.** `OpenContext(ctx)` is `Open` bounded by `ctx`, with the same
results: nil, or the error of the dial that failed. `ctx` ends the dials it
makes (the TLS handshake included); `DialTimeout` bounds them as well.

| When | `OpenContext` returns | The client |
|---|---|---|
| `ctx` is already done | `ctx.Err()`, before anything is dialled | stays closed |
| `ctx` ends while it dials | an error that matches `ctx.Err()` with `errors.Is` (and the dial's own error, when it had one) | stays closed; what was dialled is closed |
| `ctx` ends once the dials succeeded (a `Dialer` that does not honour it) | `ctx.Err()` | stays closed; the connections are closed |
| the client is already open | nil, whatever `ctx` | stays open |
| `Close` is called while it dials | what it would have returned without the `Close`; the `Close` returns nil | open, as after `Open` |

To end an `OpenContext` in progress, cancel its context: `Close` does not end it,
as it does not end an `Open`. A `Config.Dialer` ends a dial when `ctx` ends only
if it honours its context. The serial lines (`rtu`, `ascii`) open their device
without a context; `ctx` is checked before and after.

**An open client stays open.** Between `Open` and `Close` a request never fails
with `ErrClientNotOpen`. When the client has no usable connection, the next
request dials one, with or without a `RetryPolicy`; if that dial fails, the
request fails with the dial error and the request after it tries again.

**When a connection is replaced.** On `tcp://` and `tcp+tls://` a connection is
never reused after an error that can leave it in the middle of a frame or out of
step with the server: a timeout (including an expired or cancelled context), a
short read, a framing or protocol error (bad MBAP header, wrong unit ID or
function code, a length that contradicts the response), or a transport error.
The connection is closed and the next request runs on a new one. Reusing it
could deliver the rest of an old response as the answer to a new request. A
well-formed Modbus exception response does not affect the connection.

The tunnelled serial framings (`rtuovertcp`, `asciiovertcp`, `rtuoverudp`)
carry no transaction ID, so they replace their socket after every error as
well, timeouts and cancelled or expired contexts included, and after a
response that does not match its request (another unit or function code, a
length that contradicts the response, or a write whose echo differs from the
request): a new socket cannot deliver an answer meant for an earlier request.
The serial lines (`rtu`, `ascii`) keep their port across timeouts and bad
frames — a unit that does not answer is routine on a bus — and replace it only
when the port itself fails. Instead, after a failed or abandoned exchange, or
a response that does not match its request, the next request first discards
what the line delivers: for at least 3 × t3.5 (RTU) or 20 ms (ASCII), and
until the line has been quiet that long, bounded by `Timeout`; the requests
after that first check that the line is quiet, until one finds it so. `udp` keeps its
socket (datagrams keep requests apart); `udp` and `rtuoverudp` drop the bytes
left in a datagram when the next request is written. On a serial line an
answer later than the discard window can still be read as the next one, see
[LIMITATIONS.md](LIMITATIONS.md). A pooled
connection (`MaxConns > 1`) is discarded after any error.

Without a `RetryPolicy` the request that hit the error still fails; it is the
*following* request that runs on the new connection.

**Config auto-correction:** `MaxConns > 1` on non-poolable transports (serial RTU/ASCII, TCP+TLS)
is silently clamped to 1 with a warning log message.

`Info` returns a `ClientInfo` snapshot:

```go
type ClientInfo struct {
    IsOpen      bool          // active transport/connection
    Endpoint    string        // resolved target address
    Transport   TransportKind // "rtu", "tcp", "tcp+tls", "udp", "rtuovertcp", "rtuoverudp", "ascii", "asciiovertcp"
    PoolEnabled bool          // true when MaxConns > 1 AND transport supports pooling
    MaxConns    int           // configured maximum connections

    // MetricsExtensions: which optional extensions of ClientMetrics
    // Config.Metrics implements, as New found them. Since v1.24.0.
    MetricsExtensions ClientMetricsExtensions

    // EventsDropped: events requests neither logged nor reported because one
    // request made more than 256 while it held its connection. Since v1.29.0.
    // Also the events a lane dropped (connection events, TLS session tickets,
    // and since v1.32.0 the failure log of Dialer connections), counted when
    // they are dropped. The total: it includes SecurityEventsDropped.
    EventsDropped uint64
    // SecurityEventsDropped: the security observations among them, counted
    // when they are dropped: connection events beyond the 256 waiting for
    // ClientConnectionMetrics, and TLSHandshakeMetrics and
    // ResponseAnomalyMetrics reports beyond the 64 one request keeps apart
    // from its 256 log entries and ordinary observations. Since v1.34.0.
    SecurityEventsDropped uint64
    // AbandonedDial: a dial runs that nothing waits for any more
    // (AbandonedDials > 0). Since v1.29.0.
    AbandonedDial bool
    // AbandonedDials, AbandonedDialsTotal: such dials running, and their
    // cumulative count. Since v1.32.0.
    AbandonedDials      int
    AbandonedDialsTotal uint64
    // AbandonedConns: Config.Dialer connections the client abandoned whose
    // Read, Write or Close has not returned; at MaxConns+1 (2 for a single
    // connection) a request that needs a new connection fails at once with
    // ErrRequestTimedOut. Since v1.30.0. AbandonedConnsTotal: their
    // cumulative count, since v1.32.0.
    AbandonedConns      int
    AbandonedConnsTotal uint64
    // AbandonedRequests: requests still in flight when the graceful drain
    // of Close ended, whose connections Close closed under them, since New.
    // Since v1.31.0.
    AbandonedRequests uint64
    // AbandonedCloses: the Close calls that returned with an error matching
    // os.ErrDeadlineExceeded, the connections still closing, since New.
    // Since v1.33.0.
    AbandonedCloses uint64
    // AbandonedDeliveries: the client's delivery goroutines
    // (ClientConnectionMetrics, the failure log, ClientSessionCache.Put) a
    // Close left in the application's code; AbandonedDeliveriesTotal: their
    // cumulative count. Since v1.32.0.
    AbandonedDeliveries      int
    AbandonedDeliveriesTotal uint64
    // RetryDecisions: the calls of the application's ShouldRetry (running,
    // abandoned at RetryDecisionTimeout, late, not made). Since v1.32.0.
    RetryDecisions DecisionStats
}
```

The client's observers, its `Logger` and its `RetryPolicy` never run while a
request holds its connection (since v1.29.0): see
[OBSERVABILITY.md](OBSERVABILITY.md#when-the-client-calls-your-code-since-v1290).

`LastObservedTransactionID` returns the MBAP transaction ID of the last successful
TCP response; it is 0 for RTU and other non-TCP transports. In pooled/concurrent
use (`MaxConns > 1`), this is a shared diagnostic value and is not correlated to
any specific request.

```go
client, err := modbus.New(modbus.Config{
    URL:     "tcp://192.168.1.10:502",
    Timeout: 2 * time.Second,
})
if err != nil {
    log.Fatal(err)
}
if err := client.Open(); err != nil {
    log.Fatal(err)
}
defer client.Close()
```

**TLS client:**

```go
cert, _ := tls.LoadX509KeyPair("client.crt", "client.key")
pool, _ := modbus.LoadCertPool("ca.crt")

client, err := modbus.New(modbus.Config{
    URL:           "tcp+tls://plc.local:802",
    TLSClientCert: &cert,
    TLSRootCAs:    pool,
    Timeout:       5 * time.Second,
})
```

### 2.3 Read operations

All read methods share the same signature preamble:

```text
func (mc *Client) <Method>(ctx context.Context, unitID uint8, addr uint16, ...) (..., error)
```

`ctx` propagates cancellation and deadlines. A request ends at the configured
`Timeout` or at the context's deadline, whichever comes first: a context
deadline can shorten a request but not extend it past `Timeout`. To give a slow
request more time, raise `Timeout`. A context that is already cancelled or
expired fails the call with `ctx.Err()` before anything is sent. Cancelling the
context while the request is in flight makes the call return promptly with an
error for which `errors.Is(err, context.Canceled)` is true; an expiring deadline
is reported as `ErrRequestTimedOut`. Either way the request may already have
reached the device. `unitID` is the Modbus slave/unit ID (1–247;
255 is broadcast).

#### Coils and discrete inputs

```go
// FC01 — read one coil
func (mc *Client) ReadCoil(ctx context.Context, unitID uint8, addr uint16) (bool, error)

// FC01 — read multiple coils (quantity ≤ 2000)
func (mc *Client) ReadCoils(ctx context.Context, unitID uint8, addr uint16, quantity uint16) ([]bool, error)

// FC02 — read one discrete input
func (mc *Client) ReadDiscreteInput(ctx context.Context, unitID uint8, addr uint16) (bool, error)

// FC02 — read multiple discrete inputs (quantity ≤ 2000)
func (mc *Client) ReadDiscreteInputs(ctx context.Context, unitID uint8, addr uint16, quantity uint16) ([]bool, error)
```

```go
coils, err := client.ReadCoils(ctx, 1, 0x0000, 8)
// coils[0] = coil at address 0, coils[7] = coil at address 7
```

The byte count of an FC01/FC02 response must be exactly ceil(quantity/8), else `*ProtocolError`. The unused high bits of the last byte are to be zero (V1.1b3 sections 6.1, 6.2); bits a device leaves set there are ignored, not reported.

#### 16-bit registers

```go
// FC03/FC04 — read one register as uint16
func (mc *Client) ReadRegister(ctx context.Context, unitID uint8, addr uint16, regType RegType) (uint16, error)

// FC03/FC04 — read multiple registers as []uint16 (quantity ≤ 125)
func (mc *Client) ReadRegisters(ctx context.Context, unitID uint8, addr uint16, quantity uint16, regType RegType) ([]uint16, error)
```

`regType` is `HoldingRegister` (FC03) or `InputRegister` (FC04).

```go
val, err := client.ReadRegister(ctx, 1, 0x1000, modbus.HoldingRegister)
```

For typed reads (32/64-bit, float, ASCII, BCD, IP, etc.) use the **codec API**: `codec.ReadFromClient[T](mc, ctx, unitID, addr, regType, dec)`. See [§ 11 Codec API](#11-codec-api).

#### Convenience aliases

```go
func (mc *Client) ReadHoldingRegister(ctx context.Context, unitID uint8, addr uint16) (uint16, error)
func (mc *Client) ReadHoldingRegisters(ctx context.Context, unitID uint8, addr uint16, quantity uint16) ([]uint16, error)
func (mc *Client) ReadInputRegister(ctx context.Context, unitID uint8, addr uint16) (uint16, error)
func (mc *Client) ReadInputRegisters(ctx context.Context, unitID uint8, addr uint16, quantity uint16) ([]uint16, error)
```

These are convenience wrappers for `ReadRegister` and `ReadRegisters` with the `RegType` pre-set.

#### Raw bytes

**Transport convenience helpers** — no interpretation or codec; for typed values use the codec API.

```go
// FC03/FC04 — read registers as bytes in wire order (no reordering)
func (mc *Client) ReadRegisterBytes(ctx context.Context, unitID uint8, addr uint16, byteCount uint16, regType RegType) ([]byte, error)
```

**byteCount** is the number of bytes to read (the library reads `ceil(byteCount/2)` registers). To read N registers, pass `byteCount = N*2`. Bytes are returned in wire order. Odd byteCount is valid (e.g. byteCount 3 reads 2 registers and returns exactly 3 bytes, with the trailing padding byte trimmed).

#### Bitfield / masked register operations

Many devices expose booleans and enums inside holding (or input) registers rather than coils. The following helpers read or update individual bits or bit ranges without clobbering adjacent bits.

```go
// FC03/FC04 — read one bit from a register (bitIndex 0 = LSB, 15 = MSB)
func (mc *Client) ReadRegisterBit(ctx context.Context, unitID uint8, addr uint16, bitIndex uint8, regType RegType) (bool, error)

// FC03/FC04 — read count bits from one register starting at bitIndex (count 1–16, bitIndex+count ≤ 16)
func (mc *Client) ReadRegisterBits(ctx context.Context, unitID uint8, addr uint16, bitIndex, count uint8, regType RegType) ([]bool, error)

// FC03 + FC16 — read register, set or clear one bit, write back (holding registers only)
func (mc *Client) WriteRegisterBit(ctx context.Context, unitID uint8, addr uint16, bitIndex uint8, value bool) error

// FC03 + FC16 — read-modify-write: newVal = (old & ^mask) | (value & mask) (holding registers only)
func (mc *Client) UpdateRegisterMask(ctx context.Context, unitID uint8, addr uint16, mask, value uint16) error
```

- **ReadRegisterBit** — Reads one register and returns `(reg>>bitIndex)&1 != 0`. Use for status bits, alarm bits, or single enum bits. `bitIndex > 15` returns `ErrUnexpectedParameters`.
- **ReadRegisterBits** — Reads one register and returns a slice of `count` booleans from `bitIndex` upward. Use for multi-bit mode enums. Invalid `count` or `bitIndex+count > 16` returns `ErrUnexpectedParameters`.
- **WriteRegisterBit** — Read-modify-write: reads the holding register, sets or clears the bit at `bitIndex`, writes back. Other bits unchanged. `bitIndex > 15` returns `ErrUnexpectedParameters`.
- **UpdateRegisterMask** — Read-modify-write: only the bits set in `mask` are updated to the corresponding bits in `value`; all other bits are preserved. Use for control words and mode fields without affecting adjacent bits.

#### Atomic mask write (FC22)

```go
// FC22 (0x16) — server-side atomic read-modify-write: result = (current AND andMask) OR (orMask AND NOT andMask)
func (mc *Client) MaskWriteRegister(ctx context.Context, unitID uint8, addr uint16, andMask, orMask uint16) error
```

Unlike `WriteRegisterBit` and `UpdateRegisterMask` (which do client-side read-modify-write using FC03+FC16), `MaskWriteRegister` is a single atomic operation on the server. Use it when concurrent clients or asynchronous device firmware may modify the same register, and atomicity matters.

**Example — set bit 3 without disturbing other bits:**

```go
err := client.MaskWriteRegister(ctx, 1, 0x0010,
    0xFFFF,  // AND mask: keep all bits
    0x0008,  // OR mask:  set bit 3
)
```

**Example — clear bits 4–7:**

```go
err := client.MaskWriteRegister(ctx, 1, 0x0010,
    0xFF0F,  // AND mask: clear bits 4–7
    0x0000,  // OR mask:  no bits to set
)
```

### 2.4 Write operations

#### Coils

```go
// FC05 — write one coil (true → 0xFF00, false → 0x0000)
func (mc *Client) WriteCoil(ctx context.Context, unitID uint8, addr uint16, value bool) error

// FC05 — write one coil with an arbitrary 16-bit payload (non-standard; use sparingly)
func (mc *Client) WriteCoilRaw(ctx context.Context, unitID uint8, addr uint16, payload uint16) error

// FC15 — write multiple coils (quantity ≤ 1968)
func (mc *Client) WriteCoils(ctx context.Context, unitID uint8, addr uint16, values []bool) error
```

#### 16-bit registers

```go
// FC06 — write one 16-bit register
func (mc *Client) WriteRegister(ctx context.Context, unitID uint8, addr uint16, value uint16) error

// FC16 — write multiple 16-bit registers (quantity ≤ 123)
func (mc *Client) WriteRegisters(ctx context.Context, unitID uint8, addr uint16, values []uint16) error
```

For typed writes (32/64-bit, float, ASCII, BCD, IP, etc.) use the **codec API**: `codec.WriteToClient[T](mc, ctx, unitID, addr, value, enc)`. See [§ 11 Codec API](#11-codec-api).

#### Raw bytes

**Transport convenience helpers** — no interpretation or codec; for typed values use the codec API.

```go
// FC16 — write bytes into registers in wire order (no reordering)
func (mc *Client) WriteRegisterBytes(ctx context.Context, unitID uint8, addr uint16, values []byte) error
```

Odd-length byte slices are zero-padded to the next register boundary (implicit register-boundary handling).

### 2.5 Advanced register operations (FC20/21/23/24)

#### Read/Write Multiple Registers — FC23

Executes a combined write-then-read in a single Modbus transaction. The write
operation is always performed on the server side before the read. Both addresses
are holding registers. Request and response use raw `[]uint16` register values.

```go
// FC23 — write writeValues starting at writeAddr, then read readQty registers
// starting at readAddr, atomically.
// readQty  ≤ 125 (0x7D), len(writeValues) ≤ 121 (0x79)
func (mc *Client) ReadWriteMultipleRegisters(
    ctx         context.Context,
    unitID      uint8,
    readAddr    uint16,
    readQty     uint16,
    writeAddr   uint16,
    writeValues []uint16,
) ([]uint16, error)
```

```go
// Atomically write 3 configuration registers and read back 6 status registers.
result, err := client.ReadWriteMultipleRegisters(ctx, 1,
    0x0100, 6,                            // read 6 regs from 0x0100
    0x0200, []uint16{0x01, 0x02, 0x03},   // write 3 regs at 0x0200
)
```

#### Read FIFO Queue — FC24

Reads the contents of a FIFO queue of holding registers. `addr` is the FIFO
Pointer Address (the count register). The queue count register is returned first
by the server; the library strips it and returns only the queued data registers.

The server returns an exception (`ErrIllegalDataValue`) if the queue has more
than 31 entries.

```go
// FC24 — read the FIFO queue at the given pointer address.
// Returns up to 31 uint16 values (queue count ≤ 31).
func (mc *Client) ReadFIFOQueue(
    ctx    context.Context,
    unitID uint8,
    addr   uint16,
) ([]uint16, error)
```

```go
queue, err := client.ReadFIFOQueue(ctx, 1, 0x04DE)
if err != nil {
    log.Fatal(err)
}
fmt.Printf("FIFO contains %d entries\n", len(queue))
```

#### Read File Records — FC20

Reads one or more groups of registers from a file on the remote device.
Each file contains up to 10 000 records (0–9999); records are addressed by
file number and record number within the file.

```go
// FileRecordRequest describes one sub-request for ReadFileRecords.
type FileRecordRequest struct {
    FileNumber   uint16 // file number (1–0xFFFF)
    RecordNumber uint16 // starting record within the file (0–9999 / 0x270F)
    RecordLength uint16 // number of 16-bit registers to read (≥ 1)
}

// FC20 — read one or more groups of file records.
// Returns one []uint16 slice per sub-request, in the same order.
// Register data is returned in big-endian wire order.
func (mc *Client) ReadFileRecords(
    ctx      context.Context,
    unitID   uint8,
    requests []FileRecordRequest,
) ([][]uint16, error)
```

```go
// Read 2 registers from file 4, record 1, and
// 2 registers from file 3, record 9, in one round-trip.
results, err := client.ReadFileRecords(ctx, 1, []modbus.FileRecordRequest{
    {FileNumber: 4, RecordNumber: 1, RecordLength: 2},
    {FileNumber: 3, RecordNumber: 9, RecordLength: 2},
})
if err != nil {
    log.Fatal(err)
}
fmt.Println("file 4 record 1:", results[0]) // e.g. [0x0DFE 0x0020]
fmt.Println("file 3 record 9:", results[1]) // e.g. [0x33CD 0x0040]
```

The response must fit too: each sub-request is answered with 2 + 2*RecordLength bytes, and their sum, the response data length, is at most 0xF5 (V1.1b3 section 6.14). That is at most 121 registers for one sub-request and fewer in all for several (every sub-response is even, so 244 bytes is the largest sum). Since v1.20.0, requests that ask for more are refused with a `*ParameterError` (`Param` `"RecordLength"` when one sub-request alone is too large, `"requests"` when the sum is) and nothing is sent; up to v1.19.0 they were sent and a conforming server answered with exception 3. The file response length of each sub-response is accepted from 1 upwards: the 0x07 minimum of the response table contradicts the worked example (0x05) and the layout, and is not enforced.

#### Write File Records — FC21

Writes one or more groups of registers to a file on the remote device.
The response is an echo of the entire request; the library validates the echo
before returning.

```go
// FileRecord describes one sub-request for WriteFileRecords.
// The record length is implied by len(Data).
type FileRecord struct {
    FileNumber   uint16   // file number (1–0xFFFF)
    RecordNumber uint16   // starting record within the file (0–9999 / 0x270F)
    Data         []uint16 // register values to write (len ≥ 1)
}

// FC21 — write one or more groups of file records.
// Register values are encoded as big-endian uint16 on the wire.
func (mc *Client) WriteFileRecords(
    ctx     context.Context,
    unitID  uint8,
    records []FileRecord,
) error
```

```go
// Write 3 registers to file 4, starting at record 7.
err := client.WriteFileRecords(ctx, 1, []modbus.FileRecord{
    {
        FileNumber:   4,
        RecordNumber: 7,
        Data:         []uint16{0x06AF, 0x04BE, 0x100D},
    },
})
if err != nil {
    log.Fatal(err)
}
```

---

### 2.6 Device identification (FC43)

Device identification (FC43 / MEI 0x0E) exposes three categories of objects:

- **Basic** (mandatory): VendorName, ProductCode, MajorMinorRevision
- **Regular** (optional): Basic + VendorUrl, ProductName, ModelName, UserApplicationName
- **Extended** (optional): Regular + private/vendor objects (object IDs 0x80–0xFF)

Use **ReadAllDeviceIdentification** to fetch everything the device supports in one call; use **ReadDeviceIdentification** when you need a specific category or a single object.

#### ReadAllDeviceIdentification — get all available identification

```go
func (mc *Client) ReadAllDeviceIdentification(
    ctx    context.Context,
    unitID uint8,
) (*DeviceIdentification, error)
```

Requests the Extended category; the device responds with all objects it implements (basic, regular, and/or extended, per its conformity level). Automatically pages through `MoreFollows`. Prefer this when you want a complete snapshot.

```go
di, err := client.ReadAllDeviceIdentification(ctx, 1)
if err != nil {
    log.Fatal(err)
}
fmt.Printf("Conformity level: 0x%02x\n", di.ConformityLevel)
for _, obj := range di.Objects {
    fmt.Printf("%s = %s\n", obj.Name, obj.Value)
}
```

#### ReadDeviceIdentification — category or single object

```go
func (mc *Client) ReadDeviceIdentification(
    ctx         context.Context,
    unitID      uint8,
    category    DeviceIDCategory,
    startObject DeviceIDObjectID,
) (*DeviceIdentification, error)
```

Sends a FC43 / MEI 0x0E request for a specific category or one object. Pages through `MoreFollows` and returns all objects for that request.

**Read device ID code constants:**

| Constant | Value | Category |
|----------|-------|----------|
| `modbus.DeviceIDBasic` | `0x01` | Basic (VendorName, ProductCode, MajorMinorRevision) |
| `modbus.DeviceIDRegular` | `0x02` | Regular (+ VendorUrl, ProductName, ModelName, UserApplicationName) |
| `modbus.DeviceIDExtended` | `0x03` | Extended (+ private objects 0x80–0xFF) |
| `modbus.DeviceIDIndividual` | `0x04` | Single object (set `startObject` to desired ID) |

For stream access (Basic/Regular/Extended), pass `startObject` as `0x00` to start from the first object. For Individual, pass the desired object ID. If you request a higher category than the device supports, it responds at its actual conformity level, with the objects of that level.

The response's ReadDevId code is to be the request's (V1.1b3 section 6.21, "Same as request ReadDevId code"). For stream access a lower stream code is tolerated, from a device that answers a request above its conformity level with the code of its level, and `DeviceIdentification.Category` reports it; a higher code, or one outside 1..3, is a `*ProtocolError` (since v1.20.0). For individual access (`DeviceIDIndividual`) the code must be 04 and the response must carry exactly one object, the requested one. Number Of Objects is read as the number of objects in that PDU.

**Response types:**

```go
type DeviceIDCategory uint8

const (
    DeviceIDBasic      DeviceIDCategory = 0x01
    DeviceIDRegular    DeviceIDCategory = 0x02
    DeviceIDExtended   DeviceIDCategory = 0x03
    DeviceIDIndividual DeviceIDCategory = 0x04
)

type DeviceIDObjectID uint8

type DeviceIdentification struct {
    Category        DeviceIDCategory
    ConformityLevel uint8
    MoreFollows     bool
    NextObjectID    DeviceIDObjectID
    Objects         []DeviceIdentificationObject
}

type DeviceIdentificationObject struct {
    ID    DeviceIDObjectID
    Name  string
    Value string
}
```

**Example — basic only:**

```go
di, err := client.ReadDeviceIdentification(ctx, 1, modbus.DeviceIDBasic, 0x00)
if err != nil {
    log.Fatal(err)
}
for _, obj := range di.Objects {
    fmt.Printf("%s = %s\n", obj.Name, obj.Value)
}
```

**Example — single object (individual access):**

```go
di, err := client.ReadDeviceIdentification(ctx, 1, modbus.DeviceIDIndividual, 0x04)
if err != nil {
    log.Fatal(err)
}
// di.Objects has one element: ProductName (0x04)
```

#### Conformity level helpers

```go
// SupportsStreamAccess reports whether the device conformity level indicates
// support for stream access (Basic, Regular, or Extended categories).
// True for conformity levels 0x01, 0x02, 0x03, 0x81, 0x82, 0x83.
func (di *DeviceIdentification) SupportsStreamAccess() bool

// SupportsIndividualAccess reports whether the device conformity level
// indicates support for individual object access (category 0x04).
// True for conformity levels 0x81, 0x82, 0x83.
func (di *DeviceIdentification) SupportsIndividualAccess() bool
```

#### Validation rules (FC43/14)

The client enforces the following Modbus-spec validation on FC43 responses:

- **Conformity level** must be one of `0x01, 0x02, 0x03, 0x81, 0x82, 0x83`. Other values
  produce a `*ProtocolError`.
- When **MoreFollows** is `0x00` (no continuation), **NextObjectID** must also be `0x00`.
- For **Individual access** (category `0x04`): `MoreFollows` must be `0x00` and exactly one
  object must be returned.
- Requesting an unknown object ID via stream access causes the device to restart from
  object 0; individual access for an unknown ID returns `ErrIllegalDataAddress`.

#### MEI type 13 (CANopen)

FC43 sub-type 13 (0x0D) is intentionally unsupported. It targets CANopen device profiles
and has no practical use in typical Modbus deployments. Only MEI type 14 (0x0E, Read
Device Identification) is implemented.

---

### 2.7 Modbus device detection

**SupportsFunction** probes the given unit with a single read-style function code and returns whether the unit implements it: it answered with a structurally valid normal response, or with an exception that shows the function was recognised (Illegal Data Address, Illegal Data Value, Server Device Failure, Acknowledge, Server Device Busy, Memory Parity Error). Illegal Function, the gateway exceptions (0x0A, 0x0B) and a timeout return `(false, nil)`. Supported FCs: FC08, FC43, FC03, FC04, FC01, FC02, FC11, FC18, FC20. For any other FC returns `(false, ErrUnexpectedParameters)`. Use after **Open()**.

Error classification: returns `(false, nil)` for expected probe-negative outcomes (timeout, Modbus exception, gateway target failure); returns `(false, err)` for real transport/client errors (broken socket, bad CRC, bad unit ID, client not open). Context cancellation returns `(false, ctx.Err())`.

```go
func (mc *Client) SupportsFunction(ctx context.Context, unitID uint8, fc FunctionCode) (bool, error)
```

**SupportsDeviceIdentification** reports whether the unit supports Read Device Identification (FC43). Equivalent to `SupportsFunction(ctx, unitID, FCEncapsulatedInterface)`. Use after **Open()**.

```go
func (mc *Client) SupportsDeviceIdentification(ctx context.Context, unitID uint8) (bool, error)
```

**ProbeFunction** provides detailed probe diagnostics. Unlike `SupportsFunction`,
it never returns a non-nil error for expected probe-negative outcomes — those are
captured in the `ProbeResult`. Only context cancellation and unsupported probe FCs
return a non-nil error.

`ProbeException` is reported only for an exception to the probed function: function
code plus 0x80, exactly one byte, a code 0x01..0x0B. Any other exception-shaped
response (another function code, a missing or extra byte, code 0x00 or above 0x0B) is
`ProbeValidationFailed` (since v1.20.0; before, any response with the high bit set and
a payload was `ProbeException` with its first byte as the code).

```go
func (mc *Client) ProbeFunction(ctx context.Context, unitID uint8, fc FunctionCode) (ProbeResult, error)

type ProbeOutcome uint8

const (
    ProbeSupported        ProbeOutcome = iota // valid normal response
    ProbeException                            // Modbus exception
    ProbeTimeout                              // no response (timeout/gateway)
    ProbeTransportError                       // broken socket, corruption
    ProbeValidationFailed                     // response received but invalid
)

type ProbeResult struct {
    Outcome       ProbeOutcome
    Supported     bool          // true only when Outcome == ProbeSupported
    ExceptionCode ExceptionCode // set when Outcome == ProbeException
    Err           error         // underlying error for Timeout/TransportError
    ResponseFC    FunctionCode  // response FC (set when a response was received)
    RawPayload    []byte        // raw response payload (non-exception responses)
    Reason        string        // short explanation for non-success outcomes
}
```

---

### 2.8 SunSpec discovery

Transport-level **read-only** SunSpec discovery helpers live in the `sunspec` subpackage (`import "github.com/otfabric/go-modbus/sunspec"`). They detect the SunSpec "SunS" marker, probe candidate base addresses, and enumerate the model chain (model ID and length only). These APIs do not modify device state and do **not** implement point decoding, scale factors, or schema-driven parsing; that belongs in a higher-level SunSpec library.

See the `sunspec` package documentation for the full API: `sunspec.Detect`, `sunspec.ReadModelHeaders` and `sunspec.Discover`. They read through the one-method `sunspec.Reader` interface, which `*modbus.Client` satisfies through a small adapter (as in `examples/sunspec_detect`):

```go
// reader adapts *modbus.Client to sunspec.Reader.
type reader struct{ client *modbus.Client }

func (r reader) ReadRawBytes(ctx context.Context, unitID uint8, addr, byteCount uint16, regType sunspec.RegType) ([]byte, error) {
    return r.client.ReadRegisterBytes(ctx, unitID, addr, byteCount, regType)
}

result, err := sunspec.Discover(ctx, reader{client}, &sunspec.Options{UnitID: 1, RegType: sunspec.HoldingRegister})
```

---

### 2.9 Serial-line function codes and Diagnostics (FC07/FC08/FC0B/FC0C/FC11)

> **Transport-neutral policy:** The Modbus spec labels FC07, FC08, FC0B, and FC0C as
> "Serial Line only," but real-world gateways routinely forward these PDUs over TCP/UDP.
> This library supports all function codes on every transport and does not restrict any FC
> by transport type.

#### Read Exception Status (FC 0x07)

Reads the eight exception status outputs (coils) from the device. Returns a single byte
where each bit represents one exception coil (vendor-defined meaning).

```go
func (mc *Client) ReadExceptionStatus(ctx context.Context, unitID uint8) (status uint8, err error)
```

**Example:**

```go
status, err := client.ReadExceptionStatus(ctx, 1)
if err != nil {
    log.Fatal(err)
}
// status bits 0-7 represent vendor-defined exception coils
```

#### Get Comm Event Counter (FC 0x0B)

Reads the device status and event counter for successful message completions on the
serial line. Useful for determining whether the device has processed a message.

```go
func (mc *Client) GetCommEventCounter(
    ctx    context.Context,
    unitID uint8,
) (*CommEventCounterResponse, error)
```

```go
type CommEventCounterResponse struct {
    Status     uint16
    EventCount uint16
}
```

**Example:**

```go
cr, err := client.GetCommEventCounter(ctx, 1)
if err != nil {
    log.Fatal(err)
}
// cr.Status: 0x0000 = not busy, 0xFFFF = busy
// cr.EventCount: increments on each successful message completion
```

#### Get Comm Event Log (FC 0x0C)

Reads the device status, event count, message count, and a variable-length event log
from the device.

```go
func (mc *Client) GetCommEventLog(
    ctx    context.Context,
    unitID uint8,
) (*CommEventLogResponse, error)
```

```go
type CommEventLogResponse struct {
    Status       uint16
    EventCount   uint16
    MessageCount uint16
    Events       []byte
}
```

**Example:**

```go
cl, err := client.GetCommEventLog(ctx, 1)
if err != nil {
    log.Fatal(err)
}
// cl.Events contains 0-64 event bytes (most recent first)
```

The event field holds 0-64 bytes (V1.1b3 section 6.10): a response with a byte count above 70 (6 + 64) is a `*ProtocolError` (since v1.20.0).

#### Diagnostics (FC 0x08)

Sends a Diagnostics request with a sub-function code and optional data. The response echoes the sub-function and returns sub-function-specific data. Use **DiagnosticSubFunction** constants for well-known sub-functions.

The data field is a whole number of 16-bit items in both directions (V1.1b3 section 6.8, "N x 2 Bytes"), for vendor sub-functions too. `data` of odd length is a `*ParameterError` (`Method` `"Diagnostics"`, `Param` `"data"`) and nothing is sent (since v1.20.0); like the too-long case below, `AllowedFunctionCodes` and a client that is not open are reported first, and `ClientMetrics` sees `OnRequest` and `OnError`. The response must echo the sub-function; its data is returned as received, whatever its length, so that vendor sub-functions stay readable. The typed wrappers (see "Convenience helpers") check the data of the sub-functions they send.

```go
func (mc *Client) Diagnostics(
    ctx        context.Context,
    unitID     uint8,
    subFunction DiagnosticSubFunction,
    data       []byte,
) (*DiagnosticResponse, error)
```

**Sub-function type and constants:**

```go
type DiagnosticSubFunction uint16

const (
    DiagReturnQueryData                   DiagnosticSubFunction = 0x0000 // loopback
    DiagRestartCommunications             DiagnosticSubFunction = 0x0001
    DiagReturnDiagnosticRegister          DiagnosticSubFunction = 0x0002
    DiagChangeASCIIInputDelimiter         DiagnosticSubFunction = 0x0003
    DiagForceListenOnlyMode               DiagnosticSubFunction = 0x0004
    DiagClearCountersAndDiagnosticReg     DiagnosticSubFunction = 0x000A
    DiagReturnBusMessageCount             DiagnosticSubFunction = 0x000B
    DiagReturnBusCommunicationErrorCount  DiagnosticSubFunction = 0x000C
    DiagReturnBusExceptionErrorCount      DiagnosticSubFunction = 0x000D
    DiagReturnServerMessageCount          DiagnosticSubFunction = 0x000E
    DiagReturnServerNoResponseCount       DiagnosticSubFunction = 0x000F
    DiagReturnServerNAKCount              DiagnosticSubFunction = 0x0010
    DiagReturnServerBusyCount             DiagnosticSubFunction = 0x0011
    DiagReturnBusCharacterOverrunCount    DiagnosticSubFunction = 0x0012
    DiagClearOverrunCounterAndFlag        DiagnosticSubFunction = 0x0014
)
```

`DiagnosticSubFunction` has a `String()` method for logging. Raw `uint16` values can be cast to `DiagnosticSubFunction` for reserved or vendor sub-functions.

`data` may hold at most 250 bytes: with the function code and the sub-function that is the 253 bytes a PDU carries. With more, `Diagnostics` returns a `*ParameterError` (`Method` `"Diagnostics"`, `Param` `"data"`, matching `ErrUnexpectedParameters`) and sends nothing, on every transport. The error also matches, with `errors.Is`, what the transport's framer returned for such a request up to v1.15.3: `ErrInvalidMBAPLength` on `tcp`, `tcp+tls` and `udp`, `ErrProtocolError` on the serial framings (`rtu`, `ascii`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`). A function code that `AllowedFunctionCodes` refuses and a client that is not open are reported first, as for a request that fits. `ClientMetrics` sees `OnRequest` and `OnError` for it; no attempt is made, so `AttemptMetrics` sees nothing and the connection is kept.

```go
type DiagnosticResponse struct {
    SubFunction DiagnosticSubFunction // echoed from request
    Data        []byte                // sub-function-specific response data
}
```

**Example — Return Query Data (loopback):**

```go
dr, err := client.Diagnostics(ctx, 1, modbus.DiagReturnQueryData, []byte{0x12, 0x34})
if err != nil {
    log.Fatal(err)
}
// dr.SubFunction == modbus.DiagReturnQueryData, dr.Data is the echoed request data
```

**Example — Return Diagnostic Register:**

```go
dr, err := client.Diagnostics(ctx, 1, modbus.DiagReturnDiagnosticRegister, []byte{0x00, 0x00})
if err != nil {
    log.Fatal(err)
}
// dr.Data contains 2 bytes (diagnostic register value, big-endian)
```

#### Report Server ID (FC 0x11)

Requests the device-specific server ID, run indicator status, and optional additional data.

```go
func (mc *Client) ReportServerID(ctx context.Context, unitID uint8) (*ReportServerIDResponse, error)
```

```go
type ReportServerIDResponse struct {
    Data               []byte
    RunIndicatorStatus *bool  // a guess from the last byte when Data has 2 bytes or more: true for 0xFF, else false
}

// RunIndicator reads the run indicator of a device whose Server ID is serverIDLen bytes long.
func (rs *ReportServerIDResponse) RunIndicator(serverIDLen int) (on, ok bool)
```

The response is Byte Count, Server ID (device specific), Run Indicator Status and optional Additional Data (V1.1b3 section 6.13). Where the Server ID ends cannot be told from the response, so `Data` (everything after the byte count) is the reliable field. `RunIndicatorStatus` is set when `Data` has at least 2 bytes, true when its last byte is `0xFF` and false otherwise (unchanged from v1.19.0): that is the run indicator of a device without Additional Data, and may be a data byte on one with it. `RunIndicator(serverIDLen)` reads the byte at that offset and reports `ok` false when `Data` is too short or the byte is neither `0x00` nor `0xFF` (since v1.20.0). A response with Byte Count 0, which lacks the mandatory run indicator, is returned with empty `Data`.

**Example:**

```go
rs, err := client.ReportServerID(ctx, 1)
if err != nil {
    log.Fatal(err)
}
// The device's documentation says its Server ID is 1 byte long.
if on, ok := rs.RunIndicator(1); ok {
    fmt.Println("running:", on)
}
```

#### Convenience helpers

```go
// FC08 sub-function 0x0000 — loopback test; the response must echo value.
func (mc *Client) DiagnosticLoopback(ctx context.Context, unitID uint8, value uint16) (uint16, error)

// FC08 sub-function 0x0002 — read the diagnostic register.
func (mc *Client) DiagnosticRegister(ctx context.Context, unitID uint8) (uint16, error)

// FC08 sub-function 0x0004 — force the device into listen-only mode.
// The specification defines no response: a serial device does not answer, and the
// call fails with ErrRequestTimedOut. A gateway may answer; any normal response is
// accepted.
func (mc *Client) DiagnosticForceListenOnlyMode(ctx context.Context, unitID uint8) error

// FC08 sub-function 0x000A — clear all counters and the diagnostic register;
// the response must echo 00 00.
func (mc *Client) DiagnosticClearCounters(ctx context.Context, unitID uint8) error

// FC08 sub-function 0x000B — read the bus message count.
func (mc *Client) BusMessageCount(ctx context.Context, unitID uint8) (uint16, error)

// FC08 counter sub-functions — each returns a single uint16 counter value.
func (mc *Client) DiagnosticBusCommunicationErrorCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticBusExceptionErrorCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticServerMessageCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticServerNoResponseCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticServerNAKCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticServerBusyCount(ctx context.Context, unitID uint8) (uint16, error)
func (mc *Client) DiagnosticBusCharacterOverrunCount(ctx context.Context, unitID uint8) (uint16, error)
```

Every wrapper sends the data field section 6.8.1 gives its sub-function: the loopback its
value, every other one `00 00`. Request PDUs, for example: `08 00 02 00 00`
(`DiagnosticRegister`), `08 00 0B 00 00` (`BusMessageCount`), `08 00 0A 00 00`
(`DiagnosticClearCounters`). Up to v1.19.0 `DiagnosticRegister` and `BusMessageCount` sent
`08 00 02` and `08 00 0B`, without the data field.

All counter wrappers validate that the response contains exactly 2 data bytes and return a
`*ProtocolError` if the payload is malformed. `DiagnosticLoopback`,
`DiagnosticClearCounters` and `DiagnosticClearOverrunCounterAndFlag` check that the response
data is the echo of the request data ("Echo Request Data") and return a `*ProtocolError`
otherwise; up to v1.19.0 the loopback returned whatever value came back, and the two clear
wrappers accepted any two bytes. The generic `Diagnostics` checks none of this, for advanced
and vendor use.

`DiagnosticClearOverrunCounterAndFlag` (0x0014) also expects the echo of `00 00`. No wrapper
is offered for Restart Communications Option (0x0001) or Change ASCII Input Delimiter
(0x0003): use `Diagnostics`, which sends the data you give (`00 00` or `FF 00`; `CHAR 00`).

---

## 3. Server

### 3.1 `ServerConfig`

```go
type ServerConfig struct {
    // URL defines the framing and where to listen. e.g. "tcp://[::]:502",
    // "tcp+tls://[::]:802", "udp://[::]:502", "rtuovertcp://[::]:5020",
    // "rtuoverudp://[::]:5020", "asciiovertcp://[::]:5021", or the serial
    // port an rtu:// or ascii:// server is a slave on: "rtu:///dev/ttyUSB0".
    // See § 3.1.1 for the settings each scheme takes.
    URL string

    // Timeout is the idle session timeout: a connection on which no complete
    // request arrives for this long, while none is being served, is closed.
    // It does not limit how long a handler may run. Each response is written
    // under a separate deadline of the same duration; a response that cannot
    // be written in full by then (a client that does not read) closes the
    // connection. Default: 120 s. On udp and rtuoverudp only the deadline of
    // each answer, on rtu and ascii the frame and inter-character timeout
    // (see § 3.1.1); default 1 s there.
    Timeout time.Duration

    // MaxClients limits concurrent client connections. Default: 10. On
    // tcp+tls a connection whose TLS handshake has not completed counts too,
    // but when every slot is taken a new connection replaces the oldest one
    // still handshaking (preferring a host with more of them); a connection
    // that completed its handshake is never closed to make room. The
    // replaced connection is closed and its handshake's context
    // (tls.ClientHelloInfo.Context) cancelled; while a TLS callback, the
    // signer of TLSServerCert or AllowClient (since v1.27.0) still runs for
    // it, it stays counted, apart from the slots: at most MaxClients such connections at once, beyond
    // which a new connection is refused (RejectMaxClients) instead of
    // replacing one this way (since v1.26.0). Since v1.28.0 a connection in
    // admission is also replaced for its source's share, and a replaced one
    // counts toward that share (see MaxPendingPerHost).
    MaxClients uint

    // AllowClient, when set, is asked about every tcp and tcp+tls connection
    // the server admits, with the client's address. false closes it before
    // anything is read from it (reported as RejectNotAllowed). Since
    // v1.27.0 it runs on the connection's own goroutine, after the
    // connection took its MaxClients slot and MaxClientsPerHost count, which
    // it holds until AllowClient returns: one that blocks holds that slot
    // only, the others are admitted and served, and on tcp+tls a newer
    // connection may replace it as one still handshaking. Since v1.28.0 it
    // is asked about at most the share of each source at once (see
    // MaxPendingPerHost). Since v1.32.0 it runs on a goroutine of its own
    // that the connection waits for at most AllowClientTimeout: past it the
    // connection is closed (RejectNotAllowed, Err matching
    // ErrDecisionTimedOut) and keeps its slot until AllowClient returns.
    // A connection refused for a limit is not asked. It can only refuse, and grants
    // admission to the handshake and ConnectionAuthorizer, not to any
    // request. A panic or runtime.Goexit refuses the connection; a
    // connection closed while it is asked (the server stopped, replaced on
    // tcp+tls) is not served or reported again, whatever it answers. A
    // function serves as one through ClientFilterFunc.
    AllowClient ClientFilter

    // MaxClientsPerHost, when set, limits the tcp and tcp+tls connections
    // one source holds at once, connections still in their TLS handshake or
    // asked about by AllowClient included. A source is an IPv4 address (an
    // IPv4-mapped IPv6 address counts as it) or, since v1.28.0, an IPv6 /64
    // (up to v1.27.0, every IPv6 address); the port is ignored. A connection
    // beyond it is closed as soon as accepted (RejectPerHostLimit); it takes
    // no MaxClients slot and evicts nothing. Default: 0, no limit. Clients
    // behind one NAT or proxy, or in one IPv6 /64, share a source. Since
    // v1.21.0.
    MaxClientsPerHost uint

    // MaxPendingPerHost is the share of one source in admission: how many
    // of its connections run their admission at once (AllowClient, the TLS
    // handshake with GetCertificate, VerifyConnection and the signer), the
    // ones replaced while such a callback still runs counted until it
    // returns. Its further connections wait for their turn in their slot
    // without running application code (TLSHandshakeTimeout runs from
    // their turn). Admitted connections, and plain tcp ones without
    // AllowClient, do not count.
    //
    // While a slot is free every connection is admitted, so a burst from
    // one source on a server with room passes whole. With every slot
    // taken, a connection from a source below its share replaces the
    // newest waiting connection of the source that holds the most above
    // its share (RejectAdmissionEvicted on tcp, RejectTLSHandshakeEvicted
    // on tcp+tls); one from a source at its share is refused
    // (RejectPerHostLimit). When no source is above its share, tcp+tls
    // replaces the oldest handshake as before and tcp refuses
    // (RejectMaxClients).
    //
    // One source cannot keep a source below its share from being admitted,
    // nor keep more than its share against contention: denying admission
    // takes MaxClients/share sources at their share (at least eight by
    // default; MaxClients below 8). Admission code runs on at most
    // MaxClients connections in their slots and MaxClients replaced ones,
    // at most a share of them per source.
    //
    // Default: 0, max(1, MaxClients/8). UnlimitedPendingPerHost gives no
    // source a share, as up to v1.27.0. Since v1.28.0.
    MaxPendingPerHost uint

    // FirstRequestTimeout, when set, replaces Timeout as the idle timeout
    // until the first complete request has been read (from the end of the
    // TLS handshake on tcp+tls). A connection that sends nothing is closed
    // after it (CloseFirstRequestTimeout). Default: 0, Timeout applies;
    // negative is a configuration error. Since v1.21.0.
    FirstRequestTimeout time.Duration

    // FrameTimeout, when set, bounds the time from a request's first byte to
    // its last; a request still incomplete then closes the connection
    // (CloseFrameTimeout). It applies to every request, also while earlier
    // ones are served, alongside the idle timeout (the earlier wins).
    // Default: 0, off; negative is a configuration error. Since v1.21.0.
    FrameTimeout time.Duration

    // Authorizer, when set, is asked about every request before a handler
    // method serves it, and can refuse it (§ 3.6). Nil (default) serves
    // every request. A function serves as one through RequestAuthorizerFunc.
    // Since v1.21.0.
    Authorizer RequestAuthorizer

    // ConnectionAuthorizer, when set, is asked about every tcp+tls connection
    // once its TLS handshake completed and the client's certificate was
    // verified, before any request is read, and can refuse it
    // (RejectNotAuthorized; § 3.7). Nil (default) serves every verified
    // client. Set on a tcp server it is a configuration error. A function
    // serves as one through ConnectionAuthorizerFunc. Since v1.23.0.
    ConnectionAuthorizer ConnectionAuthorizer

    // TLSServerCert is the server certificate and private key (tcp+tls only). Required.
    TLSServerCert *tls.Certificate

    // TLSClientCAs contains CAs (or leaf certs) used to verify client certificates
    // (tcp+tls only). Required.
    TLSClientCAs *x509.CertPool

    // ConfigureTLS, when set, is asked once by NewServer to add to the
    // tls.Config every tcp+tls connection uses (suites, curves,
    // GetCertificate, VerifyPeerCertificate, VerifyConnection). A result
    // without RequireAndVerifyClientCert and ClientCAs, below TLS 1.2,
    // without a certificate, or with GetConfigForClient is a configuration
    // error; so is setting it on tcp. Must not be changed after NewServer.
    // A function serves as one through TLSConfigurerFunc. Since v1.24.0.
    ConfigureTLS TLSConfigurer

    // TLSHandshakeTimeout is the maximum time for the TLS handshake, from
    // accept. Default: 10 s. Above MaxTimeout (10 min) is a configuration
    // error (since v1.33.0). A handshake the application's code keeps running
    // past it is counted in TLSHandshakesPastDeadline.
    TLSHandshakeTimeout time.Duration

    // StopTimeout bounds Stop and Shutdown: the drain of a stop waits at most
    // this long for the callbacks still running and the closes of the
    // connections, then abandons what is left (AbandonedCallbacks). Default:
    // 10 s; negative, or above MaxStopTimeout (10 min, since v1.32.0), is a
    // configuration error. Since v1.31.0.
    StopTimeout time.Duration

    // AllowClientTimeout, AuthorizerTimeout, ConnectionAuthorizerTimeout
    // bound each call of the server's decision hooks: past it the hook is
    // abandoned and fails closed (the connection or the request is refused,
    // with an error matching ErrDecisionTimedOut), and the connection keeps
    // its slot until the call returns (Server.DecisionStats). 0 means
    // DefaultDecisionTimeout (5 s); above MaxDecisionTimeout (1 min) or
    // negative is a configuration error. Since v1.32.0.
    AllowClientTimeout          time.Duration
    AuthorizerTimeout           time.Duration
    ConnectionAuthorizerTimeout time.Duration

    // Logger is the sink for log output. If nil (default), logging is disabled (no-op logger).
    Logger Logger

    // Metrics receives callbacks for every request handled by the server.
    // Nil (default) disables collection.
    Metrics ServerMetrics

    // PDUTap receives the raw request and response PDUs of every request the
    // server dispatches, with the client's address and role. Nil (default)
    // disables it; nothing is copied then. See § 6 "ServerPDUTap".
    PDUTap ServerPDUTap

    // The serial line of an rtu:// or ascii:// server (see below).
    Speed, DataBits, StopBits uint
    Parity                    Parity
    SerialFlowControl         serial.FlowControl
    SerialRS485               serial.RS485Config
    SerialVerifySettings      bool

    // UnitIDs are the slave addresses of a server on a serial framing: a
    // frame for another unit is dropped. Required on ascii, refused on tcp,
    // tcp+tls and udp (since v1.35.0; see below and § 3.1.1).
    UnitIDs UnitIDSet
}

type ClientFilter interface {
    AllowClient(remote net.Addr) bool
}

// ClientFilterFunc adapts a function: ClientFilterFunc(func(remote net.Addr) bool { ... }).
type ClientFilterFunc func(remote net.Addr) bool
```

`AllowClient` is an interface rather than a function so that `ServerConfig`
stays comparable with `==`, as it was up to v1.17.0. A `ServerConfig` holding a
`ClientFilterFunc` compiles in a comparison but panics when compared, as two
functions would.

None of `MaxClientsPerHost`, `FirstRequestTimeout`, `FrameTimeout`,
`Authorizer` and `ConnectionAuthorizer` has a default: left at zero, the server behaves exactly as before
they existed. `MaxPendingPerHost` (since v1.28.0) has one, max(1, MaxClients/8);
`UnlimitedPendingPerHost` turns it off. The library picks no thresholds; [SECURITY.md](SECURITY.md)
discusses how to choose them.

```go
// As ServerConfig.MaxPendingPerHost: no source has a share (since v1.28.0).
const UnlimitedPendingPerHost = ^uint(0)
```

**An `rtu://` server** is one slave on a serial line. `Speed` (default 19200),
`DataBits` (default 8), `Parity` (default none, the zero value of `Parity`),
`StopBits` (default 2 without parity and 1 with it, MODBUS over Serial Line
V1.02 section 2.5.1, since v1.35.0; up to v1.34.x the port's default, 1),
`SerialFlowControl`, `SerialRS485` and `SerialVerifySettings` set its port as
the client's fields of the same names do; `Timeout` (default 1 s) bounds how
long the rest of a frame may take once its first byte arrived. The server reads
each request by the length its frame says (a function this library does not
serve ends at the line's silence, t3.5), drops a frame whose CRC does not match
with what follows it until the line is silent, serves each request in turn and
writes its answer, except to a broadcast (unit id 0), whose writes it serves
without answering. `UnitIDs` (since v1.35.0) are the slave addresses it is: a
frame for any other unit is dropped before it is served, as only the addressed
slave answers (section 2.2). Without `UnitIDs` every unit id reaches the
handler, as up to v1.34.x: that does not conform on a line shared with other
slaves, where the server would answer their requests (a function the handler
lacks with Illegal Function, a malformed one with Illegal Data Value) unless
the handler returns `ErrNoResponse` for them and the request is well-formed.
Set `UnitIDs` there. `MaxClients`, the per-host limits, `AllowClient` and the
TLS settings do not apply to it; `ConnectionAuthorizer` and `ConfigureTLS` are
configuration errors. A Diagnostics request (FC08) of a sub-function the
specification defines has two bytes of data, except Return Query Data
(sub-function 00 00), whose data of any N x 2 bytes ends at the line's silence
(Modbus Application Protocol V1.1b3 section 6.8.1); so does a reserved or
vendor sub-function, whose data reaches the handler (since v1.35.0; up to
v1.34.x it was read as 8 bytes). What the port received before `Start` is
discarded in `Start`: a request the master sends once `Start` returned is
served. A callback that calls `runtime.Goexit` leaves its request unanswered
and is reported to `ServerMetrics.OnError` as `ErrCallbackExited`; the server
goes on serving the line from the next request. Since v1.35.0 it calls `PDUTap`
(a broadcast with a nil `Response`), reports a per-`Start` `ConnectionID` (0 up
to v1.34.x), counts dropped frames in `FramesDropped`, and a `Stop` or
`Shutdown` called from one of its callbacks returns at once (up to v1.34.x it
waited `StopTimeout`). See [docs/upgrading.md](docs/upgrading.md).

```go
type UnitIDSet struct{ /* unexported */ }                // since v1.35.0
func NewUnitIDSet(ids ...uint8) (UnitIDSet, error)
func MustUnitIDSet(ids ...uint8) UnitIDSet
func (s UnitIDSet) Contains(id uint8) bool
func (s UnitIDSet) IsEmpty() bool
func (s UnitIDSet) IDs() []uint8
```

`ServerConfig.UnitIDs` is a `UnitIDSet`, a value comparable with `==` so that
`ServerConfig` stays comparable. `NewUnitIDSet` takes slave addresses 1 to 247
(0 is the broadcast address, 248 to 255 are reserved; section 2.2), each once,
and refuses anything else with a `*ConfigurationError` for `UnitIDs`.

```go
conf := modbus.ServerConfig{URL: "ascii:///dev/ttyUSB0", UnitIDs: modbus.MustUnitIDSet(17)}
```

#### 3.1.1 Server transports

Every scheme serves the same `RequestHandler`, `Authorizer`, `Metrics` (its
extensions included), `PDUTap` and `Logger`; the request identity
(`ConnectionID`, `RequestSeq`), the callback guards (a panic answers Server
Device Failure, `runtime.Goexit` leaves the request unanswered and is reported
as `ErrCallbackExited`) and `Stop`/`Shutdown`/`StopTimeout` behave alike. What
differs is the framing, the settings each takes, which units and frames are
answered.

| Scheme | Framing | Connection settings¹ | TLS settings² | Serial settings³ | `UnitIDs` | Broadcast (unit 0) | Frame it cannot use |
|---|---|---|---|---|---|---|---|
| `tcp`, `tcp+tls` | MBAP on each accepted connection | apply | `tcp+tls` only; on `tcp` the hooks are refused, the rest ignored | ignored | refused | served and answered | connection closed (`CloseMalformedFrame`) |
| `udp` | one MBAP request per datagram | refused | refused | refused | refused | served and answered | dropped and counted |
| `rtuovertcp` | RTU frame (CRC) on each accepted connection | apply | refused | refused | optional; empty: every unit | served, not answered | connection closed (`CloseMalformedFrame`) |
| `asciiovertcp` | ASCII frame (LRC) on each accepted connection | apply | refused | refused | optional; empty: every unit | served, not answered | dropped and counted, connection kept |
| `rtuoverudp` | one RTU frame per datagram | refused | refused | refused | optional; empty: every unit | served, not answered | dropped and counted |
| `rtu` | RTU on a serial line | ignored | the hooks refused, the rest ignored | apply | optional; empty: every unit (v1.34.x) | served, not answered | dropped and counted |
| `ascii` | ASCII on a serial line | refused | refused | apply | required | served, not answered | dropped and counted |

¹ `MaxClients`, `MaxClientsPerHost`, `MaxPendingPerHost`, `AllowClient`,
`AllowClientTimeout`, `FirstRequestTimeout`, `FrameTimeout`. ² `TLSServerCert`,
`TLSClientCAs`, `TLSHandshakeTimeout`, `ConnectionAuthorizerTimeout`, and the
hooks `ConnectionAuthorizer` and `ConfigureTLS`. ³ `Speed`, `DataBits`,
`Parity`, `StopBits`, `SerialFlowControl`, `SerialRS485`,
`SerialVerifySettings`. "Refused" means `NewServer` returns a
`*ConfigurationError` naming the field. The schemes new in v1.35.0 refuse every
field that does not apply to them; `tcp` and `rtu` ignore them, as they did,
so that their v1.34 configurations keep working.

A broadcast is not answered on a serial line because the line defines it so
(MODBUS over Serial Line V1.02 section 2.1); its writes are still served.
`rtuovertcp`, `asciiovertcp` and `rtuoverudp` stay silent to it too: that is
this library's choice, as gateways carrying serial frames do. `udp` and `tcp`
give unit id 0 no such meaning. A frame whose CRC or LRC does not match is not
answered, as a device that detects a communication error does not answer
(Modbus Application Protocol V1.1b3 section 7). A frame for a unit outside a
non-empty `UnitIDs` is dropped before it is served: the handler,
`ServerMetrics`, `Authorizer` and `PDUTap` see nothing of it, and it is counted
in `FramesDropped`.

On every framing but `tcp` and `tcp+tls` the end of a frame is known (its CRC
or LRC, its datagram, the line's silence): a PDU whose length disagrees with
its function code inside a well-formed frame is answered with Illegal Data
Value and the next frame is served. On `tcp` and `tcp+tls`, where the MBAP
length is then out of step, the connection is closed after the answer. A
handler that returns `ErrProtocolError` closes a connection on every scheme
that has one.

No specification defines MBAP over UDP or RTU or ASCII frames over TCP or UDP;
these servers read exactly what this library's client of the same scheme
writes:

- **`udp`, `rtuoverudp`**: one request per datagram, answered to the datagram's
  source. A datagram larger than the largest request (260 bytes MBAP, 256 RTU),
  shorter than a header, whose MBAP length is not the rest of the datagram,
  whose protocol ID is not 0 or whose CRC does not match is dropped, counted in
  `FramesDropped` and logged, never answered (also a datagram the system fails
  to read because it is larger than the buffer, as Windows does). One goroutine
  reads the socket and runs no application code; 16 workers serve the
  requests, with at most 16 more waiting: a request beyond them is dropped and
  counted. `Timeout` (default 1 s) is the deadline of each answer. `Addr`
  returns the socket's address. The server has no connections: every request
  of a `Start` shares one `ConnectionID`, `ClientAddr` is the datagram's
  source, and `ConnectionMetrics`, `ConnectionLifecycleMetrics`,
  `ConnectionCloseMetrics` and `CloseConnection` see nothing of it.
- **`rtuovertcp`**: a request ends where the length its function code and byte
  count give says. A request whose length its frame does not give (Return
  Query Data, FC08 sub-function 00 00, whose data is any N x 2 bytes, Modbus
  Application Protocol V1.1b3 section 6.8.1; a reserved or vendor FC08
  sub-function; a function code the server does not frame) ends at the first
  length, up to 256 bytes, at which the CRC matches: data whose own last two
  bytes happen to be its CRC (a chance of 1 in 65536 for each length tried)
  ends the request early. The server never reads past a well-formed frame, so
  pipelined requests are each answered in order. A frame whose CRC does not
  match, or that reaches 256 bytes without one, closes the connection: a TCP
  stream has no silence to find the next frame by. It is reported as
  `CloseMalformedFrame` and to `ProtocolViolationMetrics`. A tunnel therefore
  carries no other slave's answers: read as a request, one fails its CRC.
- **`asciiovertcp`**, **`ascii`**: a frame starts at `:` (a second `:` restarts
  it) and ends at CR LF (MODBUS over Serial Line V1.02 section 2.5.2.1); bytes
  outside a frame are skipped. A frame whose LRC does not match, that is
  malformed or longer than 513 characters is dropped and counted, and the next
  frame is read. On `ascii`, `Timeout` (default 1 s) is the inter-character
  timeout: a frame with a longer gap is dropped. On `asciiovertcp`
  `FrameTimeout` runs from each `:`, so bytes outside a frame and frames
  dropped before it do not count toward it. `ascii` takes the serial settings
  of `rtu` with the client's defaults: `DataBits` 7, `StopBits` 2 without
  parity and 1 with it (section 2.5.2). The end of frame is always LF: a
  Diagnostics Change ASCII Input Delimiter request (FC08 sub-function 00 03)
  reaches the handler, but the server does not change its delimiter; a handler
  should answer it with `ErrIllegalFunction`.
- **`rtuovertcp`, `asciiovertcp`** take the defaults and the connection
  settings of `tcp` (`Timeout` 120 s, `MaxClients` 10).

**UDP and spoofing.** The source address of a datagram is not authenticated:
a `udp` or `rtuoverudp` server admits no source and keeps no per-source state,
because a spoofed source would take another's share. An answer goes to
whatever source the datagram names, and can be much larger than its request:
up to about 32 times on `udp` (Report Server ID, FC17: a request of 8 bytes,
an answer of up to 260) and about 64 times on `rtuoverudp` (FC17: 4 bytes, up
to 256), depending on the function codes the handler serves and what it
answers. A reachable UDP server can therefore be used to amplify traffic
towards a third party. Choosing the scheme is the explicit choice of an
unauthenticated transport, as `tcp://` is. Serve it on a trusted network only,
behind a firewall that drops datagrams from elsewhere. An `Authorizer`
decision on `ClientAddr` authenticates nothing on UDP: it can refuse sources,
never grant them, since a datagram that forges an allowed source has its
writes executed without the forger seeing the answer. See
[SECURITY.md](SECURITY.md).

### 3.2 Lifecycle

```go
func NewServer(conf *ServerConfig, handler RequestHandler) (*Server, error)
func ValidateServerConfig(conf *ServerConfig, handler RequestHandler) error

func (ms *Server) Start() error
func (ms *Server) Shutdown(ctx context.Context) error
func (ms *Server) Stop() error
func (ms *Server) Addr() net.Addr
```

```go
func (ms *Server) CloseConnection(id ConnectionID) bool            // since v1.24.0
func (ms *Server) MetricsExtensions() ServerMetricsExtensions      // since v1.24.0
func (ms *Server) AbandonedCallbacks() int                         // since v1.29.0
func (ms *Server) EventsDropped() uint64                            // since v1.30.0
func (ms *Server) SecurityEventsDropped() uint64                    // since v1.34.0
func (ms *Server) AbandonedCallbacksTotal() uint64                  // since v1.32.0
func (ms *Server) DecisionStats() ServerDecisionStats               // since v1.32.0
func (ms *Server) TLSHandshakesPastDeadline() int                   // since v1.33.0
func (ms *Server) TLSHandshakesPastDeadlineTotal() uint64           // since v1.33.0
func (ms *Server) AbandonedCloses() uint64                          // since v1.33.0
func (ms *Server) FramesDropped() uint64                            // since v1.35.0
```

`NewServer` validates the configuration and handler (handler must be non-nil).
It copies the configuration: a field changed after it returns has no effect,
and the optional extensions of `Metrics` are found there, once
(`MetricsExtensions` says which; see
[OBSERVABILITY.md](OBSERVABILITY.md#metrics)).
`ValidateServerConfig` runs the same validation without creating a server.
`Start` binds the listener and begins accepting connections. `Shutdown(ctx)` stops
accepting, cancels per-connection contexts, closes sockets, and blocks until the
accept loop and all handler goroutines exit or `ctx` expires (returning
`ctx.Err()`). When `ctx` expires first, what is left running is the
application's callbacks that ignored the stop, each on its own goroutine, and
nothing of the library beside them; `AbandonedCallbacks` counts them (one per
connection, one for the delivery of the accept loop's reports and, since
v1.34.0, one for its log entries) until they
return, also after the server was started again (since v1.29.0), and
`AbandonedCallbacksTotal` counts every one ever abandoned (since v1.32.0).
`EventsDropped` counts the log entries and reports the server dropped because
their goroutine was still in a callback: of the accept loop beyond 64 waiting,
of a connection's reader beyond 256 (since v1.30.0). Since v1.34.0 the
accept loop's reports and its log entries wait apart, 64 each, and
`SecurityEventsDropped` counts the reports dropped (refusals of the accept
loop, failed accepts), which `EventsDropped` includes
([OBSERVABILITY.md](OBSERVABILITY.md#security-event-capacity-since-v1340)).
`FramesDropped` (since v1.35.0) counts the frames the server dropped without
answering and without closing a connection: on `rtu`, `ascii` and
`asciiovertcp` a frame whose CRC or LRC does not match or that is malformed,
too long or cut short; on `udp` and `rtuoverudp` a datagram that is not one
well-formed request and a request beyond the bounded queue; and with `UnitIDs`
a frame for another unit (§ 3.1.1). Frames for other units are not logged: on
a shared line they are ordinary traffic.
`TLSHandshakesPastDeadline` counts the TLS handshakes still running more than
`TLSHandshakeTimeout` plus 100 ms after they began, which only the
application's code (a verification callback of `ConfigureTLS`, the key of
`TLSServerCert`) can keep running once the server has closed their socket;
such a handshake authorizes nothing and keeps its connection's slot until it
returns. `TLSHandshakesPastDeadlineTotal` counts every one (since v1.33.0).
`AbandonedCloses` counts the closes of client connections a `Shutdown` gave up
on when its context ended (since v1.33.0). `Stop()` is equivalent to `Shutdown(context.Background())`.
Whatever its context, `Shutdown` waits at most `ServerConfig.StopTimeout`
(default 10 s): the drain then ends, what still runs is abandoned and counted
in `AbandonedCallbacks` as above, and the call returns an error matching
`context.DeadlineExceeded` (since v1.31.0; up to v1.30.0 `Stop` blocked
without a bound for a callback that ignored the stop). Since v1.26.0 the client sockets are closed outside the
server's lock and concurrently: a `tcp+tls` connection sends `close_notify`
first, which a peer that does not read holds for up to the 5 s write deadline
of `crypto/tls`, and several such peers cost one such wait, not one each. When
`ctx` ends first, `Shutdown` closes the sockets under the TLS connections whose
`close_notify` has not been sent and returns `ctx.Err()`; such a peer sees the
connection end without `close_notify`. Up to v1.25.0 the sockets were closed one
after another under the lock, so `Shutdown` could return up to 5 s per such
peer after its context, and new connections and `CloseConnection` waited
meanwhile. A stopped server can be started again with `Start`. Since
v1.24.0 a request a client sent ahead, which the server read but had not
dispatched when it stopped, is not dispatched after the stop, and a decision
of `Authorizer` or `ConnectionAuthorizer` that allows after the stop refuses
(`ErrDecisionEnded`).

`CloseConnection(id)` closes one connection, served or still in its handshake
or `ConnectionAuthorizer`, by the `ConnectionID` of its reports, and reports
whether there was one (since v1.24.0). Its context is cancelled and its socket
closed at once; the request in progress is not answered and no further request
of it is dispatched; a pending decision refuses. A served connection is
reported closed with `CloseByApplication` and `ErrConnectionClosed`. It is how
an application ends what `ConnectionAuthorizer` granted (§ 3.7), and may be
called from any goroutine, the server's callbacks included.
`Addr` is the address the server listens on, with the port the system chose
when the URL names port 0: nil before the first `Start`, and after a stop the
address it last listened on.

**Only the first `Shutdown` or `Stop` waits.** A call made while that one is still
waiting, or after it returned because its context ended, finds the server stopped
and returns nil at once, although handler goroutines of that cycle may still be
running. Nothing else waits for them: after a `Shutdown` that returned
`ctx.Err()`, a `Stop` does not block.

**From a callback.** A `RequestHandler` method, a `ServerMetrics` or
`ConnectionMetrics` method and the `Logger` may call `Stop` or `Shutdown`. The call
stops the server as from any other goroutine (stops accepting, cancels every
connection's context, closes the listener and the client sockets). Since
v1.32.0 the server recognises that it is called from a callback of the library
by the frames on the caller's stack (package-internal entry points, no
goroutine identity), not which callback: it waits until at most one share of
the server's goroutines runs (the caller's, when the callback is this
server's), within `StopTimeout`, then leaves that one running, counted in
`AbandonedCallbacks` until it returns and in `AbandonedCallbacksTotal`. Called
from a callback of another server or client, it therefore does not wait for
the last share of this server either, and counts it. A call it cannot
recognise (a goroutine the callback started and waits for) waits up to
`StopTimeout` and counts what is left, as any `Stop`. Up to v1.31.0 the server
recognised the caller's goroutine by its goroutine ID and waited for
every goroutine of the server except the ones of the connection it was called on
(for a log entry of the accept loop, since v1.26.0, and for the report of a
refusal of the accept loop or a failed `Accept`, since v1.27.0: the goroutine
that delivers those events). Up to v1.15.3 a `Stop` called there never returned.

| Called from a callback | Outcome |
|---|---|
| `Stop()` | returns nil once every other goroutine of the server has ended: the handlers running for other connections are waited for, at most `ServerConfig.StopTimeout` (since v1.31.0), after which it returns an error matching `context.DeadlineExceeded` and they are counted in `AbandonedCallbacks` (since v1.32.0, the calling callback too while it runs) |
| `Shutdown(ctx)`, `ctx` not done | the same; it returns `ctx.Err()` if `ctx` ends first |
| `Shutdown(ctx)` with the `ctx` the handler received | returns `context.Canceled` at once after the listener and the connections are closed (the shutdown cancels that context, and a `ctx` that is done is not waited on) |
| `go srv.Stop()` | waits for every goroutine, so it completes once the handler that started it has returned |

When the call returns, the listener and the client sockets are closed and every
other goroutine of the server has ended. The caller's connection is still served
on the caller's goroutine until the request in progress is complete: that request
is not answered (its connection is closed), its handler is still called, with its
context cancelled, when the call came from `OnRequest` or `OnAuthorizationDecision`
(not when `Authorizer` is still to decide: a decision after the stop refuses), and
its outcome is reported to `ServerMetrics` as usual. Then no further request of the connection is
dispatched and its goroutines end; they may still write log entries.

**Accept errors.** When `Accept` fails for a reason other than the listener being
closed (no file descriptors left, for example), the server logs a warning and
waits before it tries again: 5 ms after the first failure, twice as long after
each one that follows, up to 1 s; a connection that is accepted starts the
sequence over. `Shutdown` and `Stop` end the wait.

**Responses that do not fit.** If a handler returns more data than one Modbus
frame can carry (for example an FC43 object longer than 244 bytes, or an FC0C
event log of several hundred events), the server logs an error and answers with a
`ServerDeviceFailure` exception instead of sending an invalid frame.

**Supported function codes:** The server handles FC01 (Read Coils), FC02 (Read
Discrete Inputs), FC03 (Read Holding Registers), FC04 (Read Input Registers),
FC05 (Write Single Coil), FC06 (Write Single Register), FC15 (Write Multiple
Coils), FC16 (Write Multiple Registers), FC22 (Mask Write Register), FC23
(Read/Write Multiple Registers), FC07 (Read Exception Status), FC11 (Get Comm
Event Counter), FC12 (Get Comm Event Log) and FC43/14 (Read Device
Identification). The function codes beyond the first eight are served when the
handler implements the corresponding optional interface; otherwise, and for any
other function code, the client receives an `Illegal Function` exception.

**Callbacks that do not return normally:** a handler method that panics is
stopped there; the client receives a `ServerDeviceFailure` exception
response, the server logs it at error level with its stack, and the connection
goes on with the next request. A callback that calls `runtime.Goexit` ends its
goroutine: the server closes the connection (`CloseCallbackExited`), gives its
slot back and reports what ended with `ErrCallbackExited` (since v1.24.0). The same holds for the other code of the
application the server runs; see
[OBSERVABILITY.md](OBSERVABILITY.md#callbacks-that-do-not-return-normally).

```go
server, err := modbus.NewServer(&modbus.ServerConfig{
    URL:        "tcp://[::]:502",
    MaxClients: 20,
}, &myHandler{})

if err != nil {
    log.Fatal(err)
}
if err := server.Start(); err != nil {
    log.Fatal(err)
}

// bounded graceful shutdown on SIGINT
<-sigCh
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := server.Shutdown(ctx); err != nil {
    log.Printf("shutdown: %v", err)
}
```

### 3.3 `RequestHandler` interface

Implement this interface and pass it to `NewServer`. Each connected client is
served in its own goroutine, so handler methods may be called concurrently from
different client goroutines. Implementations must be safe for concurrent use
(e.g. use `sync.Mutex` or other synchronization when accessing shared state).

A handler method that does not return normally is stopped there and logged with
its stack; the client receives a `ServerDeviceFailure` exception response. A nil
response pointer from `HandleCommEventCounter`, `HandleCommEventLog` or
`HandleDeviceIdentification` is answered with `ServerDeviceFailure` as well.

An error returned by a handler method is sent to the client as the matching
Modbus exception (`ErrIllegalDataAddress` → exception 2, and so on;
`ServerDeviceFailure` when there is none). The one exception is
`ErrNoResponse`: the server then sends **nothing** and keeps the connection, so
the client runs into its timeout. Use it for a device that must stay silent,
such as the units behind a gateway that received a broadcast (unit id 0) or a
device simulated as unresponsive. Requests the client sent after the unanswered
one are served as usual, and `ServerMetrics.OnError` is called with
`ErrNoResponse`. This applies to every handler interface, including the
optional ones.

```go
func (h *handler) HandleHoldingRegisters(ctx context.Context, req *modbus.HoldingRegistersRequest) ([]uint16, error) {
    if req.UnitID == 0 { // broadcast: apply the write, answer nothing
        h.writeAll(req)
        return nil, modbus.ErrNoResponse
    }
    // ...
}
```

The `ctx` passed to a handler is cancelled when the server stops, when the
application closes the connection (`Server.CloseConnection`) and when the
client disconnects, including while the handler is running: the server keeps
reading the connection during a handler call. (A client that only shuts down
its sending side cannot be told apart from one that left, and has the same
effect.) Requests a client pipelined before disconnecting are still dispatched,
in order.

**Why the context ended** (since v1.25.0). `context.Cause(ctx)` names the event
that cancelled the context first; `ctx.Err()` stays `context.Canceled`. The
same holds for the context of `ServerConfig.Authorizer` and
`ServerConfig.ConnectionAuthorizer`, which is the connection's.

| Event | `context.Cause(ctx)` | `modbus.DecisionEnded(ctx)` |
|---|---|---|
| `Stop` or `Shutdown` | `ErrServerStopped` | `ErrServerStopped` |
| `Server.CloseConnection` | `ErrConnectionClosed` | `ErrConnectionClosed` |
| The client disconnected, a read or write failed or timed out, a malformed request or `ErrProtocolError` closed the connection, a callback called `runtime.Goexit` | matches `ErrConnectionEnded`, and wraps the error that ended the connection where there is one (`io.EOF` for a client that closed, `ErrCallbackExited`) | nil, until the server stops or the connection is closed |

The first two are the events that end a decision of the server's own decision
points (`ErrDecisionEnded`); a client that leaves does not end one. The cause
keeps the first event: when the client left and the server then stopped, it is
still `ErrConnectionEnded`. `DecisionEnded(ctx)` reports the server's state when
it is called, from the context the server passed (or one derived from it), and
does not allocate; it is nil for any other context. A handler that decides
something itself, whether to store a write say, asks it after its decision and
refuses when it is not nil, as the server's own decision points do:

```go
ok, err := h.approve(ctx, req) // may block
if err == nil && modbus.DecisionEnded(ctx) != nil {
    return nil, modbus.ErrServerDeviceFailure // decided too late: the server stopped or closed the connection
}
```

**Request identity** (since v1.25.0). Every request struct carries
`ConnectionID` and `RequestSeq`: the connection the request arrived on and its
position among the requests read from it, the same identifiers the server's
reports give the request (`AuthorizationRequest`, `AuthorizationDecisionEvent`,
`ServerPDUExchange`, `ProtocolViolation`; `ConnectionID` also in
`ServerConnectionEvent`). A handler that records something of its own about a
request, an application-level fact or an audit record, puts them in it, so that
it joins the server's reports of the same request by key. Only the pair
identifies a request in the process; neither is a metric label (see
[Connection identity](#connection-identity-and-lifecycle-since-v1220)). They
cost nothing when unused.

**Slices.** The slices in a request (`Args`, `WriteValues`, `Data`, `Requests`,
`Records`) are the handler's to keep or change. A slice, or a response struct, a
handler returns is read by the server after the handler has returned, while the
response is encoded, and not kept after that: return a copy of shared state, not
a view of it (`h.regs[a:b]`) that another connection's write may be changing. See
[§ 13](#13-ownership-of-slices).

**Stopping the server.** A handler method may call `Stop` or `Shutdown`: the call
returns once the server's other goroutines have ended; see
[§ 3.2](#32-lifecycle) for what each call does from a handler.

**The handler's error.** The server reads the error a handler returns with
`errors.Is` to choose the answer, which calls its `Is` and `Unwrap` methods. One
that does not return normally is logged with its stack and answered with
`ServerDeviceFailure`.

```go
type RequestHandler interface {
    HandleCoils(ctx context.Context, req *CoilsRequest) ([]bool, error)
    HandleDiscreteInputs(ctx context.Context, req *DiscreteInputsRequest) ([]bool, error)
    HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) ([]uint16, error)
    HandleInputRegisters(ctx context.Context, req *InputRegistersRequest) ([]uint16, error)
}
```

**Return values:**
- Return `nil` error and the requested data slice to send a positive response.
- Return a Modbus sentinel error (e.g. `modbus.ErrIllegalDataAddress`) to send a
  specific exception response to the client.
- Return any other non-nil error to send an exception response with code
  `ServerDeviceFailure`.
- For **write** requests (`IsWrite == true`), the returned data slice is ignored;
  only the error value is used.

```go
type myHandler struct {
    coils [65536]bool
    regs  [65536]uint16
}

func (h *myHandler) HandleCoils(ctx context.Context, req *modbus.CoilsRequest) ([]bool, error) {
    if req.IsWrite {
        for i, v := range req.Args {
            h.coils[req.Addr+uint16(i)] = v
        }
        return nil, nil
    }
    out := make([]bool, req.Quantity)
    for i := range out {
        out[i] = h.coils[req.Addr+uint16(i)]
    }
    return out, nil
}

func (h *myHandler) HandleDiscreteInputs(ctx context.Context, req *modbus.DiscreteInputsRequest) ([]bool, error) {
    out := make([]bool, req.Quantity)
    for i := range out {
        out[i] = h.coils[req.Addr+uint16(i)]
    }
    return out, nil
}

func (h *myHandler) HandleHoldingRegisters(ctx context.Context, req *modbus.HoldingRegistersRequest) ([]uint16, error) {
    if req.IsWrite {
        for i, v := range req.Args {
            h.regs[req.Addr+uint16(i)] = v
        }
        return nil, nil
    }
    out := make([]uint16, req.Quantity)
    for i := range out {
        out[i] = h.regs[req.Addr+uint16(i)]
    }
    return out, nil
}

func (h *myHandler) HandleInputRegisters(ctx context.Context, req *modbus.InputRegistersRequest) ([]uint16, error) {
    return h.HandleHoldingRegisters(ctx, &modbus.HoldingRegistersRequest{
        ClientAddr: req.ClientAddr,
        UnitID:     req.UnitID,
        Addr:       req.Addr,
        Quantity:   req.Quantity,
    })
}
```

### 3.4 Request types

```go
type CoilsRequest struct {
    ClientAddr   string       // source IP address of the client
    ClientRole   string       // role from the client TLS certificate (tcp+tls only)
    UnitID       uint8        // target unit / slave ID
    FunctionCode FunctionCode // FC01, FC05, or FC15
    Addr         uint16       // first coil address
    Quantity     uint16       // number of consecutive coils
    IsWrite      bool         // true for FC05/FC15 (writes)
    Args         []bool       // coil values for write requests (nil for reads)
    ConnectionID ConnectionID // the connection the request arrived on (since v1.25.0)
    RequestSeq   uint64       // its position among the requests read from it (since v1.25.0)
}

type DiscreteInputsRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC02
    Addr         uint16
    Quantity     uint16
    ConnectionID ConnectionID // the connection the request arrived on (since v1.25.0)
    RequestSeq   uint64       // its position among the requests read from it (since v1.25.0)
}

type HoldingRegistersRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC03, FC06, or FC16
    Addr         uint16
    Quantity     uint16
    IsWrite      bool         // true for FC06/FC16 (writes)
    Args         []uint16     // register values for write requests (nil for reads)
    ConnectionID ConnectionID // the connection the request arrived on (since v1.25.0)
    RequestSeq   uint64       // its position among the requests read from it (since v1.25.0)
}

type InputRegistersRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC04
    Addr         uint16
    Quantity     uint16
    ConnectionID ConnectionID // the connection the request arrived on (since v1.25.0)
    RequestSeq   uint64       // its position among the requests read from it (since v1.25.0)
}
```

### 3.5 Optional handler interfaces

Every function code beyond the four data-model handlers uses an optional handler
interface: FC07 (Read Exception Status), FC08 (Diagnostics), FC0B (Get Comm Event
Counter), FC0C (Get Comm Event Log), FC17 (0x11, Report Server ID), FC20/FC21 (0x14/0x15,
Read/Write File Record), FC22 (0x16, Mask Write Register), FC23 (0x17, Read/Write Multiple
Registers), FC24 (0x18, Read FIFO Queue) and FC43 (0x2B, Read Device Identification). If the `RequestHandler` also
implements the corresponding interface, the server dispatches the FC to it; otherwise
the request is answered with `Illegal Function`. Every function code the client sends is
served this way. Vendor, user-defined and unknown function codes are not supported and
are always answered with `Illegal Function`.

In each case the server parses and validates the request before the handler sees it,
and encodes the response; a handler only supplies data. A request whose PDU is shorter
or longer than its function code's fields, or than its byte count, is answered with
Illegal Data Value and the connection is then closed, since the stream may be out of
step (since v1.20.0; up to v1.19.0 it was closed without an answer); the handler is not
called, nor for anything pipelined behind it. A request that is well framed but out of
range gets the exception the specification prescribes and the connection is kept. A
request whose function code has the exception bit set (`0x80`..`0xFF`) is not answered
and the connection is kept (see
[INTEROPERABILITY.md](INTEROPERABILITY.md#how-the-server-treats-a-request)).

Every request type of this section also carries `ConnectionID` and
`RequestSeq` (since v1.25.0; not repeated in the listings below), and every
handler's context the cause described in [§ 3.3](#33-requesthandler-interface).

#### Serial-line function codes (FC07, FC0B, FC0C)

```go
type ExceptionStatusHandler interface {
    HandleExceptionStatus(ctx context.Context, req *ExceptionStatusRequest) (status uint8, err error)
}

type ExceptionStatusRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC07
}

type CommEventCounterHandler interface {
    HandleCommEventCounter(ctx context.Context, req *CommEventCounterRequest) (*CommEventCounterResponse, error)
}

type CommEventCounterRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC0B
}

type CommEventLogHandler interface {
    HandleCommEventLog(ctx context.Context, req *CommEventLogRequest) (*CommEventLogResponse, error)
}

type CommEventLogRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC0C
}
```

These handlers follow the same transport-neutral policy as the client: they are dispatched
regardless of transport type, since gateways commonly forward these PDUs over TCP/UDP.

At most 64 event bytes fit an FC12 response (V1.1b3 section 6.10). A `CommEventLogHandler`
that returns more is answered with Server Device Failure and the failure logged (since
v1.20.0; up to v1.19.0, up to 249 were sent); the events are never truncated.

#### Diagnostics (FC08)

```go
type DiagnosticsHandler interface {
    HandleDiagnostics(ctx context.Context, req *DiagnosticsRequest) (data []byte, err error)
}

type DiagnosticsRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode          // FC08
    SubFunction  DiagnosticSubFunction // standard or vendor sub-function, as sent
    Data         []byte                // request data after the sub-function
}
```

The handler returns the response data; the server echoes the sub-function in front of it.
For Return Query Data (0x0000) echo `req.Data`; for the counters return the counter as two
big-endian bytes. Return `ErrIllegalFunction` for a sub-function the device does not have.
A serial-line device does not answer Force Listen Only Mode (0x0004): return
`ErrNoResponse` to behave like one. The server keeps no listen-only state of its own; a
handler that emulates one decides which later requests it answers. At most 250 data bytes
fit in a response.

The data field is N x 2 bytes in both directions (V1.1b3 section 6.8). Since v1.20.0 a
request whose data has an odd length is answered with Illegal Data Value (exception 3,
the "Data Value == OK" step of figure 18) without calling the handler, and data the handler
returns with an odd length is not sent: the request is answered with Server Device Failure
and the failure logged. Vendor sub-functions reach the handler like the others.

#### Report Server ID (FC17, 0x11)

```go
type ReportServerIDHandler interface {
    HandleReportServerID(ctx context.Context, req *ReportServerIDRequest) (data []byte, err error)
}
```

`ReportServerIDRequest` carries `ClientAddr`, `ClientRole`, `UnitID` and `FunctionCode`.
The handler returns everything after the byte count, in the order of V1.1b3 section 6.13:
the Server ID (device specific; at least one byte is advisable), the Run Indicator Status
byte (0x00 OFF, 0xFF ON) and optional Additional Data. The server adds the byte count. It
cannot tell where the Server ID ends, so it does not check the run indicator; it does check
that the mandatory run indicator can be there: since v1.20.0 an empty result is answered
with Server Device Failure rather than a response with Byte Count 0. At most 251 bytes fit.
A device with Additional Data should document the length of its Server ID, so that clients
can read the run indicator with `ReportServerIDResponse.RunIndicator`.

#### File records (FC20, FC21)

```go
type ReadFileRecordHandler interface {
    HandleReadFileRecords(ctx context.Context, req *ReadFileRecordsRequest) (records [][]uint16, err error)
}

type ReadFileRecordsRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode        // FC20
    Requests     []FileRecordRequest // in request order
}

type WriteFileRecordHandler interface {
    HandleWriteFileRecords(ctx context.Context, req *WriteFileRecordsRequest) error
}

type WriteFileRecordsRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC21
    Records      []FileRecord // in request order
}
```

The server checks the byte count, the reference type (6), the file number (not 0), the
record number (0..9999), the record length and that the response fits in one PDU before
the handler is called. A read handler returns one slice per sub-request, each exactly
`RecordLength` registers long; anything else is answered with Server Device Failure.
Return `ErrIllegalDataAddress` for a file or record the device does not have. A
successful write is answered with the echo of the request.

#### Read FIFO Queue (FC24, 0x18)

```go
type FIFOQueueHandler interface {
    HandleReadFIFOQueue(ctx context.Context, req *FIFOQueueRequest) (values []uint16, err error)
}
```

`FIFOQueueRequest` carries `ClientAddr`, `ClientRole`, `UnitID`, `FunctionCode` and `Addr`,
the FIFO pointer address. The handler returns the queued values, oldest first. A queue of
more than 31 values is answered with Illegal Data Value, as the specification requires.

#### Register manipulation (FC22, FC23)

```go
type MaskWriteHandler interface {
    HandleMaskWrite(ctx context.Context, req *MaskWriteRequest) error
}

type MaskWriteRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC22
    Addr         uint16
    AndMask      uint16
    OrMask       uint16
}

type ReadWriteHandler interface {
    HandleReadWriteRegisters(ctx context.Context, req *ReadWriteRegistersRequest) (readValues []uint16, err error)
}

type ReadWriteRegistersRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode // FC23
    ReadAddr     uint16
    ReadQty      uint16
    WriteAddr    uint16
    WriteValues  []uint16
}
```

#### Device identification (FC43 / MEI 0x0E)

```go
type DeviceIdentificationHandler interface {
    HandleDeviceIdentification(ctx context.Context, req *DeviceIdentificationRequest) (*DeviceIdentificationResponse, error)
}

type DeviceIdentificationRequest struct {
    ClientAddr   string
    ClientRole   string
    UnitID       uint8
    FunctionCode FunctionCode     // FC43
    MEIType      MEIType          // always MEIReadDeviceIdentification (0x0E)
    Category     DeviceIDCategory // Read Device ID code: basic/regular/extended/individual
    ObjectID     DeviceIDObjectID // start object (stream) / requested object (individual)
}

type DeviceIdentificationResponse struct {
    ConformityLevel uint8                        // 0x01-0x03 / 0x81-0x83; 0 => server derives
    Objects         []DeviceIdentificationObject // full set the device implements
}
```

The handler returns the complete set of `DeviceIdentificationObject` values it implements
together with a conformity level. The server owns all MEI framing: it filters objects by the
requested category (basic = 0x00-0x02, regular = 0x00-0x7F, extended = 0x00-0xFF), serves
individual-access requests, and paginates large object sets across multiple responses using
MoreFollows/NextObjectID — all transparently to the handler. When `ConformityLevel` is 0, the
server derives a sensible level from the objects provided. Only MEI type 14 (0x0E) is
supported; other MEI types return `Illegal Function`, an
out-of-range Read Device ID code returns `Illegal Data Value`, and individual access to an
unknown object returns `Illegal Data Address`.

Since v1.20.0: `ConformityLevel` must be 0x01–0x03 (stream access only) or 0x81–0x83
(stream and individual access), or 0 to let the server derive one; any other value is
answered with Server Device Failure and logged. The server serves a stream request at the
lower of the requested category and the level's (a basic device asked for regular
identification answers with its basic objects, under the request's ReadDevId code 02);
objects above the level are not served. Individual access to a device whose level lacks
0x80 is answered with Illegal Data Value (03); to an object the device does not have, or
that lies above its level, with Illegal Data Address (02). `Objects` must not contain an
object ID twice, and no object may be longer than 244 bytes (it must fit a response of its
own); either is answered with Server Device Failure for every FC43 request and logged. The
mandatory basic objects (0x00–0x02) are not checked.

### 3.6 Request authorization

Since v1.21.0. `ServerConfig.Authorizer` enforces an application's access rules
at the server's boundary, for example by the role of a `tcp+tls` client,
instead of in every handler method.

```go
type RequestAuthorizer interface {
    AuthorizeRequest(ctx context.Context, req *AuthorizationRequest) error
}

type RequestAuthorizerFunc func(ctx context.Context, req *AuthorizationRequest) error

type RequestAccess uint8

const (
    AccessRead      RequestAccess = iota + 1 // FC01, FC02, FC03, FC04, FC20, FC24
    AccessWrite                              // FC05, FC06, FC15, FC16, FC21, FC22
    AccessReadWrite                          // FC23
    AccessDiagnostic                         // FC07, FC08, FC11, FC12, FC17, FC43
)

type AuthorizationRequest struct {
    ConnectionID   ConnectionID // since v1.22.0; see § 6 "Connection identity"
    RequestSeq     uint64       // since v1.23.0: the request's position on the connection, from 1
    TransactionID  uint16       // since v1.23.0: its MBAP transaction ID, as the client chose it
    ClientAddr     string // remote host:port
    ClientRole     string // tcp+tls: role of the verified certificate; else empty
    ClientRoleErr  error  // tcp+tls: wraps ErrInvalidRole for an unusable role extension; else nil
    UnitID         uint8  // as sent; 0 (broadcast) gets no meaning of its own
    FunctionCode   FunctionCode
    Access         RequestAccess
    SubFunction    uint16 // FC08 sub-function, FC43 MEI type
    HasSubFunction bool
    ReadAddr       uint16
    ReadQuantity   uint16
    WriteAddr      uint16
    WriteQuantity  uint16
    FileRecords    []FileRecordRequest // FC20, FC21
}
```

| Function code | Fields set |
|---|---|
| FC01–FC04 | `ReadAddr`, `ReadQuantity` |
| FC05, FC06, FC22 | `WriteAddr`, `WriteQuantity` (1) |
| FC15, FC16 | `WriteAddr`, `WriteQuantity` |
| FC23 | `ReadAddr`, `ReadQuantity`, `WriteAddr`, `WriteQuantity` |
| FC24 | `ReadAddr` (FIFO pointer address) |
| FC20, FC21 | `FileRecords` (for FC21, `RecordLength` is the registers written) |
| FC08, FC43 | `SubFunction`, `HasSubFunction` |
| FC07, FC11, FC12, FC17 | none |

`AuthorizeRequest` is called once for every request the server would hand to a
handler method: after framing, structure and value checks, and after the
server checked that a handler serves the function code, right before the
handler call, with the connection's context. Requests the server answers
itself (an exception for a malformed request, Illegal Function for a function
code no handler serves) do not reach it. `FC08` sub-functions are not
classified further: the authorizer sees `SubFunction` and decides.

`ClientRole` and `ClientRoleErr` together tell the four cases apart:

| Client | `ClientRole` | `ClientRoleErr` |
|---|---|---|
| `tcp+tls`, certificate with a valid role | the role | nil |
| `tcp+tls`, certificate without a role extension | `""` | nil |
| `tcp+tls`, certificate with an unusable role extension | `""` | matches `ErrInvalidRole` (the connection's `TLSHandshakeInfo.RoleErr`) |
| `tcp` | `""` | nil |

`ClientRoleErr` is the same for every request of a connection. The server
refuses nothing because of it, and the handlers' `ClientRole` is unchanged:
whether to refuse a client with an unusable role, while serving one without a
role, is the authorizer's decision.

`nil` serves the request. Any other error refuses it: the handler is not
called, so the request has no effect, and:

| The authorizer returns | The client gets |
|---|---|
| an error matching an exception error (`ErrIllegalFunction` … `ErrGWTargetFailedToRespond`) | that exception |
| an error matching `ErrNoResponse` | no answer; the connection is kept |
| any other error | Illegal Function (01): "not an allowable action for the server", MODBUS Application Protocol V1.1b3 § 7 |
| a panic | Server Device Failure (04); logged at error level with its stack |
| `runtime.Goexit` | no answer; the connection is closed (`CloseCallbackExited`); the decision is `Failed` with `ErrCallbackExited`. Since v1.24.0 |
| `nil` after `Stop`, `Shutdown` or `CloseConnection` of its connection | no answer: it refused (`ErrDecisionEnded`); the handler is not called. Since v1.24.0 |

`ServerMetrics.OnError` receives an error that matches `ErrNotAuthorized` and
the exception error answered, and wraps the authorizer's. `ServerConfig.PDUTap`
sees the request and the exception. Refusals are logged at debug level.

The authorizer runs with no lock held, on a goroutine of its own that the
connection waits for at most `AuthorizerTimeout` (default
`DefaultDecisionTimeout`, 5 s; since v1.32.0, up to v1.31.0 on the
connection's goroutine without a bound): it must be safe for concurrent use
and return quickly. Past its bound the request is answered with Server Device
Failure and reported `Failed` with an error matching `ErrDecisionTimedOut`;
while that call still runs the connection's further requests are refused the
same way without calling it, its decision is discarded when it returns, and
the connection keeps its slot until then (`Server.DecisionStats().Authorizer`). It may call `Stop` or
`Shutdown`; the request is then refused and not answered. `RequestAccess` has a
`String` method (`"read"`, `"write"`, `"read/write"`, `"diagnostic"`).

| What the documentation states for it | |
|---|---|
| Kind | supplemental: after the server's own checks, it can only refuse |
| Goroutine | its own, waited for at most `AuthorizerTimeout` (since v1.32.0); other connections are served meanwhile |
| Held while it runs | the connection's `MaxClients` slot and per-host count; up to 16 further requests of the connection read ahead, not served |
| Context | the connection's: cancelled when the client disconnects, the server stops, or `CloseConnection` closes it; `context.Cause` says which (`ErrConnectionEnded`, `ErrServerStopped`, `ErrConnectionClosed`, § 3.3, since v1.25.0). No deadline; the server stops waiting for an authorizer that ignores it at `AuthorizerTimeout` and fails closed (since v1.32.0) |
| Events that end a decision | `Stop`, `Shutdown`, `CloseConnection`: an allow after them refuses (`ErrDecisionEnded`). A client that disconnects does not end it: the requests it sent are still decided and served |
| Input | `AuthorizationRequest` describes the request; changing it changes nothing. It has the addresses and quantities written, not the values |
| Grants | one request |

`OnError` carries no `ConnectionID` and none of the authorizer's inputs: for
an audit record of each decision, implement `AuthorizationDecisionMetrics`
(§ 6, since v1.23.0) on `ServerConfig.Metrics`.

`RequestSeq` numbers the requests the server read from one connection, from 1,
served, refused and malformed alike. It is per connection: `ConnectionID` and
`RequestSeq` together identify one request within the process, and are the
same in its `AuthorizationDecisionEvent`, `ServerPDUExchange` and
`ProtocolViolation`, which is how a consumer joins a decision to its PDU
record. `TransactionID` is the client's MBAP transaction ID; a client may
repeat it, so it is not a key of its own. Like `ConnectionID`, neither is a
metric label.

Example: [examples/security_hooks/security_hooks.go](examples/security_hooks/security_hooks.go).

### 3.7 Connection authorization

Since v1.23.0. `ServerConfig.ConnectionAuthorizer` decides which verified
`tcp+tls` clients may connect at all, after the handshake and before any
request is read: the place to pin an issuing CA, check a subject or SAN, or
consult a revocation list the application keeps. The server imposes no model
of users, tenants or roles.

```go
type ConnectionAuthorizer interface {
    AuthorizeConnection(ctx context.Context, info TLSHandshakeInfo) error
}

type ConnectionAuthorizerFunc func(ctx context.Context, info TLSHandshakeInfo) error
```

| Step | What happens |
|---|---|
| TLS handshake, chain verified against `TLSClientCAs` | a failure ends here (`TLSHandshakeMetrics`, `Err` set); the authorizer is not asked |
| `TLSHandshakeMetrics.OnTLSHandshake` | the completed handshake |
| `AuthorizeConnection(ctx, info)` | `info` as `OnTLSHandshake` got it (`Err` nil, `Verified`, `PeerCertificates`, `VerifiedChains`, `Role`, `RoleErr`, addresses, `ConnectionID`), parsed afresh for this call; `ctx` is the connection's, its cause `ErrServerStopped` or `ErrConnectionClosed` once cancelled (§ 3.3, since v1.25.0) |
| `nil` | the connection is served: `OnConnectionOpened`, `ServerConnectionOpened`, requests |
| an error | the connection is closed without reading a request; `OnConnectionRejected` and `ServerConnectionRejected` with `RejectNotAuthorized`, `ServerConnectionEvent.Err` matching `ErrNotAuthorized` and wrapping the error; logged at warning level. Never opened or closed |
| a panic | as an error (fail closed), logged at error level with its stack; `Err` matches `ErrNotAuthorized` |
| `Stop` or `Shutdown` from it | the connection is closed without being served; nothing more is reported for it |
| `runtime.Goexit` | as an error: refused (`RejectNotAuthorized`), `Err` wrapping `ErrCallbackExited`, the slot given back. Since v1.24.0 |
| `nil` after `Stop`, `Shutdown` or `CloseConnection` | refused (`RejectNotAuthorized`), `Err` wrapping `ErrDecisionEnded`; what the client sent meanwhile is not read. Since v1.24.0 |

The connection holds its `MaxClients` slot and its `MaxClientsPerHost` count
while the authorizer runs and is not evicted for a newer one: the authorizer
must be safe for concurrent use, must not block and should return quickly.
It runs on a goroutine of its own that the connection waits for at most
`ConnectionAuthorizerTimeout` (default `DefaultDecisionTimeout`, 5 s; since
v1.32.0): past it the connection is refused as for an error, with `Err`
matching `ErrDecisionTimedOut`, and keeps its slot until the call returns
(`Server.DecisionStats().ConnectionAuthorizer`). The server does not notice a
client that leaves meanwhile. It is supplemental (after the chain was verified, it can only
refuse) and grants the connection for its life: it is not asked again, also
not when the client's certificate expires or is revoked while the connection
is open. The application ends a grant with `Server.CloseConnection(info.ConnectionID)`
(§ 3.2, since v1.24.0), and decides each request with `Authorizer` (§ 3.6). On a `tcp` server, which has no
verified identity, `NewServer` returns a configuration error when it is set;
`AllowClient` decides by address there.

---

## 4. Errors

Short guide: **[ERRORS.md](ERRORS.md)**.

The library uses sentinel `error` variables. Use `errors.Is` to test for specific
conditions and `errors.As` to access structured exception details.

### Sentinel errors

```go
var (
    ErrConfigurationError      // invalid configuration passed to New/NewServer
    ErrClientNotOpen           // request before Open() or after Close()
    ErrFunctionCodeNotAllowed  // function code not in Config.AllowedFunctionCodes; nothing was sent
    ErrRequestTimedOut         // request exceeded deadline or configured timeout
    ErrReentrantRequest        // request made with the context the client passed to its own Dialer or a TLS callback, while the client waits for it (v1.29.0)
    ErrOutcomeUnknown          // the request was abandoned while its write still ran: it may still be delivered, after later requests; also matches ErrRequestTimedOut (v1.31.0)
    ErrIllegalFunction         // Modbus exception 0x01
    ErrIllegalDataAddress      // Modbus exception 0x02
    ErrIllegalDataValue        // Modbus exception 0x03
    ErrServerDeviceFailure     // Modbus exception 0x04
    ErrAcknowledge             // Modbus exception 0x05
    ErrServerDeviceBusy        // Modbus exception 0x06
    ErrMemoryParityError       // Modbus exception 0x08
    ErrGWPathUnavailable       // Modbus exception 0x0A
    ErrGWTargetFailedToRespond // Modbus exception 0x0B
    ErrBadCRC                  // RTU CRC mismatch
    ErrBadLRC                  // ASCII LRC mismatch
    ErrShortFrame              // frame too short to decode
    ErrProtocolError           // malformed response
    ErrBadUnitID               // response unit ID does not match request
    ErrBadTransactionID        // TCP transaction ID mismatch
    ErrUnknownProtocolID       // non-zero MBAP protocol identifier
    ErrInvalidMBAPLength      // MBAP length &lt; 2 or &gt; 254 (error may wrap value)
    ErrUnexpectedParameters          // invalid arguments passed to a client method
    ErrSunSpecModelChainInvalid      // malformed SunSpec model chain: no progress, or a model that does not fit in the address space
    ErrSunSpecModelChainLimitExceeded // SunSpec model chain exceeded MaxAddressSpan
    ErrNoResponse                     // server handlers only: leave the request unanswered
    ErrNotAuthorized                  // server: ServerConfig.Authorizer refused the request (ServerMetrics.OnError), or ConnectionAuthorizer the connection (ServerConnectionEvent.Err, v1.23.0)
    ErrInvalidRole                    // server: unusable Modbus Role extension (TLSHandshakeInfo.RoleErr)
)
```

For Modbus TCP, the MBAP length field (unit_id + function_code + payload) must be between 2 and 254 per the spec; otherwise the transport returns an error wrapping `ErrInvalidMBAPLength` (the received length is included in the error message).

### `ExceptionError` — structured exception details

When a remote device responds with a Modbus exception, the error is wrapped in
`*ExceptionError`. It implements `errors.Is` against its `Sentinel` field, so the
usual `errors.Is(err, modbus.ErrIllegalDataAddress)` pattern works even through
`errors.As`.

```go
type ExceptionError struct {
    FunctionCode  FunctionCode  // originating FC (high bit cleared)
    ExceptionCode ExceptionCode // Modbus exception code (0x01–0x0B)
    Sentinel      error         // one of the Err* sentinels above
}
```

```go
_, err := client.ReadRegisters(ctx, 1, 0x9000, 10, modbus.HoldingRegister)
if err != nil {
    var excErr *modbus.ExceptionError
    if errors.As(err, &excErr) {
        fmt.Printf("device exception: fc=0x%02x code=0x%02x\n",
            excErr.FunctionCode, excErr.ExceptionCode)
    }
    if errors.Is(err, modbus.ErrIllegalDataAddress) {
        // address 0x9000 does not exist on this device
    }
}
```

### `ProtocolError` — typed protocol diagnostics

Every protocol-level anomaly (bad byte count, truncated payload, echo mismatch,
pagination inconsistency, unexpected FC, etc.) returns a `*ProtocolError` that
wraps `ErrProtocolError` with the operation name and a human-readable reason.

```go
type ProtocolError struct {
    Op     string // e.g. "ReadDeviceIdentification", "checkResponseFC", "extractByteCountPayload"
    Reason string // e.g. "byte count 5 does not match payload length 3"
}
```

`errors.Is(err, modbus.ErrProtocolError)` still works because `ProtocolError`
implements `Unwrap() error { return ErrProtocolError }`. Use `errors.As` for
the detailed diagnostic message:

```go
var protoErr *modbus.ProtocolError
if errors.As(err, &protoErr) {
    log.Printf("protocol error in %s: %s", protoErr.Op, protoErr.Reason)
}
```

### `ConfigurationError` — typed constructor diagnostics

`New()` and `NewServer()` return `*ConfigurationError` wrapping `ErrConfigurationError`
with the specific field and reason. `errors.Is(err, modbus.ErrConfigurationError)` still
works; use `errors.As` for detailed diagnostics.

```go
type ConfigurationError struct {
    Field  string // e.g. "URL", "TLSClientCert", "reqHandler"
    Reason string // e.g. "required for tcp+tls scheme", "must not be nil"
}
```

```go
var cfgErr *modbus.ConfigurationError
if errors.As(err, &cfgErr) {
    log.Printf("config field %q: %s", cfgErr.Field, cfgErr.Reason)
}
```

`ValidateConfig(conf)` and `ValidateServerConfig(conf, handler)` run the same
validation without creating a client or server — useful for CLIs and config files.

### `ParameterError` — typed validation diagnostics

Every public method that receives invalid arguments returns a `*ParameterError`
that wraps `ErrUnexpectedParameters` with the method name, parameter name, and reason.

```go
type ParameterError struct {
    Method string // e.g. "ReadRegisters", "ReadFileRecords"
    Param  string // e.g. "quantity", "bitIndex"
    Reason string // e.g. "must be 1..125, got 0"
}
```

`errors.Is(err, modbus.ErrUnexpectedParameters)` still works. Use `errors.As`
for detailed diagnostics:

```go
var paramErr *modbus.ParameterError
if errors.As(err, &paramErr) {
    log.Printf("%s: parameter %q: %s", paramErr.Method, paramErr.Param, paramErr.Reason)
}
```

### Codec errors

Codec error sentinels and typed errors live in the `codec` subpackage (`import "github.com/otfabric/go-modbus/codec"`). Use `errors.Is` and `errors.As` to inspect them.

```text
// codec package sentinels
var (
    codec.ErrCodecRegisterCount  // register count mismatch
    codec.ErrCodecByteCount      // byte count mismatch
    codec.ErrCodecLayout         // invalid layout
    codec.ErrCodecValue          // invalid value for encode/decode
    codec.ErrUnknownCodec        // unknown codec ID
    codec.ErrEncodingError       // byte-count or encoding validation
)

// Typed errors (errors.As for Codec, Expected, Actual, Layout, Reason)
type codec.CodecRegisterCountError struct { Codec string; Expected RegisterSpec; Actual uint16 }
type codec.CodecLayoutError struct { Codec string; Layout RegisterLayout; Reason string }
type codec.CodecByteCountError struct { Codec string; Expected ByteSpec; Actual uint16 }
type codec.CodecValueError struct { Codec string; Reason string }
```

---

## 5. Logging

Short guide: **[OBSERVABILITY.md](OBSERVABILITY.md)**.

Both `Config` and `ServerConfig` accept a `Logger` interface.
When the field is `nil` (default), logging is disabled (no-op logger).

```go
type Logger interface {
    Debugf(format string, args ...any)
    Infof(format string, args ...any)
    Warnf(format string, args ...any)
    Errorf(format string, args ...any)
}
```

The methods are called synchronously: on a client from the goroutine of the
method that logs, on a server from the server's own goroutines (per connection
the goroutine that serves it and the one that reads its requests). Since
v1.26.0 the entries of the accept loop (a refused or replaced connection, a
failed `Accept`) are written by a goroutine of the server instead, in order, so
that admitting connections never waits for the Logger. From v1.27.0 to
v1.33.x the same goroutine delivered the metrics reports of these events,
each after its log entry. Since v1.34.0 the reports are delivered by a
goroutine of their own, which never waits for the Logger, so an entry is no
longer written before the report of its event: while the Logger is busy at
most 64 entries wait, the others are dropped, counted in
`Server.EventsDropped`, and their number is logged at warning level once it
takes entries again; the reports have their own 64 places and their own
count, `Server.SecurityEventsDropped`. `Stop` and `Shutdown` wait for both
goroutines as for the server's others, so the events handed over before them
are delivered first; called from a callback on one of them, they do not wait
for that one (they wait for the other within `StopTimeout`), and the events
still waiting are not delivered, nor are they after a `Shutdown` that
returned because its context ended. Up to v1.25.0 the accept loop called the Logger
itself, and a call that waited held every new connection. A method that does not return normally is stopped there: its entry is
lost, the library goes on, and the failure is written once, at error level with
the stack, through the same Logger's `Errorf` (on the formatted path, whatever
the Logger implements); if that does not return normally either, it is dropped.
The same holds for the `FieldLogger` methods, `With` included: a `FieldLogger`
whose `With` does not return normally is used through its plain methods. Up to
v1.15.3 the value reached the caller of the client method, and ended the process
on a server. A `Logger` method may call the server's `Stop` or `Shutdown`
([§ 3.2](#32-lifecycle)).

### Structured logging (FieldLogger)

For richer observability, the library supports `FieldLogger` — an optional extension
of `Logger`. When the value assigned to `Config.Logger` also implements `FieldLogger`,
internal log entries use structured key-value fields (e.g. `"component"`) instead of
string-prefixed messages.

```go
type FieldLogger interface {
    Logger
    With(keysAndValues ...any) FieldLogger
    DebugKV(msg string, keysAndValues ...any)
    InfoKV(msg string, keysAndValues ...any)
    WarnKV(msg string, keysAndValues ...any)
    ErrorKV(msg string, keysAndValues ...any)
}
```

### Context-aware logging (ContextLogger)

For trace/span propagation and request-scoped log fields, `ContextLogger` is an
optional extension that adds context-aware methods.

```go
type ContextLogger interface {
    Logger
    DebugContext(ctx context.Context, msg string, keysAndValues ...any)
    InfoContext(ctx context.Context, msg string, keysAndValues ...any)
    WarnContext(ctx context.Context, msg string, keysAndValues ...any)
    ErrorContext(ctx context.Context, msg string, keysAndValues ...any)
}
```

`NewSlogFieldLogger` returns a value that implements all three interfaces: `Logger`,
`FieldLogger`, and `ContextLogger`.

### Built-in constructors

```go
// Wrap a stdlib *log.Logger. Pass nil for a default stdout logger.
func NewStdLogger(l *log.Logger) Logger

// Wrap any slog.Handler (slog.NewJSONHandler, slog.NewTextHandler, etc.)
// Nil handler returns a no-op logger.
func NewSlogLogger(h slog.Handler) Logger

// Wrap a slog.Handler as a FieldLogger + ContextLogger with full structured KV support.
// Nil handler returns a no-op field logger.
func NewSlogFieldLogger(h slog.Handler) FieldLogger

// Discard all log output (useful in tests).
func NopLogger() Logger
```

### Examples

```go
// stdout, text format
conf.Logger = modbus.NewStdLogger(nil)

// JSON to stderr using slog
conf.Logger = modbus.NewSlogLogger(
    slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}),
)

// Structured JSON with field-based logging
conf.Logger = modbus.NewSlogFieldLogger(
    slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}),
)

// silent
conf.Logger = modbus.NopLogger()

// custom implementation (e.g. zap)
type zapAdapter struct{ l *zap.SugaredLogger }
func (a *zapAdapter) Debugf(f string, args ...any) { a.l.Debugf(f, args...) }
func (a *zapAdapter) Infof(f string, args ...any)  { a.l.Infof(f, args...) }
func (a *zapAdapter) Warnf(f string, args ...any)  { a.l.Warnf(f, args...) }
func (a *zapAdapter) Errorf(f string, args ...any) { a.l.Errorf(f, args...) }

conf.Logger = &zapAdapter{l: zapLogger.Sugar()}
```

---

## 6. Metrics

Short guide: **[OBSERVABILITY.md](OBSERVABILITY.md)**. Runnable examples:
[client_metrics](examples/client_metrics/client_metrics.go),
[server_metrics](examples/server_metrics/server_metrics.go),
[security_hooks](examples/security_hooks/security_hooks.go).

Attach metric callbacks via the `Metrics` field of `Config` or
`ServerConfig`. All methods fire at the **request level** (not per-attempt —
retries are internal to the client). All methods are called synchronously;
implementations must be **non-blocking** (e.g. increment an atomic counter, send
on a buffered channel).

**A method that does not return normally.**

| Interface | Runs on | A method that does not return normally |
|---|---|---|
| `ClientMetrics`, `AttemptMetrics` | the goroutine that called the client method | is stopped there and logged at error level with its stack, through `Config.Logger`. The request goes on as if the method had returned; its result is unchanged. Up to v1.15.3 it unwound into the caller |
| `ServerMetrics`, `ConnectionMetrics` | the goroutine that serves the client's connection; for `ConnectionMetrics`, a refusal of the accept loop (`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`) is reported by the goroutine that delivers the accept loop's reports (up to v1.26.0, the accept loop) | is stopped there and logged at error level with its stack, as for a handler method. The request is served and answered as if the method had returned, and the other methods are still called for it |
| `TLSHandshakeMetrics`, `ProtocolViolationMetrics` (server) | the connection's goroutine | is stopped there and logged; the server goes on as if it had returned |
| `AcceptErrorMetrics` | the goroutine that delivers the accept loop's reports (up to v1.26.0, the accept loop) | is stopped there and logged; the server goes on as if it had returned |
| `TLSHandshakeMetrics` (client), `ResponseAnomalyMetrics` | the goroutine that dials, or that runs the request | is stopped there and logged through `Config.Logger`; the dial or the request goes on unchanged |
| `ServerConnectionMetrics` | the connection's goroutine; for a refusal of the accept loop, the goroutine that delivers its events (up to v1.26.0, the accept loop) | is stopped there and logged; the server goes on as if it had returned |
| `AuthorizationDecisionMetrics` | the connection's goroutine | is stopped there and logged; the request is served or refused as decided |
| `ClientConnectionMetrics` | the goroutine of the `Open`, request or `Close` that caused the event; for a close that outlasted its `Close` (§ 2.2), the library's goroutine that ran it | is stopped there and logged through `Config.Logger`; the client goes on unchanged |

`ServerMetrics` methods get the unit ID and the function code as the client sent
them. `OnRequest` is called before the server has checked that it serves the
function code, so any value from 0 to 255 can arrive: do not index a table with
it without a bound.

`ClientMetrics` methods may call the client, `Close` included; `AttemptMetrics`
methods run while the request holds its connection and must not make requests on
the same client. `ServerMetrics` and `ConnectionMetrics` methods may call `Stop`
or `Shutdown` ([§ 3.2](#32-lifecycle)); so may the server-side optional
interfaces below. No callback runs once `Stop` or `Shutdown` has returned.

The optional interfaces are found by a type assertion on the value assigned to
`Metrics`, once, in `New` or `NewServer`. A value that implements none of them
is called exactly as before; none of them adds a method to `ClientMetrics` or
`ServerMetrics`.

### `ClientMetrics`

Callbacks reflect **logical API outcomes** — the result the calling method actually
returns. This means exception responses, protocol validation failures, echo mismatches,
and byte-count errors are correctly reported as errors, not false successes.

```go
type ClientMetrics interface {
    // Called once before the first attempt of a logical request.
    OnRequest(unitID uint8, functionCode FunctionCode)

    // Called when the logical request succeeds (all protocol validation passed).
    OnResponse(unitID uint8, functionCode FunctionCode, duration time.Duration)

    // Called when the logical request fails with a non-timeout error
    // (including protocol validation, exception responses, echo mismatches).
    OnError(unitID uint8, functionCode FunctionCode, duration time.Duration, err error)

    // Called when the logical request fails due to a timeout.
    OnTimeout(unitID uint8, functionCode FunctionCode, duration time.Duration)
}
```

### `AttemptMetrics` (optional)

For per-attempt visibility into retries and reconnects, implement `AttemptMetrics`
on the same value assigned to `Config.Metrics`. If `Metrics` also implements
`AttemptMetrics`, the library calls its methods for every individual attempt and
dial within a retried request.

```go
type AttemptMetrics interface {
    // Called after each transport attempt (including the first).
    // attempt is 0-based. err is the error of the exchange on the link
    // (transport error, timeout, unreadable frame); nil when a response
    // frame was received, an exception response included.
    OnAttempt(unitID uint8, functionCode FunctionCode, attempt int, duration time.Duration, err error)

    // Called when the engine re-dials the transport between retries.
    // attempt is the retry attempt that triggered the dial. err is nil on success.
    OnRetryDial(attempt int, duration time.Duration, err error)
}
```

`OnAttempt` measures the link, `ClientMetrics` the outcome of the call: a
request the device answers with an exception is one `OnAttempt` with `err` nil
and one `OnError` with the `*ExceptionError`. The same holds for a response
with another unit ID or one the method rejects (a wrong byte count or echo).
Only an attempt that failed on the link, and so may be retried, has an error.

### `ServerMetrics`

```go
type ServerMetrics interface {
    // Called before invoking the handler.
    OnRequest(unitID uint8, functionCode uint8)

    // Called after the handler returns without error.
    OnResponse(unitID uint8, functionCode uint8, duration time.Duration)

    // Called when the handler returns an error.
    OnError(unitID uint8, functionCode uint8, duration time.Duration, err error)
}
```

A request the server answers with an exception of its own is an `OnError` too:
a function code it does not serve (`ErrIllegalFunction`, whether the code is
unknown or its optional handler is not implemented) and a response too large
for one frame (`ErrServerDeviceFailure`).

### `ConnectionMetrics` (optional, server)

```go
type ConnectionMetrics interface {
    OnConnectionRejected(addr string, reason RejectReason)
}

type RejectReason uint8

const (
    RejectMaxClients          RejectReason = iota + 1 // closed as soon as accepted: every MaxClients slot taken, none replaceable
    RejectTLSHandshakeEvicted                         // tcp+tls: handshake not completed, closed to make room
    RejectNotAllowed                                  // closed before anything was read: ServerConfig.AllowClient refused it
    RejectPerHostLimit                                // closed as soon as accepted: its source held MaxClientsPerHost connections (v1.21.0), or its share in admission with every slot taken (v1.28.0)
    RejectNotAuthorized                               // tcp+tls: handshake completed, ServerConfig.ConnectionAuthorizer refused it (v1.23.0)
    RejectAdmissionEvicted                            // tcp: waiting for its turn with AllowClient, closed to make room for a source below its share (v1.28.0)
)
```

If the value assigned to `ServerConfig.Metrics` also implements
`ConnectionMetrics`, the server calls `OnConnectionRejected` once for every
connection it closes to keep within `MaxClients`: a connection it accepted when
every slot was taken (on `tcp+tls`, by connections that completed their
handshake), a `tcp+tls` connection whose handshake had not completed, closed
to make room for a newer one, and a connection `ServerConfig.AllowClient`
refused, or that `MaxClientsPerHost` or `MaxPendingPerHost` refused, a `tcp`
connection waiting for `AllowClient` closed to make room for a newer one
(since v1.28.0), and (since v1.23.0) a `tcp+tls`
connection `ServerConfig.ConnectionAuthorizer` refused after its handshake.
`addr` is its remote `host:port`. Connections
accepted while the server is stopping, and connections closed for any other
reason, are not reported. The method runs after the connection was closed,
with no lock held. `RejectNotAllowed` and `RejectNotAuthorized` are reported on
the connection's goroutine. Since v1.27.0 the refusals of the accept loop
(`RejectMaxClients`, `RejectPerHostLimit`, `RejectTLSHandshakeEvicted`,
`RejectAdmissionEvicted`) are reported in order by the goroutine that delivers the accept loop's reports
(see `Logger`), which the accept loop does not wait for: at most 64 wait while
the method is slow, the others are dropped and counted in
`Server.SecurityEventsDropped` (since v1.34.0; up to v1.33.x in one count with
the log entries). Up to v1.26.0 they ran
on the accept loop and delayed it. It should return quickly. `RejectReason` has a `String` method (`"max clients"`, `"tls handshake
evicted"`, `"not allowed"`, `"per-host limit"`, `"not authorized"`, `"admission evicted"`).

### `ConnectionLifecycleMetrics` (optional, server)

```go
type ConnectionLifecycleMetrics interface {
    OnConnectionOpened(addr, role string)
    OnConnectionClosed(addr string)
}
```

If the value assigned to `ServerConfig.Metrics` also implements
`ConnectionLifecycleMetrics`, the server calls `OnConnectionOpened` when it
starts serving a `tcp` or `tcp+tls` connection (on `tcp+tls`, once its TLS
handshake has completed), with the client's remote `host:port` and role (empty
on `tcp`), and `OnConnectionClosed` once when it stops serving it. A connection
a `Shutdown` called from one of its own callbacks stopped is not reported
closed: no callback runs on it after that. Both run on the connection's
goroutine; a panic is logged and the connection is served as usual.

### `ConnectionCloseMetrics` (optional, server)

```go
type ConnectionCloseMetrics interface {
    OnConnectionCloseReason(addr string, reason CloseReason, err error)
}

type CloseReason uint8

const (
    CloseClientClosed   CloseReason = iota + 1 // read ended with io.EOF, or io.ErrUnexpectedEOF mid-request
    CloseIdleTimeout                           // no complete request within Timeout (err wraps os.ErrDeadlineExceeded)
    CloseMalformedFrame                        // MBAP header not framable: ErrInvalidMBAPLength, ErrUnknownProtocolID
    CloseProtocolError                         // a request PDU of the wrong length (after exception 3), or a handler that returned ErrProtocolError: ErrProtocolError
    CloseWriteFailed                           // a response could not be written within Timeout
    CloseReadFailed                            // any other read error, a connection reset for example
    CloseServerStopped                         // Shutdown or Stop (err: the closed socket's, typically net.ErrClosed)
    CloseFirstRequestTimeout                   // no complete request within FirstRequestTimeout (err wraps os.ErrDeadlineExceeded; v1.21.0)
    CloseFrameTimeout                          // a request not complete within FrameTimeout of its first byte (err wraps os.ErrDeadlineExceeded; v1.21.0)
    CloseByApplication                         // closed by Server.CloseConnection (err is ErrConnectionClosed; v1.24.0)
    CloseCallbackExited                        // a callback on its goroutine called runtime.Goexit (err is ErrCallbackExited; v1.24.0)
)
```

If the value assigned to `ServerConfig.Metrics` also implements
`ConnectionCloseMetrics`, the server calls `OnConnectionCloseReason` once for
every `tcp` or `tcp+tls` connection it served, right after `OnConnectionClosed`
(whether or not the value implements `ConnectionLifecycleMetrics`), with the
same exception: a connection a `Shutdown` called from one of its own callbacks
stopped is not reported. A `tcp+tls` connection whose handshake failed was never
served and is not reported. `err` is the error that ended the connection, never
nil. When causes race (a client that leaves while its response is being
written), the first one the server saw is reported. It runs on the connection's
goroutine; a panic is logged and the server goes on. `CloseReason` has a
`String` method (`"client closed"`, `"idle timeout"`, `"malformed frame"`,
`"protocol error"`, `"write failed"`, `"read failed"`, `"server stopped"`,
`"first request timeout"`, `"frame timeout"`, `"closed by application"`,
`"callback exited"`). A response the client did not read
in time is `CloseWriteFailed` with an `err` matching `os.ErrDeadlineExceeded`.

### Connection identity and lifecycle (since v1.22.0)

```go
type ConnectionID uint64 // String(): decimal

type ServerConnectionMetrics interface { // optional, on ServerConfig.Metrics
    OnServerConnection(ev ServerConnectionEvent)
}

type ServerConnectionEvent struct {
    Kind         ServerConnectionEventKind // ServerConnectionRejected, ServerConnectionOpened, ServerConnectionClosed
    ConnectionID ConnectionID
    RemoteAddr   string
    LocalAddr    string
    Role         string        // tcp+tls; Opened, Closed, and Rejected with RejectNotAuthorized
    RoleErr      error         // as TLSHandshakeInfo.RoleErr
    RejectReason RejectReason  // Rejected
    CloseReason  CloseReason   // Closed
    Err          error         // Closed: the error that ended the connection, never nil; Rejected with RejectNotAuthorized (v1.23.0): matches ErrNotAuthorized, wraps the authorizer's error
    Age          time.Duration // Closed: time since Opened
}

type ClientConnectionMetrics interface { // optional, on Config.Metrics
    OnClientConnection(ev ClientConnectionEvent)
}

type ClientConnectionEvent struct {
    Kind          ClientConnectionEventKind // ClientConnectionDialed, ClientConnectionDiscarded, ClientConnectionClosed
    ConnectionID  ConnectionID
    Target        string           // endpoint of the URL: host:port or serial device
    Pooled        bool             // a connection of the pool (MaxConns > 1 on tcp, rtuovertcp, rtuoverudp, udp or asciiovertcp)
    Origin        ConnectionOrigin // Dialed: ConnectionOriginOpen, ConnectionOriginOnDemand, ConnectionOriginRedial
    DiscardReason DiscardReason    // Discarded: DiscardTransportError, DiscardSuspectResponse, DiscardRetry, DiscardOpenFailed
    Duration      time.Duration    // Dialed: the dial, TLS handshake included
    Age           time.Duration    // Discarded, Closed: time since the dial
    Err           error            // Dialed: nil on success; Discarded: the cause (nil for a suspect response)
}
```

A `ConnectionID` is allocated once per transport connection (TCP, TLS, UDP
socket or serial port), before a client dials it or as soon as a server accepts
it, and stays the same for its life. Failed dials, rejected connections and
failed TLS handshakes have one too. Identifiers come from one counter shared by
every client and server of the process, starting at 1: unique within the
process for as long as it runs, never reused, meaningless across processes and
restarts. 0 means no connection. The same identifier is in every report of the
connection:

| Report | Field |
|---|---|
| server: `TLSHandshakeInfo`, `ProtocolViolation`, `AuthorizationRequest`, `AuthorizationDecisionEvent` (in `Request`), `ServerPDUExchange`, `ServerConnectionEvent` | `ConnectionID` |
| client: `TLSHandshakeInfo`, `ResponseAnomaly`, `PDUExchange`, `ClientConnectionEvent` | `ConnectionID` |

The two ends of one TCP connection have different identifiers (each process,
or each side in one process, allocates its own); correlate them by address.

**Do not use a `ConnectionID` as a metric label.** Every connection has a new
one, so a Prometheus label (or any per-value series) grows without bound. It is
for logs, traces and audit records; count events by `Kind`, `RejectReason`,
`CloseReason`, `Origin` or `DiscardReason` instead.

`ServerConnectionMetrics` is the detailed form of `ConnectionMetrics`,
`ConnectionLifecycleMetrics` and `ConnectionCloseMetrics`, which keep their
signatures and are still called: `Rejected` right after `OnConnectionRejected`,
`Opened` right after `OnConnectionOpened`, `Closed` after
`OnConnectionCloseReason`, for the same connections. A `tcp+tls` connection
whose handshake fails is neither opened nor closed; `TLSHandshakeMetrics`
reports it with its `ConnectionID`. A `Shutdown` or `Stop` called from one of
the callbacks of a connection ends that connection's callbacks.

`ClientConnectionMetrics` covers the single connection and the pool:

- `Dialed` for every dial, failed ones included: `ConnectionOriginOpen` for
  `Open` (the single connection, or each of a pool's `MinConns`, pre-warmed),
  `ConnectionOriginOnDemand` for a pool dial by a request that found no idle
  connection, `ConnectionOriginRedial` for a re-dial of the single connection
  (the same dials as `AttemptMetrics.OnRetryDial`).
- `Discarded` for a connection closed because of a failure: an exchange that
  failed (`DiscardTransportError`; a serial single connection is kept after an
  error that leaves it usable), a response showing that requests and responses
  are out of step (`DiscardSuspectResponse`), the single connection dropped
  before a retry (`DiscardRetry`), or a pre-warmed connection closed because a
  later pre-warm dial failed (`DiscardOpenFailed`).
- `Closed` for a connection closed by the shutdown of the client: `Close`, a
  connection released into a pool that is closing, a dial that ended after
  `Close`, an `Open` that lost a race with `Close`. A normal end, never a
  failure.

Every connection dialled successfully ends with exactly one `Discarded` or
`Closed` once the client is closed; a failed dial has no end. No event pairs an
old connection with its replacement: a pool does not dial for a given
connection (any waiting request may take a freed slot, or none), so there is no
relationship to report; correlate by time and `Target` if needed.

The callbacks run synchronously with none of the client's or the server's
locks held; they must not block, and a client callback must not make requests
on the same client. A client callback may call `Close`: the connections a
`Close` closes are reported once it has closed them all, so a `Close` called
from the callback returns at once, and a `Close` called concurrently may
return before they are reported. When they take longer than `Config.Timeout`,
`Close` returns first and they are reported when they end (since v1.26.0).

### `TLSHandshakeMetrics` (optional, server and client)

Since v1.21.0.

```go
type TLSHandshakeMetrics interface {
    OnTLSHandshake(info TLSHandshakeInfo)
}

type TLSHandshakeInfo struct {
    ConnectionID            ConnectionID  // since v1.22.0
    LocalAddr, RemoteAddr   string
    Err                     error         // nil: completed and verified
    Duration                time.Duration
    Version, CipherSuite    uint16        // negotiated; 0 if not reached
    ServerName              string        // SNI
    PeerCertificates        []*x509.Certificate // the receiver's copies, leaf first
    Verified                bool
    VerifiedChains          [][]*x509.Certificate // since v1.23.0: the receiver's copies, leaf first, root last; empty on failure
    Role                    string        // server only: as ClientRole
    RoleErr                 error         // server only: wraps ErrInvalidRole for an unusable Role extension
}
```

On a server, `OnTLSHandshake` is called once for every admitted `tcp+tls`
connection (not refused through `AllowClient`, `MaxClients` or
`MaxClientsPerHost`) when its handshake ends: completed, failed, timed out
after `TLSHandshakeTimeout`, or cut short by eviction or by the server
stopping. Eviction, the timeout, the server stopping and `CloseConnection`
close the socket and cancel the handshake's context, which `GetCertificate`
receives as `ClientHelloInfo.Context()`; a callback that does not return
still holds its handshake until it does (since v1.26.0; up to v1.25.0 the
handshake ran with `context.Background()`, and a connection replaced while a
callback ran was no longer counted). A connection replaced while it waited
for its turn (`MaxPendingPerHost`, since v1.28.0) never began its handshake
and is reported only as `RejectTLSHandshakeEvicted`. It runs before `OnConnectionOpened`. On a client it is called for
every handshake of a dial (`Open`, a re-dial, a pool connection), before the
connection is used; it must not make requests on the same client.
`PeerCertificates` are parsed afresh for each call from copies of their DER
encoding. `Role` empty with `RoleErr` nil is a certificate without a role;
`RoleErr` set is one whose role extension the server could not use (more than
one, or not exactly one DER UTF8String, bytes after it included) — the client
is then served with no role, as before (except for bytes after the
UTF8String, which v1.20.0 ignored).

### `AcceptErrorMetrics` (optional, server)

Since v1.21.0.

```go
type AcceptErrorMetrics interface {
    OnAcceptError(err error, retryIn time.Duration)
}
```

Called for every failed `Accept` while the server is not stopping (no file
descriptors left, for example), with the wait before the next attempt. Since
v1.27.0 it is called by the goroutine that delivers the accept loop's reports
(see `Logger`), which the accept loop does not wait for; up to v1.26.0 it ran
on the accept loop and delayed it. A report beyond the 64 waiting is dropped
and counted in `Server.SecurityEventsDropped` (since v1.34.0).

### `ProtocolViolationMetrics` (optional, server)

Since v1.21.0.

```go
type ProtocolViolationMetrics interface {
    OnProtocolViolation(v ProtocolViolation)
}

type ProtocolViolation struct {
    ConnectionID           ConnectionID // since v1.22.0
    RequestSeq             uint64       // since v1.23.0: as in the request's ServerPDUExchange; 0 for an unframable header
    ClientAddr, ClientRole string
    TransactionID          uint16 // MBAP header as received
    ProtocolID             uint16
    Length                 uint16
    UnitID                 uint8
    FunctionCode           FunctionCode
    HasFunctionCode        bool          // false: header not framable, nothing after it read
    Err                    error
    Exception              ExceptionCode // the answer decided; 0: none
    Closed                 bool          // the server decided to close the connection because of it
}
```

| Violation | `Err` | Answer | Connection |
|---|---|---|---|
| MBAP length outside 2–254, or protocol ID ≠ 0 | `ErrInvalidMBAPLength`, `ErrUnknownProtocolID` | none | closed |
| PDU shorter or longer than its function code or byte count says | matches `ErrProtocolError` and `ErrIllegalDataValue` | exception 3 (1 for an unserved function code) | closed |
| complete PDU whose fields contradict one another | matches `ErrProtocolError` and `ErrIllegalDataValue` | exception 3 | kept |
| function code with the exception bit set (0x80–0xFF) | matches `ErrIllegalFunction` | none | kept |

Not reported here: a function code the server does not serve, a value out of
range, a refusal by the authorizer, and handler errors (`ErrProtocolError`
included). Those are ordinary outcomes, reported to `ServerMetrics.OnError`.
A framed request reported here is also reported to `OnError`, before this
call; `ConnectionCloseMetrics` reports a close it caused. `Exception` and
`Closed` are what the server decided: the call runs before the answer is
written and the connection closed, so an answer that could not be delivered
shows only in `ConnectionCloseMetrics` (`CloseWriteFailed`,
`CloseClientClosed`). The server does not
interpret violations: what counts as hostile is the receiver's decision.

### `AuthorizationDecisionMetrics` (optional, server)

Since v1.23.0.

```go
type AuthorizationDecisionMetrics interface {
    OnAuthorizationDecision(ev AuthorizationDecisionEvent)
}

type AuthorizationDecisionEvent struct {
    Request   AuthorizationRequest // what the authorizer was asked: a copy taken before the call
    Allowed   bool
    Err       error         // nil when allowed; the authorizer's error, or, when Failed, one saying it did not return normally
    Failed    bool          // the authorizer did not return normally: refused with Server Device Failure
    Exception ExceptionCode // the exception decided for a refusal; 0 when allowed or unanswered (ErrNoResponse)
}
```

Every decision of `ServerConfig.Authorizer`, allowed or refused, with the
inputs it was made on, the `ConnectionID`, `RequestSeq` and `TransactionID`
included, which join it to the request's `ServerPDUExchange`. It runs on the
connection's goroutine right after the authorizer: before the handler for an
allowed request, before `ServerMetrics.OnError` for a refused one. Changes the
authorizer made to its `AuthorizationRequest` do not reach `Request`. It
reports what was decided; it attaches no severity. It may call `Stop` or
`Shutdown`: as from `OnRequest`, the request is then not answered, and an
allowed request's handler is still called, with its context cancelled.

### `ResponseAnomalyMetrics` (optional, client)

Since v1.21.0.

```go
type ResponseAnomalyMetrics interface {
    OnResponseAnomaly(a ResponseAnomaly)
}

type ResponseAnomalyKind uint8

const (
    AnomalyTransactionID ResponseAnomalyKind = iota + 1 // MBAP frame with another transaction ID, skipped
    AnomalyProtocolID                                   // MBAP frame with protocol ID ≠ 0, skipped
    AnomalyDiscarded                                    // serial framings: stale bytes discarded before the request was written
)

type ResponseAnomaly struct {
    Kind                  ResponseAnomalyKind
    ConnectionID          ConnectionID // since v1.22.0
    UnitID                uint8
    FunctionCode          FunctionCode
    ExpectedTransactionID uint16
    TransactionID         uint16
    ProtocolID            uint16
    Discarded             int
}
```

Reports what the client tolerated while waiting for a response and which
therefore does not show in the request's outcome. Responses that fail a
request (bad CRC or LRC, truncated frame, another unit ID, wrong echo, an
exception) are reported through its error, not here. It runs while the
request holds its connection: it must not block nor make requests on the same
client. A transaction ID correlates a response with its request; it is not
protection against replay. `ResponseAnomalyKind` has a `String` method
(`"transaction id"`, `"protocol id"`, `"discarded"`).

### `ServerPDUTap` (server)

`ServerConfig.PDUTap` sees the raw PDUs (function code + data, no MBAP header)
of every request a server dispatches and of the answer it decided on, with the
client's address and role. It is for audit trails and recordings of what a
client asked and was answered; `ServerMetrics` stays the place for counting.

```go
type ServerPDUExchange struct {
    ConnectionID ConnectionID // since v1.22.0
    RequestSeq    uint64      // since v1.23.0: the request's position on the connection, from 1 (§ 3.6)
    TransactionID uint16      // since v1.23.0: its MBAP transaction ID
    ClientAddr string    // remote host:port, as the handlers receive it
    ClientRole string    // tcp+tls role; empty on tcp
    UnitID     uint8
    Request    []byte    // request PDU as received (copy, owned by the tap)
    Response   []byte    // response PDU (copy); exception: FC | 0x80; nil when none is sent
    Received   time.Time // when the request was read (monotonic)
    Answered   time.Time // when its answer was decided, before the write (monotonic)
}

type ServerPDUTap interface {
    OnServerPDU(ctx context.Context, ex ServerPDUExchange)
}

// ServerPDUTapFunc adapts a plain function.
type ServerPDUTapFunc func(ctx context.Context, ex ServerPDUExchange)
```

- Called once per request read from a `tcp` or `tcp+tls` connection, on the
  connection's goroutine with its context, in the connection's order, after the
  answer was decided and before the response is written. Connections call it
  concurrently: it must be safe for concurrent use and must not block. One that
  does not return normally is logged at error level with its stack, and the
  response is sent as if it had returned.
- The server's own answers are reported too: Illegal Function for a function
  code no handler serves, Server Device Failure for a handler that failed.
- `Response` is nil when nothing is sent: a handler that returned
  `ErrNoResponse`, a request whose function code has the exception bit set
  (`0x80`..`0xFF`, the connection is kept), or a handler that returned
  `ErrProtocolError` (the connection is then closed, reported as
  `CloseProtocolError`). A request PDU of the wrong length is answered with
  Illegal Data Value, which the tap reports, before the connection is closed.
  When the server rejected its MBAP length as soon as it read the function
  code (the fixed-size function codes), `Request` holds the function code
  alone: the rest was not read.
- Not reported: bytes the server cannot frame as a request
  (`CloseMalformedFrame`), and anything after a `Shutdown` called from one of
  the connection's own callbacks (the request whose handler called it included).
- A response that cannot be written after the tap was called closes the
  connection (`CloseWriteFailed`): the tap reports what the server answered,
  not what reached the client.
- With no tap set, nothing is copied and no time is read.

```go
conf.PDUTap = modbus.ServerPDUTapFunc(func(ctx context.Context, ex modbus.ServerPDUExchange) {
    log.Printf("%s unit %d: % X -> % X", ex.ClientAddr, ex.UnitID, ex.Request, ex.Response)
})
```

### `PDUTap` (client)

`Config.PDUTap` sees the raw PDUs (function code + data, no MBAP/CRC/LRC
framing) of every request the client sent and the response it received for it.
It is for recording what a device answered, so that a virtual device can serve
it again later; `ClientMetrics` stays the place for counting outcomes.

```go
type PDUExchange struct {
    ConnectionID ConnectionID // since v1.22.0: the connection the response came from
    UnitID   uint8
    Request  []byte    // request PDU as sent (copy, owned by the tap)
    Response []byte    // response PDU as received (copy); exception: FC | 0x80
    Received time.Time // time.Now() when the response left the transport (monotonic)
}

type PDUTap interface {
    OnPDU(ctx context.Context, ex PDUExchange)
}

// PDUTapFunc adapts a plain function.
type PDUTapFunc func(ctx context.Context, ex PDUExchange)
```

- Called synchronously, once per answered request, in the goroutine of the
  calling method, with that method's `ctx`. Must not block. An `OnPDU` that does
  not return normally is logged at error level with its stack, and the call goes
  on as if it had returned (up to v1.15.3 it reached the caller).
- Every request on the wire is reported: reads, writes and probes alike.
  `ReadAllDeviceIdentification` reports each FC43 page; `WriteRegisterBit` and
  `UpdateRegisterMask` report the read and the write. Filtering is up to the tap.
- Retries: only the attempt that returned the response is reported.
- Reported **before** the method validates the response: exception responses and
  responses the method then rejects (wrong byte count, wrong echo) are reported
  too. The method's returned error says whether the response was usable.
- Not reported: a request refused by `AllowedFunctionCodes`, a transport error
  or timeout, a response with another unit id or with a function code that is
  neither the request's nor its exception code.
- With no tap set, nothing is copied and no time is read.

```go
conf.PDUTap = modbus.PDUTapFunc(func(ctx context.Context, ex modbus.PDUExchange) {
    log.Printf("unit %d: % X -> % X", ex.UnitID, ex.Request, ex.Response)
})
```

### Example — Prometheus-style counters

```go
type promMetrics struct {
    requests  atomic.Uint64
    responses atomic.Uint64
    errors    atomic.Uint64
    timeouts  atomic.Uint64
}

func (m *promMetrics) OnRequest(uint8, uint8)                              { m.requests.Add(1) }
func (m *promMetrics) OnResponse(uint8, uint8, time.Duration)              { m.responses.Add(1) }
func (m *promMetrics) OnError(uint8, uint8, time.Duration, error)          { m.errors.Add(1) }
func (m *promMetrics) OnTimeout(uint8, uint8, time.Duration)               { m.timeouts.Add(1) }

conf.Metrics = &promMetrics{}
```

---

## 7. Retry policy

Control retry behaviour with the `RetryPolicy` field of `Config`.

```go
type RetryPolicy interface {
    // ShouldRetry is called after each failed attempt.
    // attempt is zero-based (0 = first failure).
    // Return (true, delay) to retry after delay, or (false, 0) to stop.
    ShouldRetry(attempt int, err error) (bool, time.Duration)
}
```

### Built-in policies

```go
// No retries (default when RetryPolicy is nil).
func NoRetry() RetryPolicy

// Exponential back-off with common settings.
// delay = base × 2^attempt, capped at maxDelay for every attempt number. Stops
// after maxAttempts retries.
// maxAttempts = 0 means unlimited (always pair with a context deadline).
func ExponentialBackoff(base, maxDelay time.Duration, maxAttempts int) RetryPolicy

// Full control via ExponentialBackoffConfig.
func NewExponentialBackoff(cfg ExponentialBackoffConfig) RetryPolicy

type ExponentialBackoffConfig struct {
    BaseDelay      time.Duration // default 100 ms
    MaxDelay       time.Duration // default 30 s
    MaxAttempts    int           // 0 = unlimited
    RetryOnTimeout bool          // default false: timeouts are not retried
    Jitter         Jitter        // default JitterNone: the delays above, exactly
}

type Jitter uint8

const (
    JitterNone  Jitter = iota // wait d exactly (the zero value)
    JitterFull                // wait a delay drawn uniformly from [0, d]
    JitterEqual               // wait d − d/2 plus a delay drawn uniformly from [0, d/2]
)
```

**Jitter.** Let `d` be `BaseDelay × 2^attempt`, capped at `MaxDelay`. `JitterNone`,
the zero value, waits `d` exactly, as every release before v1.16.0 did.
`JitterFull` and `JitterEqual` spread the retries of many clients that failed at
the same moment: the delay is drawn uniformly from `[0, d]` or from `[d − d/2, d]`.
Either way it never exceeds `MaxDelay`. A value other than these three waits as
`JitterNone`. The policy draws from its own source, `math/rand/v2`, which is safe
for concurrent use; a policy can be shared between clients. `ExponentialBackoff`
does not jitter.

**A `ShouldRetry` that does not return normally** is logged at error level with
its stack and counts as `(false, 0)`: the request is not retried and returns the
error of its attempt.

### Example

```go
// Retry up to 4 times with 200 ms → 400 ms → 800 ms → 1.6 s back-off.
conf.RetryPolicy = modbus.ExponentialBackoff(200*time.Millisecond, 5*time.Second, 4)

// Retry indefinitely (capped at 10 s between attempts), also retrying timeouts.
conf.RetryPolicy = modbus.NewExponentialBackoff(modbus.ExponentialBackoffConfig{
    BaseDelay:      500 * time.Millisecond,
    MaxDelay:       10 * time.Second,
    MaxAttempts:    0,
    RetryOnTimeout: true,
})

// Up to 5 retries, each after a random delay of at most 200 ms × 2^attempt
// (and at most 5 s): many clients that lost the same device do not all
// reconnect at once.
conf.RetryPolicy = modbus.NewExponentialBackoff(modbus.ExponentialBackoffConfig{
    BaseDelay:   200 * time.Millisecond,
    MaxDelay:    5 * time.Second,
    MaxAttempts: 5,
    Jitter:      modbus.JitterFull,
})
```

### Retryability

The built-in `ExponentialBackoff` policy only retries errors that are classified as
transient transport failures. The `IsRetryable(err, retryTimeout)` classifier (in the
`session` package, used internally) uses **positive classification**: only known
transient errors are retried. Unknown/unclassified errors are **not** retried, to
prevent hiding bugs or creating retry storms in production.

**Retried** (transient transport failures): `io.EOF`, `io.ErrUnexpectedEOF`, broken
pipe, connection reset, dial failures, `net.ErrClosed`, and (when `RetryOnTimeout` is
true) `ErrRequestTimedOut`.

**Never retried**: `context.Canceled`, `context.DeadlineExceeded`, `ErrClientNotOpen`,
`ErrFunctionCodeNotAllowed` (the request never reaches the retry loop),
`ErrConfigurationError`, `ErrProtocolError`, `ErrBadCRC`, `ErrBadLRC`, `ErrShortFrame`,
`ErrBadTransactionID`, `ErrBadUnitID`, `ErrUnknownProtocolID`, `ErrInvalidMBAPLength`,
`ErrUnexpectedParameters`, all Modbus exception responses (`*ExceptionError`), and
**unknown/unclassified errors**.

Custom `RetryPolicy` implementations may use different rules by inspecting the error
directly.

### Write operations and at-least-once delivery

Retries apply equally to read and write function codes. The classifier does **not**
inspect function code or distinguish read vs write.

If a request was written to the wire and the response is lost (for example a
connection drop after send, or a timeout when `RetryOnTimeout` is true), a retry
may deliver the write **at least once**. Prefer `RetryPolicy: nil` / `NoRetry()`
for non-idempotent writes, or use application-level idempotency. Timeouts are not
retried unless `RetryOnTimeout` is explicitly enabled.

On each retry the client automatically:
1. Closes the failed connection.
2. Sleeps for the policy-specified delay. `Close` and the cancellation of the
   request's context end the wait at once.
3. Dials a fresh connection before the next attempt. If that dial fails, the
   request fails with the error of its last attempt joined with the dial error;
   the client stays open and the next request dials again.

On a single connection other goroutines wait for their turn while a request is
being retried; they are never refused with `ErrClientNotOpen`.

When a connection pool is active (`MaxConns > 1`), a retry may use a different
underlying TCP connection. Metrics are request-level, not per-attempt — retries
are internal to the engine.

---

## 8. Connection pool

Enable a connection pool to allow concurrent goroutines to share a single
`*Client` without serialising on a single connection.

```go
client, _ := modbus.New(modbus.Config{
    URL:      "tcp://plc.local:502",
    MinConns: 2,   // pre-warm 2 connections during Open()
    MaxConns: 8,   // pool up to 8 concurrent connections
})
client.Open()
```

- Applies to all network transports except TLS (`tcp`, `udp`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`).
- Serial (`rtu`, `ascii`) always uses a single connection; pooling is silently ignored.
- When the pool is at capacity and all connections are in use, goroutines block
  until one is returned or discarded, until the context is cancelled, or until the
  pool is closed.
- Failed connections are discarded; a goroutine waiting for a connection, or the
  next request, dials the replacement.
- `Close()` wakes any goroutines blocked waiting for a connection
  (`ErrClientNotOpen`), lets the requests in flight finish within
  `Config.Timeout`, then closes all pool connections, idle and in use; the
  requests still running fail with `ErrClientNotOpen` and are counted in
  `ClientInfo.AbandonedRequests` (since v1.31.0).
- A dial of the pool is waited for at most `DialTimeout` (since v1.31.0): a
  request that stops waiting gives its slot back at once, and the connection
  the dial brings later is closed.

---

## 9. TLS helpers

```go
// LoadCertPool reads PEM-encoded certificates from filePath into a *x509.CertPool.
// Accepts files containing multiple concatenated certificates.
func LoadCertPool(filePath string) (*x509.CertPool, error)
```

```go
// Load a server certificate for NewServer
cert, err := tls.LoadX509KeyPair("server.crt", "server.key")
pool, err := modbus.LoadCertPool("client-ca.crt")

server, err := modbus.NewServer(&modbus.ServerConfig{
    URL:           "tcp+tls://[::]:802",
    TLSServerCert: &cert,
    TLSClientCAs:  pool,
}, handler)
```

---

## 10. Type constants

### `Parity`

Used in `Config.Parity` (serial RTU and ASCII only).

| Constant | Value | Description |
|---|---|---|
| `ParityNone` | 0 | No parity bit |
| `ParityEven` | 1 | Even parity |
| `ParityOdd` | 2 | Odd parity |

### `Endianness` and `WordOrder`

`Endianness` (`BigEndian`, `LittleEndian`) and `WordOrder` (`HighWordFirst`, `LowWordFirst`) are type constants used when mapping layout names (e.g. in CLI or descriptor tooling) to `RegisterLayout`. Byte and word order for typed read/write are defined by the codec’s `RegisterLayout`, not by client-wide state.

### Read limits

| Constant | Value | Meaning |
|---|---|---|
| `MaxReadCoils` | 2000 | Most coils or discrete inputs one FC01/FC02 request reads |
| `MaxReadRegisters` | 125 | Most registers one FC03/FC04 request reads |

### `RegType`

Distinguishes holding from input registers on read calls.

| Constant | Function code |
|---|---|
| `HoldingRegister` | FC03 (read) / FC06, FC16 (write) |
| `InputRegister` | FC04 (read only) |

### `FunctionCode` and `ExceptionCode`

Protocol function and exception codes are strongly typed. Use `FunctionCode` and
`ExceptionCode` (and the exported constants below) instead of raw bytes when
inspecting `ExceptionError` or implementing metrics.

**Exported function code constants:** `FCReadCoils`, `FCReadDiscreteInputs`,
`FCReadHoldingRegisters`, `FCReadInputRegisters`, `FCWriteSingleCoil`,
`FCWriteSingleRegister`, `FCWriteMultipleCoils`, `FCWriteMultipleRegisters`,
`FCDiagnostics`, `FCReportServerID`, `FCReadFileRecord`, `FCWriteFileRecord`,
`FCMaskWriteRegister`, `FCReadWriteMultipleRegs`, `FCReadFIFOQueue`,
`FCEncapsulatedInterface`.

**MEI type (FC43):** `MEIReadDeviceIdentification`.

**FunctionCode helpers:** `IsException()` (MSB set), `Base()` (strip exception bit), `String()` (e.g. `"Read Holding Registers (0x03)"` or `"Read Holding Registers Exception (0x83)"`), `Valid()` (known FC after stripping exception bit), `KnownFunctionCodes()` (slice of base FCs), `ParseFunctionCode(byte)` (validate raw byte, return `FunctionCode` or error).

**ExceptionCode helpers:** `String()` (e.g. `"Illegal Data Address (0x02)"`), `ToError()` (sentinel or `fmt.Errorf` for unknown).

**ExceptionError:** `Error()` returns a readable message like `"Read Holding Registers (0x03): Illegal Data Address (0x02)"` using the above `String()` methods.

### SunSpec constants

The `sunspec` subpackage exports the constants for SunSpec marker detection, end-of-chain detection, and default probe addresses. These allow callers that process raw register data to use the canonical values without duplication.

| Constant | Type | Value | Description |
|---|---|---|---|
| `sunspec.MarkerReg0` | `uint16` | `0x5375` | First register of "SunS" marker (`'S'<<8 \| 'u'`) |
| `sunspec.MarkerReg1` | `uint16` | `0x6E53` | Second register of "SunS" marker (`'n'<<8 \| 'S'`) |
| `sunspec.EndModelID` | `uint16` | `0xFFFF` | Model ID indicating end of SunSpec model chain |
| `sunspec.EndModelLength` | `uint16` | `0` | Model length for end-of-chain sentinel |

| Variable | Type | Value | Description |
|---|---|---|---|
| `sunspec.DefaultBaseAddresses` | `[]uint16` | `{0, 40000, 50000, 1, 39999, 40001, 49999, 50001}` | Default candidate base addresses for SunSpec probe |

---

## 11. Codec API

The codec API provides typed register read/write with explicit layout. Transport remains register-native; codecs own interpretation. All codec instances are fixed-width (parameterized at construction).

For a **list and description of all built-in codecs** (numeric, text, bytes, network) with constructors, layouts, and stable IDs, see **[CODECS.md](CODECS.md)**.

### 11.1 RegisterLayout and common layouts

`RegisterLayout` describes how bytes of a multi-register value are permuted across Modbus registers. Positions are 1-based: 1 = least-significant byte, highest = most-significant byte. Layouts are immutable.

```go
func NewRegisterLayout(registerCount uint16, positions ...uint8) (RegisterLayout, error)
func MustNewRegisterLayout(registerCount uint16, positions ...uint8) RegisterLayout
func (l RegisterLayout) RegisterCount() uint16
func (l RegisterLayout) BytePositions() []uint8  // copy; do not mutate
func (l RegisterLayout) String() string          // e.g. "4321", "21436587"
```

**Common layout variables (fully explicit byte-position notation):**

| Name | Registers | Typical use |
|------|-----------|--------------|
| `Layout16_21`, `Layout16_12` | 1 | 16-bit byte order |
| `Layout32_4321`, `Layout32_3412`, `Layout32_2143`, `Layout32_1234` | 2 | 32-bit (four canonical variants) |
| `Layout48_654321`, `Layout48_563412`, `Layout48_214365`, `Layout48_123456` | 3 | 48-bit (four variants) |
| `Layout64_87654321`, `Layout64_78563412`, `Layout64_21436587`, `Layout64_12345678` | 4 | 64-bit (four variants) |

`ErrInvalidLayout` is returned when positions are invalid (wrong length, duplicate, or out of range).

### 11.2 Codec interfaces

```go
type RegisterSpec struct { Count uint16 }
type ByteSpec struct { Count uint16 }

type Decoder[T any] interface {
    ID() string
    Name() string
    RegisterSpec() RegisterSpec
    ByteSpec() ByteSpec
    DecodeRegisters(regs []uint16) (T, error)
}

type Encoder[T any] interface {
    ID() string
    Name() string
    RegisterSpec() RegisterSpec
    ByteSpec() ByteSpec
    EncodeRegisters(value T) ([]uint16, error)
}

type Codec[T any] interface {
    Decoder[T]
    Encoder[T]
}
```

`ID()` is stable for discovery and tests; `Name()` is human-readable.

### 11.3 Transport: codec.ReadFromClient, codec.WriteToClient

These live in the `codec` subpackage (`import "github.com/otfabric/go-modbus/codec"`). They are **package-level** generic functions (Go methods cannot have type parameters). They accept a `codec.RegisterReader` / `codec.RegisterWriter` interface — `*modbus.Client` satisfies both. Wire order is big-endian per register; layout is defined by the codec.

```text
// codec.RegisterReader / codec.RegisterWriter interfaces:
type RegisterReader interface {
    ReadRegisters(ctx context.Context, unitID uint8, addr uint16, quantity uint16, regType RegType) ([]uint16, error)
}
type RegisterWriter interface {
    WriteRegisters(ctx context.Context, unitID uint8, addr uint16, values []uint16) error
}

func codec.ReadFromClient[T any](
    r RegisterReader,
    ctx context.Context,
    unitID uint8,
    addr uint16,
    regType RegType,
    dec Decoder[T],
) (T, error)

func codec.WriteToClient[T any](
    w RegisterWriter,
    ctx context.Context,
    unitID uint8,
    addr uint16,
    value T,
    enc Encoder[T],
) error
```

If `dec.RegisterSpec().Count == 0`, `ReadFromClient` returns a `*CodecRegisterCountError`.

**Convenience wrappers for uint32:**

```text
func codec.ReadUint32FromClient(r RegisterReader, ctx context.Context, unitID uint8, addr uint16, regType RegType, layout RegisterLayout) (uint32, error)
func codec.WriteUint32ToClient(w RegisterWriter, ctx context.Context, unitID uint8, addr uint16, v uint32, layout RegisterLayout) error
```

### 11.4 Offline helpers

For tests and tooling on raw register/byte data:

```go
func DecodeRegisters[T any](regs []uint16, codec Decoder[T]) (T, error)
func EncodeRegisters[T any](value T, codec Encoder[T]) ([]uint16, error)
func ValidateRegisterSpec(spec RegisterSpec, regs []uint16, codecID string) error
func ValidateByteSpec(spec ByteSpec, b []byte, codecID string) error
```

`ValidateRegisterSpec` returns `*CodecRegisterCountError` on mismatch; `ValidateByteSpec` returns `*CodecByteCountError`. Use `codec.ID()` for the `codecID` argument.

### 11.5 Codec constructors

**Numeric (layout required):** Each returns `(Codec[T], error)` or `Codec[T]` for `Must` variants.

```go
func NewUint16Codec(layout RegisterLayout) (Codec[uint16], error)
func MustNewUint16Codec(layout RegisterLayout) Codec[uint16]
func NewInt16Codec(layout RegisterLayout) (Codec[int16], error)
func MustNewInt16Codec(layout RegisterLayout) Codec[int16]
func NewUint32Codec(layout RegisterLayout) (Codec[uint32], error)
func MustNewUint32Codec(layout RegisterLayout) Codec[uint32]
func NewInt32Codec(layout RegisterLayout) (Codec[int32], error)
func MustNewInt32Codec(layout RegisterLayout) Codec[int32]
func NewUint48Codec(layout RegisterLayout) (Codec[uint64], error)
func MustNewUint48Codec(layout RegisterLayout) Codec[uint64]
func NewInt48Codec(layout RegisterLayout) (Codec[int64], error)
func MustNewInt48Codec(layout RegisterLayout) Codec[int64]
func NewUint64Codec(layout RegisterLayout) (Codec[uint64], error)
func MustNewUint64Codec(layout RegisterLayout) Codec[uint64]
func NewInt64Codec(layout RegisterLayout) (Codec[int64], error)
func MustNewInt64Codec(layout RegisterLayout) Codec[int64]
func NewFloat32Codec(layout RegisterLayout) (Codec[float32], error)
func MustNewFloat32Codec(layout RegisterLayout) Codec[float32]
func NewFloat64Codec(layout RegisterLayout) (Codec[float64], error)
func MustNewFloat64Codec(layout RegisterLayout) Codec[float64]
```

**Sign-magnitude 16-bit:** Special-purpose legacy encoding; one register; bit 15 = sign, bits 0–14 = magnitude. **Not two's complement.** Independent of `RegisterLayout`. Family `integer`, ID `int16_sign_magnitude`. See [CODECS.md](CODECS.md) for details.

```go
func NewInt16SignMagnitudeCodec() Codec[int16]
```

**Decimal limb (M10k) — family `decimal_limb`:** Each register holds one base-10000 limb. Unsigned: limbs 0..9999. Signed: only the **most-significant limb** is signed (−9999..9999); others 0..9999; MS limb is `int16(reg)` on wire. Order is given by **DecimalLimbOrder**. Schneider: low_to_high ↔ 2143, 21-65, 21-87; high_to_low ↔ 4321, 65-21, 87-21.

```go
type DecimalLimbOrder uint8
const (
    DecimalLimbLowToHigh  DecimalLimbOrder = 1  // first reg = LSB limb
    DecimalLimbHighToLow DecimalLimbOrder = 2  // first reg = MSB limb
)
func (DecimalLimbOrder) String() string  // "low_to_high" | "high_to_low" | "unknown"

func NewUint32M10kCodec(order DecimalLimbOrder) (Codec[uint32], error)
func MustNewUint32M10kCodec(order DecimalLimbOrder) Codec[uint32]
func NewInt32M10kCodec(order DecimalLimbOrder) (Codec[int32], error)
func MustNewInt32M10kCodec(order DecimalLimbOrder) Codec[int32]
func NewUint48M10kCodec(order DecimalLimbOrder) (Codec[uint64], error)
func MustNewUint48M10kCodec(order DecimalLimbOrder) Codec[uint64]
func NewInt48M10kCodec(order DecimalLimbOrder) (Codec[int64], error)
func MustNewInt48M10kCodec(order DecimalLimbOrder) Codec[int64]
func NewUint64M10kCodec(order DecimalLimbOrder) (Codec[uint64], error)
func MustNewUint64M10kCodec(order DecimalLimbOrder) Codec[uint64]
func NewInt64M10kCodec(order DecimalLimbOrder) (Codec[int64], error)
func MustNewInt64M10kCodec(order DecimalLimbOrder) Codec[int64]
```

Stable IDs: `uint32_m10k/order:low_to_high`, `uint32_m10k/order:high_to_low`, `int32_m10k/order:...`, and similarly for 48/64.

**Text (register count = width in registers, 1 to 32767):** a constructor returns an error wrapping `ErrCodecValue` for 0 and for more than 32767 registers, whose byte count (two per register) would not fit `ByteSpec.Count`.

```go
func NewAsciiCodec(registerCount uint16) (Codec[string], error)
func NewAsciiFixedCodec(registerCount uint16) (Codec[string], error)
func NewAsciiReverseCodec(registerCount uint16) (Codec[string], error)
func NewUTF16BECodec(registerCount uint16) (Codec[string], error)
func NewUTF16LECodec(registerCount uint16) (Codec[string], error)
func NewBCDCodec(registerCount uint16) (Codec[string], error)
func NewPackedBCDCodec(registerCount uint16) (Codec[string], error)
func NewSignedPackedBCDCodec(registerCount uint16) (Codec[string], error)
func NewPackedBCDReverseCodec(registerCount uint16) (Codec[string], error)
```

UTF-16: full width preserved on decode; embedded NULs survive; encode right-pads with NUL. Signed packed BCD: decode accepts trailing nibble 0xC/0xD/0xF = negative; encode uses 0xC only for negative. See [CODECS.md](CODECS.md) for full contracts.

**Bytes and network (fixed size or byte count):** `NewBytesCodec` and `NewUint8SliceCodec` require **even** byte count (register-backed). IPv6 codec rejects IPv4 addresses.

```go
func NewBytesCodec(byteCount uint16) (Codec[[]byte], error)
func NewUint8SliceCodec(byteCount uint16) (Codec[[]uint8], error)
func NewIPAddrCodec() Codec[net.IP]
func NewIPv6AddrCodec() Codec[net.IP]
func NewEUI48Codec() Codec[net.HardwareAddr]
func NewEUI64Codec() Codec[net.HardwareAddr]
```

**Time codecs — family `time`, value kind `time`:** Epoch (seconds since 2000-01-01 UTC), calendar YMDhms (6 registers), and IEC 60870-5 CP56Time2a (4 registers, 7 bytes). Unspecified-timezone codecs use UTC as the canonical interpretation for deterministic behaviour. See [CODECS.md § 5 Time codecs](CODECS.md#5-time-codecs).

```go
func NewDateTime2S2000Codec() Codec[time.Time]   // 2 regs, uint32 seconds since 2000
func NewDateTime3S2000Codec() Codec[time.Time]   // 3 regs, 48-bit seconds since 2000
func NewDateTimeYMDhmsUTCCodec() Codec[time.Time]   // 6 regs: Y,M,D,h,m,s (UTC)
func NewDateTimeYMDhmsLocalCodec() Codec[time.Time] // 6 regs (local time)
func NewDateTimeYMDhmsCodec() Codec[time.Time]      // 6 regs naive Y/M/D/h/m/s; library interprets in UTC
func NewDateTimeIEC870UTCCodec() Codec[time.Time]   // 4 regs CP56Time2a (UTC)
func NewDateTimeIEC870LocalCodec() Codec[time.Time] // 4 regs CP56Time2a (local)
func NewDateTimeIEC870Codec() Codec[time.Time]      // 4 regs CP56Time2a; timezone-unspecified, library interprets in UTC
```

Stable IDs: `datetime2_s2000`, `datetime3_s2000`, `datetime_ymdhms_utc`, `datetime_ymdhms_local`, `datetime_ymdhms`, `datetime_iec870_utc`, `datetime_iec870_local`, `datetime_iec870`.

### 11.6 Discovery (registry)

Descriptors are derived from the registration table; returned descriptors are deep-copied. Discovery exposes a **curated subset** of widths (e.g. text/UTF-16: 1, 2, 3, 4, 6, 8, 12, 16, 20, 32, 48, 64 registers; bytes: 2, 4, 6, 8, 10, 12, 14, 16, 20, 24, 32, 48, 64 bytes). Constructors accept any valid width; not every width appears in the registry.

```go
type CodecDescriptor struct {
    ID           string
    Name         string
    Family       CodecFamily
    ValueKind    CodecValueKind
    RegisterSpec RegisterSpec
    ByteSpec     ByteSpec
    Layouts      []RegisterLayoutDescriptor  // nil for layout-less codecs
}

type CodecCandidate struct {
    CodecID    string
    LayoutName string
}

type CodecQuery struct {
    RegisterCount uint16
    ByteCount     uint16
    Family        CodecFamily
    ValueKind     CodecValueKind
}

func AvailableCodecDescriptors() []CodecDescriptor
func CodecDescriptorsForRegisterCount(count uint16) []CodecDescriptor
func CodecDescriptorsForByteCount(count uint16) []CodecDescriptor
func CodecDescriptorByID(id string) (CodecDescriptor, bool)
func CodecCandidatesForRegisterCount(count uint16) []CodecCandidate
func CodecCandidatesForByteCount(count uint16) []CodecCandidate
func FindCodecDescriptors(q CodecQuery) []CodecDescriptor
```

`CodecFamily` and `CodecValueKind` have `String()` methods. `CodecCandidate.CodecID` equals the corresponding `CodecDescriptor.ID`.

### 11.7 Codec errors (summary)

All codec error sentinels and typed errors live in the `codec` subpackage. Sentinels: `codec.ErrCodecRegisterCount`, `codec.ErrCodecLayout`, `codec.ErrCodecValue`, `codec.ErrCodecByteCount`, `codec.ErrUnknownCodec`, `codec.ErrEncodingError`. Typed: `*codec.CodecRegisterCountError`, `*codec.CodecLayoutError`, `*codec.CodecByteCountError`, `*codec.CodecValueError`; all implement `Unwrap()` to the appropriate sentinel. See [§ 4](#4-errors).

### 11.8 Runtime codec API

For CLI tools, descriptor-driven workflows, and batch decode plans the library provides **type-erased** runtime codec interfaces. They do not replace typed `Codec[T]`; use them when the concrete type is not known at compile time.

**Interfaces:**

```go
type RuntimeDecoder interface {
    ID() string
    Name() string
    RegisterSpec() RegisterSpec
    ByteSpec() ByteSpec
    ValueKind() CodecValueKind
    DecodeRegistersAny(regs []uint16) (any, error)
}

type RuntimeEncoder interface {
    ID() string
    Name() string
    RegisterSpec() RegisterSpec
    ByteSpec() ByteSpec
    ValueKind() CodecValueKind
    EncodeRegistersAny(value any) ([]uint16, error)
}

type RuntimeCodec interface {
    RuntimeDecoder
    RuntimeEncoder
}
```

**Adapters** — wrap typed codecs as runtime interfaces:

```go
func AsRuntimeDecoder[T any](d Decoder[T], kind CodecValueKind) RuntimeDecoder
func AsRuntimeEncoder[T any](e Encoder[T], kind CodecValueKind) RuntimeEncoder
func AsRuntimeCodec[T any](c Codec[T], kind CodecValueKind) RuntimeCodec
```

**Package-level offline helpers** (work on `[]uint16`; do not use transport):

```go
func DecodeRegistersAny(regs []uint16, codec RuntimeDecoder) (any, error)
func EncodeRegistersAny(value any, codec RuntimeEncoder) ([]uint16, error)
```

`EncodeRegistersAny` returns a `*CodecValueError` if the value type does not match the codec; it does not panic.

### 11.9 Runtime registry and discovery

Instantiate a `RuntimeCodec` from a descriptor or a stable ID (e.g. from discovery or CLI). All built-in descriptors can be instantiated; discovery returns only codecs that are valid for the given width.

```go
func RuntimeCodecFromDescriptor(desc CodecDescriptor) (RuntimeCodec, error)
func RuntimeCodecByID(id string) (RuntimeCodec, bool, error)
func MustRuntimeCodecByID(id string) RuntimeCodec  // panics if id unknown

func RuntimeCodecsForRegisterCount(count uint16) ([]RuntimeCodec, error)
func RuntimeCodecsForByteCount(count uint16) ([]RuntimeCodec, error)
func FindRuntimeCodecs(q CodecQuery) ([]RuntimeCodec, error)
```

IDs follow the same scheme as descriptors (e.g. `uint32/layout:4321`, `ascii/registers:4`, `ip_addr`). `RuntimeCodecsForRegisterCount` and `RuntimeCodecsForByteCount` return only codecs whose register/byte count matches; `FindRuntimeCodecs` filters by `CodecQuery` and returns instantiated runtime codecs.

### 11.10 Runtime transport and descriptor helpers

**Client-bound** (perform a Modbus read or write using a runtime codec, in the `codec` subpackage):

```text
func codec.ReadRuntimeFromClient(r RegisterReader, ctx context.Context, unitID uint8, addr uint16, regType RegType, dec RuntimeDecoder) (any, error)
func codec.WriteRuntimeToClient(w RegisterWriter, ctx context.Context, unitID uint8, addr uint16, value any, enc RuntimeEncoder) error
```

**Offline** (decode/encode using a descriptor only; useful when you have a descriptor from discovery but no codec instance):

```text
func codec.DecodeWithDescriptor(regs []uint16, desc CodecDescriptor) (any, error)
func codec.EncodeWithDescriptor(value any, desc CodecDescriptor) ([]uint16, error)
```

These instantiate a runtime codec from the descriptor internally. Type mismatch on encode returns `*CodecValueError`.

### 11.11 Batch decode plan

Read one register window (single Modbus request) and decode multiple fields with different codecs. Useful for device maps and CLI “read block” commands.

**Types:**

```go
type ReadWindow struct {
    Addr     uint16
    Quantity uint16
    RegType  RegType
}

type RuntimeDecodeItem struct {
    Name     string
    Offset   uint16        // register offset within the window
    Codec    RuntimeDecoder
    Metadata map[string]any
}

type RuntimeDecodePlan struct {
    Window ReadWindow
    Items  []RuntimeDecodeItem
}

type RuntimeDecodedValue struct {
    Name          string
    CodecID       string
    ValueKind     CodecValueKind
    Offset        uint16
    RegisterCount uint16
    Value         any
    Error         error
}

type RuntimeDecodeResult struct {
    Addr      uint16
    Quantity  uint16
    RegType   RegType
    Registers []uint16
    Values    []RuntimeDecodedValue
}
```

**Validation and execution:**

```go
func ValidateRuntimeDecodePlan(plan RuntimeDecodePlan) error
func ExecuteRuntimeDecodePlan(mc *Client, ctx context.Context, unitID uint8, plan RuntimeDecodePlan) (*RuntimeDecodeResult, error)
func ExecuteRuntimeDecodePlanOffline(regs []uint16, plan RuntimeDecodePlan) (*RuntimeDecodeResult, error)
```

`ValidateRuntimeDecodePlan` returns a `*RuntimePlanValidationError` when the window is invalid (quantity not 1–125, address overflow), items have empty or duplicate names, a codec is nil, or an item’s offset and register count would extend past the window. The executors perform one read (or use the provided slice) and decode each item; per-item decode failures are recorded in `RuntimeDecodedValue.Error` and do not abort the whole plan.

For a batch of reads over several windows, bit reads included, see [§ 12](#12-batch-reads-package-batch).

---

## 12. Batch reads (package `batch`)

```go
import "github.com/otfabric/go-modbus/batch"
```

Package `batch` plans a set of named reads and executes them: it validates them, groups them into windows, the read requests that cover them, and reads the windows one after another. It generalizes the single-window [batch decode plan](#1111-batch-decode-plan) to many windows, several unit IDs and all four read function codes. A batch is planned once and has no timers, background goroutines or caches.

```go
type Item struct {
    Name   string
    UnitID uint8
    FC     FunctionCode          // FCReadCoils, FCReadDiscreteInputs, FCReadHoldingRegisters or FCReadInputRegisters
    Addr   uint16
    Count  uint16                // registers or bits; 0 = Codec.RegisterSpec().Count
    Codec  codec.RuntimeDecoder  // register reads only; nil = raw registers or bits
}

type Options struct {
    MaxGap       uint16     // unrequested registers/bits a window may span between items; 0 = none
    MaxRegisters uint16     // register window limit, 1..125; 0 = MaxReadRegisters
    MaxBits      uint16     // bit window limit, 1..2000; 0 = MaxReadCoils
    Boundaries   []Boundary // addresses no window may span

    ContinueOnTransportError bool // Execute: go on after a transport error instead of stopping
}

type Boundary struct {
    UnitID uint8
    FC     FunctionCode
    Addr   uint16 // no window holds both Addr-1 and Addr
}

func Compile(items []Item, opts Options) (*Plan, error)

func (p *Plan) Items() []Item
func (p *Plan) Windows() []Window
func (p *Plan) FunctionCodes() []FunctionCode
func (p *Plan) Stats() Stats
func (p *Plan) Decode(data []WindowData) (*Result, error)
func (p *Plan) Execute(ctx context.Context, r Reader) (*Result, error)

// Reader is satisfied by *modbus.Client.
type Reader interface {
    ReadRegisters(ctx context.Context, unitID uint8, addr, quantity uint16, regType RegType) ([]uint16, error)
    ReadCoils(ctx context.Context, unitID uint8, addr, quantity uint16) ([]bool, error)
    ReadDiscreteInputs(ctx context.Context, unitID uint8, addr, quantity uint16) ([]bool, error)
}
```

**Planning.** `Compile` groups items by unit ID and function code and never merges different ones. Within a group it sweeps items in address order. An item joins the current window when it starts at most `MaxGap` addresses after the window's end, the merged window stays within the limit, and no boundary falls inside it. Contiguous, overlapping and duplicate items therefore share a window; with the default `MaxGap` of 0, no unrequested address is read. An item larger than the limit gets consecutive windows of its own. Windows are ordered by unit ID, function code and address, so the plan does not depend on the order of the items.

`Compile` returns a `*ValidationError` (`Item`, `Index`, `Reason`) for an empty or duplicate name, a function code other than FC01–FC04, a codec on a bit read, a codec whose register count differs from `Count`, a zero count, a range past `0xFFFF`, an item that spans a boundary, or a limit above the protocol's.

**Inspection.** A `Plan` is immutable and safe for concurrent use; its accessors return copies. `Windows` lists the requests (`UnitID`, `FC`, `Addr`, `Count`, the indexes of the `Items` served, and `Gap`, the registers or bits read that no item asked for). `Stats` counts requests, registers and bits, and request and response PDU bytes. `FunctionCodes` lists the codes the plan uses, for `Config.AllowedFunctionCodes`.

**Execution.** `Execute` reads the windows in plan order, one request after another on the calling goroutine, through the client's own read methods: each window is one ordinary request, with the client's timeout, retry policy, metrics and connection handling. It adds no retries, connections or goroutines of its own, and keeps no state between calls, so one plan may be executed repeatedly and from several goroutines. The windows are not an atomic snapshot: each `WindowResult` carries the `Started` and `Finished` time of its request, and `Result` those of the batch.

What a failed window does to the rest of the batch depends on the error:

| Error of a window | That window | Remaining windows |
|---|---|---|
| Modbus exception (`*ExceptionError`, gateway exceptions included) | `Failed` | read |
| Refused by `Config.AllowedFunctionCodes` (`ErrFunctionCodeNotAllowed`); nothing is sent | `Failed` | read |
| Timeout, lost connection, protocol error, wrong number of values | `Failed` | `NotAttempted`; read with `ContinueOnTransportError` |
| Context cancelled or expired, before or during the window | `Failed` if in flight | `NotAttempted`, always |

The context is checked before each window and cancels the request in flight. A window that was not attempted has an `Err` wrapping both `ErrNotAttempted` and the reason the batch stopped.

`Execute` returns a nil error only when every window is `OK`; an item whose codec rejects its registers is `DecodeFailed` and does not change that. Otherwise it returns the complete result **and** an `*ExecError`:

```go
type ExecError struct {
    Failed, NotAttempted, Total int // window counts
    First error                     // error of the first Failed window
    Stop  error                     // why the remaining windows were not attempted; nil if all were
}
```

`errors.Is(err, batch.ErrIncomplete)` matches any `*ExecError`, and `errors.Is` also matches `First` and `Stop`: `errors.Is(err, modbus.ErrIllegalDataAddress)`, `errors.Is(err, context.Canceled)`. A nil `Reader` returns a nil result and a `*ValidationError`.

**Results.** `Execute` and `Decode` return the same `Result`. `Decode` builds it from the data of each window (`WindowData`: `Registers` or `Bits`, or `Err`), for captures and tests. Every window and item gets a `State`:

| State | Window | Item |
|---|---|---|
| `OK` | read | read and, with a codec, decoded into `Value` |
| `Failed` | the request failed (`Err`) | a window serving it failed; `Err` is a `*WindowError` |
| `DecodeFailed` | — | read, but the codec rejected the registers; `Err` is the codec's |
| `NotAttempted` | not read (`Err` wraps `ErrNotAttempted`) | a window serving it was not read |

`NotAttempted` is the zero value. `Result.Items` follows the order of the items given to `Compile`. An item read in several windows keeps the part read before the first window that is not `OK`. A window's data must hold exactly its count of registers or bits; `Decode` returns a `*ValidationError` otherwise.

x, UnitID: 1, FC: modbus.FCReadHoldingRegisters, Addr: 100, Codec: f32},
    {Name: "energy", UnitID: 1, FC: modbus.FCReadHoldingRegisters, Addr: 102, Codec: u32},
    {Name: "alarms", UnitID: 1, FC: modbus.FCReadCoils, Addr: 0, Count: 32},
}, batch.Options{})
if err != nil {
    return err // a configuration error, before any I/O
}
// Two windows: coils 0-31, and holding registers 100-103 for power and energy.
for _, w := range plan.Windows() {
    fmt.Println(w.UnitID, w.FC, w.Addr, w.Count)
}
```

Executing it, and using the partial result of an incomplete batch:

```go
res, err := plan.Execute(ctx, client)
if err != nil && !errors.Is(err, batch.ErrIncomplete) {
    return err // a nil client
}
for _, it := range res.Items {
    switch it.State {
    case batch.OK:
        fmt.Println(it.Name, it.Value, it.Registers, it.Bits)
    default:
        fmt.Println(it.Name, it.State, it.Err)
    }
}
```

---

## 13. Ownership of slices

Who may keep or change a slice that crosses the API. **Owned** means the receiver
has storage of its own and may keep and change it. **Borrowed** means the receiver
may read it until the stated point and must copy what it keeps.

### Client

| Data | Mode | Notes |
|---|---|---|
| Slices returned by a client method: `[]bool`, `[]uint16`, `[]byte`, `[][]uint16` of `ReadFileRecords`, `DeviceIdentification.Objects`, `CommEventLogResponse.Events`, `DiagnosticResponse.Data`, `ReportServerIDResponse.Data` | owned by the caller | The client keeps no reference: changing a result does not change a later one |
| Slices passed to a client method: `values` of the writes, `data` of `Diagnostics`, `requests` and `records` of the file functions | borrowed until the method returns | Encoded into the request before the method returns; not kept |
| `PDUExchange.Request`, `PDUExchange.Response` given to a `PDUTap` | owned by the tap | Copies, made only when a tap is set |
| `Config.AllowedFunctionCodes` | copied by `New` | Changing the slice afterwards has no effect |

### Server

| Data | Mode | Notes |
|---|---|---|
| Slices in a handler request: `CoilsRequest.Args`, `HoldingRegistersRequest.Args`, `ReadWriteRegistersRequest.WriteValues`, `DiagnosticsRequest.Data`, `ReadFileRecordsRequest.Requests`, `WriteFileRecordsRequest.Records` and each record's `Data` | owned by the handler | Made for that call; the server does not read or reuse them afterwards, so a handler may keep them |
| Slices and response structs returned by a handler: `[]bool`, `[]uint16`, `[]byte`, `[][]uint16`, `*CommEventLogResponse`, `*CommEventCounterResponse`, `*DeviceIdentificationResponse` | borrowed by the server until the response is encoded | Read after the handler has returned, on the goroutine of that connection, before the next request of that connection is dispatched; never written to and not kept. Other connections run their handlers meanwhile: return a copy of state they can change |
| `ServerPDUExchange.Request`, `ServerPDUExchange.Response` given to a `ServerPDUTap` | owned by the tap | Copies, made only when a tap is set: changing them does not change what the server sends |

A handler that serves a table shared between connections therefore copies under
its lock:

```go
func (h *handler) HandleHoldingRegisters(ctx context.Context, req *modbus.HoldingRegistersRequest) ([]uint16, error) {
    h.mu.Lock()
    defer h.mu.Unlock()
    if req.IsWrite {
        copy(h.regs[req.Addr:], req.Args)
        return nil, nil
    }
    // Not h.regs[req.Addr:end]: the server would read it after the unlock.
    return slices.Clone(h.regs[req.Addr : req.Addr+req.Quantity]), nil
}
```

### Codecs and batch

| Data | Mode | Notes |
|---|---|---|
| `RegisterLayout.BytePositions()` | owned by the caller | A copy |
| Registers passed to a codec's `DecodeRegisters`; values passed to `EncodeRegisters` | borrowed for the call | Results are new slices |
| `batch.Result` and its items | owned by the caller | The slices of one `Result` may share storage with each other ([§ 12](#12-batch-reads-package-batch)) |

The tests are in `ownership_test.go`; `TestPDUTap_ContextAndOwnership` and
`TestAllowedFunctionCodes_CopiedAndGrouped` cover the tap and the allow-list.
