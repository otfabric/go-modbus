# Architecture

This document describes the package structure of the modbus library
and the ownership rules that govern it.

## Package layout

```
github.com/otfabric/go-modbus          # public API — client, server, protocol types
├── batch/                           # public batch reads (planning, sequential execution, results)
├── codec/                           # public codec package (numeric, text, time, …)
├── sunspec/                         # public SunSpec detection and discovery
├── internal/
│   ├── adu/                         # ADU framing: MBAP, RTU CRC, ASCII LRC, wire encoding
│   ├── transport/                   # concrete transports: TCP, RTU, ASCII
│   ├── session/                     # execution engine: pool, retry, request dispatch
│   ├── protocol/                    # protocol constants, function codes, error sentinels
│   ├── benchserver/                 # benchmark server: delay per request, request and byte counts
│   └── logging/                     # prefixed logger adapter
├── cmd/                             # CLI client (main, parse, ops, render, scan)
└── examples/
```

## Dependency graph

```
internal/adu
    ↑
internal/transport
    ↑
internal/session
    ↑
modbus (root)

modbus (root), codec ← batch
modbus (root)       ← internal/benchserver (benchmarks only)

internal/protocol ← modbus, codec, sunspec
internal/adu      ← codec, sunspec (byte helpers)
internal/logging  ← modbus, internal/session
```

**Forbidden imports:**

- `internal/transport` must not import `codec`
- `sunspec` must not import `internal/transport`
- `codec` must not import `internal/transport` or `internal/session`
- The root package must not import `batch` or `internal/benchserver`; `batch` uses the public API only

## Ownership rules

Each subsystem has a **single owner** package.

| Subsystem | Owner | Notes |
|---|---|---|
| ADU framing & wire encoding | `internal/adu` | Leaf package — no internal deps |
| TCP / RTU / ASCII transports | `internal/transport` | |
| Connection pool, retry, execute | `internal/session` | |
| Codecs (numeric, text, time, …) | `codec/` | Public subpackage. The root package imports it for `RuntimeDecodePlan` and has no aliases of its types |
| SunSpec discovery | `sunspec/` | Public subpackage. The root package does not import it; it only re-exports the two SunSpec error sentinels from `internal/protocol` |
| Batch-read planning | `batch/` | Public subpackage; plans, executes sequentially and decodes; no scheduling, caching or goroutines |
| Protocol constants & errors | `internal/protocol` | Root re-exports via type aliases |
| Logging | `internal/logging` | |
| Client/server protocol API | `modbus` (root) | Uses `adu.Request`/`adu.Response` internally |

## Client architecture

`Client` is split across focused files:

| File | Concern |
|---|---|
| `client.go` | Struct, config, lifecycle (Open/Close), dialling (`Config.Dialer` or `net.Dialer`, TLS handshake) |
| `client_exec.go` | Request execution, metrics |
| `client_bits.go` | Coil and discrete input operations |
| `client_registers.go` | Register read/write operations |
| `client_device_id.go` | Device identification (FC43) |
| `client_diagnostics.go` | Diagnostics (FC08) |
| `client_file.go` | File records (FC20/FC21) |

The server is split the same way:

| File | Concern |
|---|---|
| `server.go` | Struct, config, lifecycle, the handler interfaces for the data model and FC07/0B/0C |
| `server_transport.go` | Accept loop, admission, per-connection loop (`serveConn`), dispatch by function code, exceptions, metrics |
| `tcp_transport.go` | The framing of a connection by scheme (`newServerStream`): MBAP, RTU or ASCII |
| `server_line.go` | The serving loop of a serial line (`rtu`, `ascii`) |
| `server_datagram.go` | The reader and bounded workers of a datagram server (`udp`, `rtuoverudp`) |
| `server_bits.go`, `server_registers.go` | FC01–06, FC15/16, FC22/23 |
| `server_device_id.go` | Device identification (FC43) |
| `server_functions.go` | FC08, FC17, FC20/21 and FC24 |

Every function code the client implements has a server handler; the e2e suite
enforces it (`TestE2E_EveryClientFunctionIsServed`, and on every other scheme
`TestE2E_ServerTransports_EveryClientFunction`).

The server reads requests through three shapes of transport, all dispatching
through `serveRequest`:

