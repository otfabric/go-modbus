# Errors: otfabric/go-modbus

How go-modbus reports failures. Full sentinel lists and typed-error fields:
[API.md § 4](API.md#4-errors). Codec errors: [API.md § 4 Codec errors](API.md#codec-errors).

Modbus has two related but distinct failure surfaces, both returned as Go `error`:

1. **Library / transport errors** — configuration, parameters, framing, timeouts,
   connection failures (`*ConfigurationError`, `*ParameterError`, `*ProtocolError`,
   CRC/short-frame sentinels, `net`/`io` errors, …).
2. **Wire Modbus exceptions** — the peer answered with an exception PDU
   (`*ExceptionError` wrapping `ErrIllegalFunction`, `ErrIllegalDataAddress`, …).

Do not treat a protocol framing error the same as a device exception: the former
usually means a bad or unexpected response on the link; the latter is a well-formed
Modbus exception from the unit.

## Quick reference

| Situation | How it is reported |
|-----------|--------------------|
| Bad `Config` / `ServerConfig` | `*ConfigurationError` (`errors.Is` → `ErrConfigurationError`) |
| Invalid method arguments | `*ParameterError` (`errors.Is` → `ErrUnexpectedParameters`) |
| Request before `Open` / after `Close`, or interrupted by `Close` | `ErrClientNotOpen` (never while the client is open) |
| Request in flight when `Close` begins | its own outcome, when it ends within the drain's bound (`Config.Timeout`); a failure then also matches `ErrClientNotOpen`. One still running at the bound is abandoned: its connection is closed under it, it fails with `ErrClientNotOpen` (since v1.32.0 also when its response arrives before the connection is closed), and it is counted in `ClientInfo.AbandonedRequests`. Such a request was sent, and may have been executed by the device: unlike `ErrClientNotOpen` otherwise, this one does not mean that nothing was sent. A request waiting for the connection, a slot of the pool or a retry fails at once with `ErrClientNotOpen`. Since v1.31.0 (up to v1.30.0 `Close` ended the requests in flight at once) |
| Function code not in `Config.AllowedFunctionCodes` | error wrapping `ErrFunctionCodeNotAllowed` (`errors.Is`); nothing is sent, the client stays usable |
| Configured timeout, or context deadline expiring in flight | `ErrRequestTimedOut` |
| Context already cancelled or expired when the call starts | `ctx.Err()` (`context.Canceled` / `context.DeadlineExceeded`); nothing is sent |
| Context cancelled while the request is in flight | `context.Canceled` (`errors.Is`); returns promptly. A cancellation that arrives just before the request would be written is honoured before it is: nothing is sent |
| `Diagnostics` with data of odd length (the data field is N x 2 bytes, V1.1b3 section 6.8) | `*ParameterError` (`Method` `"Diagnostics"`, `Param` `"data"`; `errors.Is` → `ErrUnexpectedParameters`); nothing is sent. Since v1.20.0 |
| `ReadFileRecords` whose sub-requests ask for a response larger than the 0xF5-byte response data length (V1.1b3 section 6.14) | `*ParameterError` (`Method` `"ReadFileRecords"`, `Param` `"RecordLength"` for one sub-request, `"requests"` for the sum; `errors.Is` → `ErrUnexpectedParameters`); nothing is sent. Since v1.20.0 |
| Request that does not fit a frame (`Diagnostics` with more than 250 data bytes; every other method bounds its arguments) | `*ParameterError` (`Method` `"Diagnostics"`, `Param` `"data"`; `errors.Is` → `ErrUnexpectedParameters`), which also matches what v1.15.3 returned: `ErrInvalidMBAPLength` on `tcp`, `tcp+tls` and `udp`, `ErrProtocolError` on the serial framings (`rtu`, `ascii`, `rtuovertcp`, `rtuoverudp`, `asciiovertcp`); nothing is sent |
| Connection lost, refused or reset | stdlib error (`io.EOF`, `*net.OpError`, …); the next request reconnects |
| Dial or TLS handshake failed (default or `Config.Dialer`) | error starting `modbus: dial <network> <addr>:` or `modbus: tls handshake tcp <addr>:` (or `modbus: ` followed by a `*net.OpError` that already names the same dial), wrapping the cause (`errors.Is` / `errors.As` reach `*net.OpError` or the dialer's own error); `Timeout()` when the cause timed out |
| `Config.Dialer` returned neither a connection nor an error | dial error with the message `dialer returned no connection`; no sentinel |
| Serial port (`rtu`, `ascii`) refused by go-serial: an address that is not a Windows device name (unless `SerialUncheckedAddress`), or with `SerialVerifySettings` a setting the port did not take | go-serial's `*serial.ConfigError` (`errors.As`; `errors.Is` → `serial.ErrInvalidConfig`), from `Open`, `OpenContext` or the request that opens the port again; `Field` names the address or the setting, and nothing stays open |
| `OpenContext` whose context ended | `ctx.Err()` when it was done before the call; an error that matches `ctx.Err()` (`errors.Is`) when it ended during the dials, also matching the dial's own error when there was one; the client stays closed |
| Application code the library called did not return normally (a `Config.Dialer`, a method of its connection, the private key of `TLSClientCert`) | the error of that call: a dial error, or the error of the request or of `Close`, whose message says `… did not return normally: <value>`; no sentinel. A `RetryPolicy` that does not return normally stops the retries: the call returns its attempt's error |
| Request made from the client's own transport code while the client waits for it: from `Config.Dialer` with its context (or one derived from it), or from `GetClientCertificate` with its `CertificateRequestInfo.Context()` | `ErrReentrantRequest`, at once; nothing is sent. Since v1.29.0 (up to v1.28.0 such a request waited until its context ended) |
| Request made with another context from a re-dial's `Config.Dialer` or a `Dialer` connection's method | waits for the turn within its own context; the request it runs in ends at its own bound (`Config.DialTimeout`, or `Config.Timeout` plus 100 ms) and gives the turn up. Since v1.32.0 (from v1.29.0 to v1.31.0 `ErrReentrantRequest` at once, by goroutine identity) |
| A `Config.Dialer` connection whose `Read` or `Write` has not returned 100 ms after the deadline the request set (`Config.Timeout`, or its context's), or whose other method has not returned within `Config.Timeout` plus 100 ms | `ErrRequestTimedOut`; the connection is abandoned and the next request dials a new one. Since v1.30.0 (up to v1.29.0 the request waited until the method returned) |
| A request that needs a new connection while `MaxConns`+1 abandoned `Config.Dialer` connections (2 for a single connection) still run a method (`ClientInfo.AbandonedConns`) | `ErrRequestTimedOut`, at once, without dialling. Since v1.30.0 |
| A method of a `Config.Dialer` connection called `runtime.Goexit` | that method's error, and the request's, match `ErrCallbackExited`; the next request dials a new connection. Since v1.30.0 (up to v1.29.0 it ended the caller's goroutine) |
| A `Config.Dialer` connection abandoned while its `Write` still ran (the write has not returned 100 ms after the request's deadline, or the connection was closed under it) | an error matching both `ErrRequestTimedOut` and `ErrOutcomeUnknown`: the request may or may not reach the device, and the write may still be delivered after later requests (see [LIMITATIONS.md](LIMITATIONS.md#custom-dialer)). Since v1.31.0 (up to v1.30.0 the error matched `ErrRequestTimedOut` only) |
| `Config.Dialer` called `runtime.Goexit` during a re-dial, `Open` or a dial of the pool | the dial, and the request or `Open`, fail with an error matching `ErrCallbackExited`; the next request dials again. Since v1.31.0 (up to v1.30.0 such a re-dial stayed the client's one re-dial for good) |
| `Open`, or a dial of the pool, waiting for a `Config.Dialer` that has not returned at `Config.DialTimeout` | an error matching `ErrRequestTimedOut`, `os.ErrDeadlineExceeded` and `context.DeadlineExceeded`, a `net.Error` whose `Timeout` is true; the dial goes on, and a connection it returns later is closed. Since v1.31.0 (up to v1.30.0 they waited for the `Dialer`) |
| An attempt that failed with `ErrOutcomeUnknown` | that error; never retried, by any `RetryPolicy`, `RetryOnTimeout` included. Since v1.32.0 (up to v1.31.0 the built-in policies retried it with `RetryOnTimeout`, and the request could return nil) |
| `ShouldRetry` of the application's `RetryPolicy` has not returned within `Config.RetryDecisionTimeout` (default 5 s), or ended its goroutine, or was not called because `MaxConns`+1 calls of it (2 for a single connection), abandoned or not, still run (since v1.33.0 the limit counts every running call) | the attempt's error joined with `ErrDecisionTimedOut` (or `ErrCallbackExited`); not retried (fail closed). Counted in `ClientInfo.RetryDecisions`. Since v1.32.0 (up to v1.31.0 the request waited for it) |
| `Config.Timeout` above `MaxTimeout`, `ServerConfig.StopTimeout` above `MaxStopTimeout` (10 min each), a decision timeout above `MaxDecisionTimeout` (1 min) or negative, a server `ConfigureTLS` that sets `Rand` | `*ConfigurationError` naming the field. Since v1.32.0 |
| `Config.DialTimeout` or `ServerConfig.TLSHandshakeTimeout` above `MaxTimeout` (10 min) | `*ConfigurationError` naming the field. Since v1.33.0 |
| Re-dial during a request ran out of the dial timeout or the request's deadline | `ErrRequestTimedOut` wrapping the dial error (`errors.Is` reaches both, and `context.DeadlineExceeded` when the context ended it) |
| Malformed / unexpected peer response | `*ProtocolError` (`errors.Is` → `ErrProtocolError`) |
| RTU CRC / ASCII LRC / short frame | `ErrBadCRC`, `ErrBadLRC`, `ErrShortFrame` |
| Peer Modbus exception (0x01–0x0B) | `*ExceptionError` (`errors.Is` → the matching exception sentinel, e.g. `ErrIllegalDataAddress`) |
| Codec encode/decode failure | `codec` package sentinels / typed errors |
| `batch.Compile` / `Decode` given invalid items or data | `*batch.ValidationError` |
| `ValidateRuntimeDecodePlan` / `ExecuteRuntimeDecodePlan` / `ExecuteRuntimeDecodePlanOffline` given an invalid plan (or, offline, registers that do not match the window) | `*RuntimePlanValidationError` (`ItemName`, `Reason`; no sentinel, match with `errors.As`) |
| `batch` `Plan.Execute` that did not read every window | result **and** `*batch.ExecError` (`errors.Is` → `batch.ErrIncomplete`, the first window error, and the reason the batch stopped) |
| Server: request refused by `ServerConfig.Authorizer` | to `ServerMetrics.OnError` an error matching `ErrNotAuthorized`, the exception error answered, and the authorizer's own error (`errors.Is`); the handler was not called. Since v1.21.0 |
| Server: tcp+tls connection refused by `ServerConfig.ConnectionAuthorizer` | `ServerConnectionEvent.Err` (kind `ServerConnectionRejected`, `RejectNotAuthorized`) matching `ErrNotAuthorized` and wrapping the authorizer's error, or, for an authorizer that did not return normally, an error saying so; the connection was closed before any request was read. Since v1.23.0 |
| Server: a decision of `ServerConfig.Authorizer`, with the request's `ConnectionID` and `RequestSeq` | `AuthorizationDecisionEvent.Err`: nil when allowed, the authorizer's own error when refused, an error saying it did not return normally (`Failed`; `ErrCallbackExited` for one that called `runtime.Goexit`), or `ErrDecisionEnded` for one that allowed after the server stopped or the connection was closed. Since v1.23.0 (`ErrCallbackExited`, `ErrDecisionEnded`: v1.24.0) |
| Server: a decision that allowed after the server stopped or the application closed the connection | refused: `ErrDecisionEnded` in `AuthorizationDecisionEvent.Err`, or wrapped in `ServerConnectionEvent.Err` (`RejectNotAuthorized`) for `ServerConfig.ConnectionAuthorizer`. Since v1.24.0 |
| Server: `AllowClient`, `ConnectionAuthorizer` or `Authorizer` has not returned within its bound (`AllowClientTimeout`, `ConnectionAuthorizerTimeout`, `AuthorizerTimeout`; default 5 s) | fails closed: the connection is refused (`RejectNotAllowed` or `RejectNotAuthorized`, `ServerConnectionEvent.Err` matching `ErrDecisionTimedOut`), or the request answered with Server Device Failure (`AuthorizationDecisionEvent.Err` matching `ErrDecisionTimedOut`, reported `Failed`; the connection's further requests refused the same way while the call runs). The connection keeps its slot until the call returns; a decision returned later is discarded and counted (`Server.DecisionStats`). Since v1.32.0 |
| Server: a callback that called `runtime.Goexit` | the connection closed with `CloseCallbackExited` and `ErrCallbackExited`; the request in progress reported to `ServerMetrics.OnError` with it. Since v1.24.0 |
| Server: a connection closed with `Server.CloseConnection` | `CloseByApplication` with `ErrConnectionClosed`. Since v1.24.0 |
| Server: the serial port of an `rtu` or `ascii` server failed | `Server.Wait` returns an error matching `ErrSerialLineFailed` and wrapping the port's own; the `Logger` gets a warning. Since v1.36.0 |
| Server: why a handler's (or an authorizer's) context was cancelled | `context.Cause(ctx)`: `ErrServerStopped`, `ErrConnectionClosed`, or an error matching `ErrConnectionEnded` (the client left, the connection failed or was closed after a protocol error); `ctx.Err()` is `context.Canceled`. Since v1.25.0 |
| Server: client certificate with an unusable Modbus Role extension | `TLSHandshakeInfo.RoleErr` wrapping `ErrInvalidRole`; the client is served with no role. Since v1.21.0 |

Prefer:

```go
import (
    "errors"

    "github.com/otfabric/go-modbus"
)

_, err := client.ReadRegisters(ctx, 1, 0x9000, 10, modbus.HoldingRegister)
if err != nil {
    var exc *modbus.ExceptionError
    if errors.As(err, &exc) {
        // well-formed exception from the device
        _ = exc.FunctionCode
        _ = exc.ExceptionCode
    }
    if errors.Is(err, modbus.ErrIllegalDataAddress) {
        // address does not exist (works through *ExceptionError)
    }
    if errors.Is(err, modbus.ErrProtocolError) {
        // peer misbehaved / unexpected framing
    }
    if errors.Is(err, modbus.ErrRequestTimedOut) {
        // transport timeout
    }
    return err
}
```

## Sentinels

Every exported sentinel of the module. All match through `errors.Is`, including
through a typed error or a wrapping `fmt.Errorf`.

### Exception sentinels

The peer answered with an exception PDU; `*ExceptionError` wraps the sentinel of
the code. A `RequestHandler` returns the same sentinels to make the server answer
with that exception.

| Sentinel | Code | Meaning |
|---|---|---|
| `ErrIllegalFunction` | 0x01 | The unit does not serve this function code |
| `ErrIllegalDataAddress` | 0x02 | The address range does not exist on the unit |
| `ErrIllegalDataValue` | 0x03 | A value in the request is not acceptable. The server also answers with it when a request's quantity or byte count is out of range, and (since v1.20.0) when a request PDU is shorter or longer than its fields or byte count (the connection is then closed) or carries FC08 data of odd length |
| `ErrServerDeviceFailure` | 0x04 | The unit failed while performing the action. The server answers with it when a handler returns an unmapped error, a response that does not fit, or (since v1.20.0) data the function cannot carry: FC08 data of odd length, FC17 without the run indicator |
| `ErrAcknowledge` | 0x05 | The unit accepted a long-running request and is still processing it |
| `ErrServerDeviceBusy` | 0x06 | The unit is busy; send the request again later |
| `ErrMemoryParityError` | 0x08 | The unit found a parity error reading extended file memory |
| `ErrGWPathUnavailable` | 0x0A | A gateway has no path to the target unit |
| `ErrGWTargetFailedToRespond` | 0x0B | A gateway got no answer from the target unit. `Probe*` treats it like a timeout |

### Framing and response validation

These mean the response on the link could not be trusted. None is retried by the
built-in retry policies. `ErrBadCRC`, `ErrBadLRC`, `ErrShortFrame` and
`ErrProtocolError` are described in the quick reference above.

| Sentinel | Meaning |
|---|---|
| `ErrBadUnitID` | The response carries a different unit ID from the request |
| `ErrBadTransactionID` | MBAP responses kept arriving with the wrong transaction ID. Single mismatches are logged and skipped; this is returned when mismatches and unknown protocol IDs together reach the anomaly limit of the request |
| `ErrUnknownProtocolID` | MBAP frames kept arriving with a protocol ID other than 0, up to the same limit |
| `ErrInvalidMBAPLength` | A received MBAP length field is outside the valid range, or a request's payload would not fit an MBAP length |

### Transport and server

| Sentinel | Meaning |
|---|---|
| `ErrSerialPortNotOpen` | A read or write on a serial port that was never opened or was closed. The client treats it as a lost link |
| `ErrNoResponse` | Returned **by a `RequestHandler`**, not by the client: the server sends nothing and keeps the connection, so the client runs into its timeout. It models a silent device |
| `ErrProtocolError` (server) | Returned by a `RequestHandler`, the server closes the connection without answering (`CloseProtocolError`). The server's own request checks report to `ServerMetrics.OnError` an error that matches it and `ErrIllegalDataValue`: for a PDU whose length disagrees with its fields or byte count (answered with exception 3, then the connection is closed), an FC21 sub-request that overruns the byte count or FC08 data of odd length (answered with exception 3, the connection kept). Since v1.20.0 these errors, and the one for a request with an exception function code (which matches `ErrIllegalFunction`), are not the sentinels themselves: compare with `errors.Is`, not `==`. `ErrProtocolError` there does not mean the connection was closed; `ConnectionCloseMetrics` says that |
| `ErrNotAuthorized` (server) | Matched by the error `ServerMetrics.OnError` receives for a request `ServerConfig.Authorizer` refused. The error also matches the exception error the client was answered with (`ErrIllegalFunction` for a plain refusal, `ErrServerDeviceFailure` for an authorizer that panicked, or the exception error the authorizer returned; `ErrNoResponse` for a silent refusal) and wraps the authorizer's error. Since v1.23.0 it is also matched by `ServerConnectionEvent.Err` for a `tcp+tls` connection `ServerConfig.ConnectionAuthorizer` refused (`RejectNotAuthorized`), which wraps the authorizer's error and matches no exception error. Never returned by the client: a client sees the exception, or a closed connection. Since v1.21.0 |
| `ErrDecisionEnded` (server) | The decision of `ServerConfig.Authorizer` or `ServerConfig.ConnectionAuthorizer` allowed after an event that ends it: the server stopped (`Shutdown`, `Stop`) or the application closed the connection (`Server.CloseConnection`). It refused: the request is not handled and not answered, the connection is not served. It is `AuthorizationDecisionEvent.Err` for a request and wrapped, with `ErrNotAuthorized`, in `ServerConnectionEvent.Err` for a connection. A client that disconnects does not end a decision. Since v1.24.0 |
| `ErrOutcomeUnknown` | Client (since v1.31.0): the request was abandoned while the write of its frame to a `Config.Dialer` connection still ran, so whether the device received it is unknown, and the write may still be delivered after later requests. The error also matches `ErrRequestTimedOut`. Do not retry a write request that failed with it as if it had not been sent; read the value back first |
| `ErrDecisionTimedOut` | Since v1.32.0: a decision hook of the application (`ServerConfig.AllowClient`, `Authorizer`, `ConnectionAuthorizer`; the client's `RetryPolicy.ShouldRetry`) did not return within its bound, or was not called because a call of it that outlived its bound still runs. The decision failed closed: the connection or request was refused, or the request not retried. The hook's call goes on and its late decision is discarded |
| `ErrCallbackExited` | Client (since v1.30.0): a method of a `Config.Dialer` connection called `runtime.Goexit`; the method and the request fail with it. Since v1.31.0 also a `Config.Dialer` that called it during a dial, or an error method of the connection's error that called it. Server: a callback the server ran (a handler method, an authorizer, `ServerConfig.AllowClient`, a method of `ServerConfig.Metrics`, `ServerConfig.PDUTap`, the `Logger`) called `runtime.Goexit`, which ends the goroutine it runs on. The server releases the connection and reports with it: `CloseCallbackExited` to `ConnectionCloseMetrics` and `ServerConnectionMetrics`, a `Failed` decision to `AuthorizationDecisionMetrics`, the request in progress to `ServerMetrics.OnError`, and wrapped in `ServerConnectionEvent.Err` for a `ConnectionAuthorizer` that exited. Since v1.24.0 |
| `ErrConnectionClosed` (server) | The error of `CloseByApplication`, for a connection the application closed with `Server.CloseConnection`. Since v1.24.0. Since v1.25.0 also the cause of the connection's context (handlers, authorizers) and what `DecisionEnded` returns once it was closed |
| `ErrSerialLineFailed` (server) | Matched by the error `Server.Wait` returns when the serial port of an `rtu` or `ascii` server failed, wrapping the port's own error. The server serves nothing more until it is stopped and started again. Since v1.36.0 |
| `ErrServerStopped` (server) | The cause (`context.Cause`) of the context of a handler method, `ServerConfig.Authorizer` and `ServerConfig.ConnectionAuthorizer` when it was cancelled because the server stopped (`Shutdown`, `Stop`); also what `DecisionEnded` returns then. `ctx.Err()` is `context.Canceled`. Never returned by a call. Since v1.25.0 |
| `ErrConnectionEnded` (server) | Matched by the cause of that context when the connection ended for another reason than the server's stop (`ErrServerStopped`) or `Server.CloseConnection` (`ErrConnectionClosed`, which is then the cause): the client disconnected, a read or write failed or timed out, a malformed request or `ErrProtocolError` closed it, a callback called `runtime.Goexit`. It wraps the error that ended the connection where there is one (`io.EOF`, `ErrCallbackExited`). Such an end does not end a decision: `DecisionEnded` stays nil. Never returned by a call. Since v1.25.0 |
| `ErrInvalidRole` (server) | Wrapped in `TLSHandshakeInfo.RoleErr` for a client certificate whose Modbus Role extension the server cannot use: more than one, or not exactly one DER UTF8String (bytes after it included). Such a client is served with an empty `ClientRole`; the error lets a `TLSHandshakeMetrics`, and `ServerConfig.Authorizer` through `AuthorizationRequest.ClientRoleErr`, tell it from a certificate without a role. Since v1.21.0 |

### SunSpec discovery

| Sentinel | Meaning |
|---|---|
| `ErrSunSpecModelChainInvalid` | The chain cannot exist: a model runs past register 0xFFFF, leaves no room for the next header, or has length 0 without being the end model. Models read before the fault are returned with it |
| `ErrSunSpecModelChainLimitExceeded` | The chain passed `MaxAddressSpan`. Models read so far are returned with it |

### Package `codec`

| Sentinel | Meaning |
|---|---|
| `codec.ErrCodecRegisterCount` | The register slice has the wrong length for the codec (also unwrapped from `*codec.CodecRegisterCountError`). A batch decode item whose window is too short reports it too |
| `codec.ErrCodecValue` | A value the codec cannot encode or decode (also unwrapped from `*codec.CodecValueError`), or a constructor argument out of range: a text, BCD or UTF-16 codec of 0 or of more than 32767 registers, a bytes codec with an odd or zero byte count |
| `codec.ErrCodecLayout` | The layout is not valid for the codec, or a descriptor has none (`*codec.CodecLayoutError`) |
| `codec.ErrCodecValue` | The value cannot be encoded or decoded, or a codec parameter is out of range (`*codec.CodecValueError`) |
| `codec.ErrCodecByteCount` | The byte slice has the wrong length for the codec (`*codec.CodecByteCountError`) |
| `codec.ErrUnknownCodec` | The registry has no codec with this ID, or a decimal limb order in the ID is not known |
| `codec.ErrEncodingError` | The input to a byte permutation has the wrong length |
| `codec.ErrInvalidLayout` | `NewRegisterLayout` got a register count outside 1..4, the wrong number of positions, or an out-of-range or repeated position |

## Categories

| Category | Type | Match with |
|----------|------|------------|
| Configuration | `*ConfigurationError` | `errors.Is(…, ErrConfigurationError)` / `errors.As` |
| Parameters | `*ParameterError` | `errors.Is(…, ErrUnexpectedParameters)` / `errors.As` |
| Protocol | `*ProtocolError` | `errors.Is(…, ErrProtocolError)` / `errors.As` |
| Exception | `*ExceptionError` | `errors.Is(…, ErrIllegalDataAddress)` etc. / `errors.As` |
| Transport / framing | sentinels or stdlib | `errors.Is` / plain `error` |

`ValidateConfig` / `ValidateServerConfig` run the same config checks without
creating a client or server.

## Errors and the connection

On `tcp://` and `tcp+tls://` a timeout, a cancelled request, a framing or
protocol error and a transport error all end the connection the request ran on:
it is closed, and the next request dials a new one (a pooled connection is
discarded). A Modbus exception does not. The client itself stays open through
all of them; only `Close` makes it return `ErrClientNotOpen`. The tunnelled
serial framings (`rtuovertcp`, `asciiovertcp`, `rtuoverudp`) do the same, and
also replace their socket after a response that does not match its request.
The serial lines (`rtu`, `ascii`) and `udp` keep their link unless it is down;
the serial lines discard a late answer to a failed request, and what follows a
response that does not match its request, before the next one. An RTU response of variable
length (FC08, FC43) that keeps trickling in ends with `ErrRequestTimedOut` at
the request deadline. See [API.md § 2.2](API.md#22-lifecycle).

A connection that `Config.Dialer` returns together with an error is closed, and
the dial fails with that error. A dial that fails during a request fails that
request (the attempts before it, if any, are joined to it) but not the client:
the next request dials again. See
[API.md § 2.1 "Custom dialer"](API.md#21-config).

On the server, a response that cannot be written in full within
`ServerConfig.Timeout` closes the connection (`CloseWriteFailed`, with an error
matching `os.ErrDeadlineExceeded`). With the opt-in limits set, a connection
that sends no complete request within `ServerConfig.FirstRequestTimeout` is
closed with `CloseFirstRequestTimeout`, one whose request does not arrive in
full within `ServerConfig.FrameTimeout` of its first byte with
`CloseFrameTimeout` (both errors match `os.ErrDeadlineExceeded`), and one beyond
`ServerConfig.MaxClientsPerHost` is refused at accept (`RejectPerHostLimit`).
A `tcp+tls` connection `ServerConfig.ConnectionAuthorizer` refuses is closed
after its handshake, before any request is read (`RejectNotAuthorized`); the
client sees its first read fail. Setting `ConnectionAuthorizer` on a `tcp`
server is a configuration error (`ErrConfigurationError`).

## Server lifecycle

`Start`, `Shutdown` and `Stop` return the listener's error or nil; `Shutdown`
returns `ctx.Err()` when its context ends before the handlers have. Whatever
the context, `Shutdown` and `Stop` wait at most `ServerConfig.StopTimeout`
(default 10 s): they then return an error matching `context.DeadlineExceeded`
and count the callbacks still running in `Server.AbandonedCallbacks` (since
v1.31.0; up to v1.30.0 `Stop` waited without a bound). Only the
first `Shutdown` or `Stop` of a cycle waits: a later one returns nil at once.
Called from a `RequestHandler` method, a `ServerMetrics` method or one of its
optional extensions, `ServerConfig.Authorizer`, `ServerConfig.ConnectionAuthorizer` or the `Logger`, they return the same, once the server's other goroutines
have ended; `Shutdown` with a context that is already done, such as the
handler's own (the shutdown cancels it), returns `ctx.Err()` at once. Up to
v1.15.3 a `Stop` called there did not return. See
[API.md § 3.2](API.md#32-lifecycle).

A handler error whose `Is` or `Unwrap` method does not return normally is
answered with `ServerDeviceFailure`, as a handler that does not return normally
is.

`ServerConfig.ConfigureTLS` and `Config.ConfigureTLS` that leave a configuration
MBAPS does not allow (no verified client certificate on the server, a skipped or
system-root verification on the client, a version below TLS 1.2), or that return
an error, make `NewServer` and `New` return a `*ConfigurationError` (wrapping
the hook's error). Since v1.24.0. Since v1.31.0 `New` also refuses a client
configuration that would run the application's code while a request reads or
writes: `Renegotiation` other than `tls.RenegotiateNever`, `Rand` set, or `Time`
set with a `ClientSessionCache`.

## Batch execution

`batch` `Plan.Execute` sorts window errors by what they say about the link. A
Modbus exception, or a function code `Config.AllowedFunctionCodes` refuses, fails
only its window. A timeout, transport error or protocol error ends the batch: the
remaining windows are `NotAttempted`, with an error wrapping
`batch.ErrNotAttempted` and that error (`Options.ContinueOnTransportError` reads
them anyway). A cancelled or expired context always ends the batch. Every window
and item keeps its own `State` and `Err`. An item served by a window that is not `OK`
has a `*batch.WindowError` as its `Err` (`Window` is the index in `Plan.Windows`;
it unwraps to the window's error); see
[API.md § 12](API.md#12-batch-reads-package-batch).

## Retries

Built-in retry policies classify by error only. Protocol errors, parameter errors,
and Modbus exceptions are **not** retried. Transient transport failures may be.
See [API.md § 7](API.md#7-retry-policy) (including write at-least-once semantics).