- **Connections** (`tcp`, `tcp+tls`, `rtuovertcp`, `asciiovertcp`): the accept
  loop, admission and `serveConn` are shared; only the reader differs, an
  `internal/transport.ServerStream` (`TCP` for MBAP, `RTUStream`,
  `ASCIIStream`). A reader goroutine per connection frames requests ahead of
  the serving loop (pipelining).
- **Serial lines** (`rtu`, `ascii`): one goroutine per run reads, serves and
  answers each request in turn (`serveLine`, over `RTU` or `ASCIILine`).
- **Datagrams** (`udp`, `rtuoverudp`): one goroutine reads the socket and runs
  no application code; it parses each datagram (`ParseMBAPDatagram`,
  `ParseRTUDatagram`) and hands it to a queue of 16 served by 16 worker
  goroutines. A full queue drops the request. Answers are written under one
  mutex, each with its own deadline.

Serial framings (every scheme but `tcp`, `tcp+tls` and `udp`) answer no
broadcast; the decision is made after `serveRequest`, so the handler and the
reports see the request. A frame for a unit outside `ServerConfig.UnitIDs` is dropped
before `serveRequest` (by the connection's reader, the serial line's loop or
the datagram reader), so nothing sees it. Every framing but `tcp` and
`tcp+tls` delimits its frames (`framesDelimited`): a malformed PDU there is
answered and the next frame read, never a reason to close.

### Locking model

The client mutex guards **only mutable state** (`clientState`: `engine`, which is nil
while the client is not open, and `lastResponseTransactionID`), not the entire request
lifecycle. `executeRequest` is self-locking: it snapshots the engine under the lock,
executes without holding it, and updates state under the lock on return.
`session.Engine` is the sole authority for request-level concurrency. No lock and no
turn is held while a `PDUTap` or a `ClientMetrics` outcome hook runs; `AttemptMetrics`
hooks run while the request holds its connection.

On the server, `Server.lock` guards `started`, the connection lists and the fields of
the current run; it is never held while a handler or a `ServerMetrics` hook runs, nor
while a client socket is closed (`Shutdown` copies the list under it and closes the
sockets after, the TLS ones concurrently, within its context; `CloseConnection` also closes
after unlocking). Each
`Start` creates a `serverRun` (stop context, listener, WaitGroup) that the accept loop,
the connection goroutines and the goroutines that deliver the accept loop's events of
that cycle are counted in (and the goroutine of a serial line, the reader and
the workers of a datagram server); `Shutdown` waits for that WaitGroup, which is why it cannot
be waited for from a handler or a hook. The accept loop runs no application code
(since v1.27.0): it gives a connection its slot and its goroutine, which asks
`AllowClient`, and hands the reports of its refusals and failed `Accept` calls to
one bounded queue (64 reports; more are dropped and counted as security events) and
their log entries to another (64 entries; more are dropped and counted). A goroutine
of the run delivers each queue in order; the one of the reports never calls the
`Logger` (since v1.34.0, OBS-R03; up to v1.33.x one queue and one goroutine carried
both, each entry before its report).

### Request/response flow

Client methods build `adu.Request` structs directly (no intermediate `pdu` type).
The `session.Engine` executes them on the transport and returns `adu.Response`.

### Dialling

`session.Config.Dial` takes a context. `Open` passes `context.Background()`;
a re-dial during a request (single connection or pool) passes the request's
context. `Client.dialSessionTransport` bounds it by the dial timeout and opens
the network connection through `Config.Dialer` (or `net.Dialer`); `tcp+tls`
then runs `tls.Client(...).HandshakeContext` under the same deadline. Serial
transports open their device and ignore the context.

## Codec architecture

All codec implementations live in the public `codec/` subpackage:

```go
import "github.com/otfabric/go-modbus/codec"

c, _ := codec.NewFloat32Codec(codec.Layout32_2143)
v, err := codec.DecodeRegisters(regs, c)
```

The root `modbus` package has no aliases of the codec types: import `codec` for them.

## SunSpec architecture

SunSpec detection and discovery live in the public `sunspec/` subpackage:

```go
import "github.com/otfabric/go-modbus/sunspec"

result, err := sunspec.Detect(ctx, reader, &sunspec.Options{...})
```

`sunspec` reads through its one-method `Reader` interface. `*modbus.Client` does not
implement it: an application adapts the client in a few lines, as
`examples/sunspec_detect` and [API.md § 2.8](API.md#28-sunspec-discovery) show.
