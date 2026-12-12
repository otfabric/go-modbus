# Interoperability: otfabric/go-modbus

What the library implements of the Modbus Application Protocol
Specification V1.1b3 ("the specification" below), how its server answers
requests that are not valid, and which other implementations it has been run
against. Use it to compare against the device or the master on the other
side.

Legend: **yes** implemented and tested · **opt** implemented when the
application provides the optional handler · **no** not implemented.

## Transports

| Item | Client | Server |
|------|--------|--------|
| Modbus TCP (MBAP), IPv4 and IPv6 | yes | yes |
| Modbus over TLS (MBAPS), role from the client certificate | yes | yes |
| Modbus RTU, Modbus ASCII (serial line) | yes | yes (ASCII since v1.35.0) |
| RTU over TCP, RTU over UDP, ASCII over TCP, Modbus UDP | yes | yes (since v1.35.0) |

The interop suite covers Modbus TCP in both directions. It also covers the
client over Modbus UDP (against j2mod and modbus4j) and over RTU over TCP
(against j2mod, jsmodbus, modbus-esp8266 and modbus4j); those are the
references that declare the transport. The server is verified against
independent clients on Modbus TCP only: its RTU and ASCII serial servers and
its Modbus UDP, RTU over TCP, RTU over UDP and ASCII over TCP servers (since
v1.35.0) are not verified against any independent stack. Modbus over TLS,
RTU and ASCII on a serial line, RTU over UDP and ASCII over TCP, and every
server framing but Modbus TCP are covered by this repository's own tests
only.

## Function codes

| FC | Name | Client | Server |
|----|------|--------|--------|
| 01 | Read Coils | yes, 1..2000 | yes |
| 02 | Read Discrete Inputs | yes, 1..2000 | yes |
| 03 | Read Holding Registers | yes, 1..125 | yes |
| 04 | Read Input Registers | yes, 1..125 | yes |
| 05 | Write Single Coil | yes | yes |
| 06 | Write Single Register | yes | yes |
| 07 | Read Exception Status | yes | opt |
| 08 | Diagnostics | yes | opt, every sub-function passed to the handler; Force Listen Only Mode may go unanswered |
| 11 | Get Comm Event Counter | yes | opt |
| 12 | Get Comm Event Log | yes | opt |
| 15 | Write Multiple Coils | yes, 1..1968 | yes |
| 16 | Write Multiple Registers | yes, 1..123 | yes |
| 17 | Report Server ID | yes | opt |
| 20, 21 | Read / Write File Record | yes | opt, several sub-requests, reference type 6, records 0..9999 |
| 22 | Mask Write Register | yes | opt |
| 23 | Read/Write Multiple Registers | yes, read 1..125, write 1..121 | opt |
| 24 | Read FIFO Queue | yes | opt, up to 31 values |
| 43/14 | Read Device Identification | yes, all categories, follows "more follows" | opt, stream and individual access, pagination |

Every function code the client sends is served by the server, and the
repository's end-to-end suite fails if one is not. Any other function code
(vendor and user-defined ones included), an optional one whose handler the
application does not provide, and an MEI type other than 14 are answered with
exception 1 (illegal function).

## How the client treats a response

- The transaction identifier, the protocol identifier, the unit identifier
  and the function code of a response are checked. A response that fails a
  check is never handed to the caller as data.
- The byte count of a read response must match its length and the quantity
  requested; the echo of a write response (address and value, or address and
  quantity; address and both masks for FC22) must match the request. A
  mismatch is a `*ProtocolError`.
- An exception response is an `*ExceptionError` with the function code and
  the exception code, and leaves the connection in use. Every other failure
  on Modbus TCP closes the connection; the next request opens a new one.
- A quantity the protocol does not allow is refused before anything is sent
  (`*ParameterError`). The library has no call that sends an arbitrary PDU.

## How the server treats a request

The checks are made in this order, and the first that fails decides the
answer:

| Request | Answer |
|---------|--------|
| MBAP header invalid (protocol identifier, length), or a frame cut short | connection closed |
| Function code `0x80`..`0xFF` (the exception bit set; no request carries one) | no answer, connection kept (since v1.20.0; before, an "exception" with the request's own function code) |
| Function code not implemented (vendor and user-defined ones included), or its handler not provided | exception 1 |
| PDU length error: a PDU shorter or longer than the fields of its function (FC01..06, FC22, FC24 and FC43/14 of another length than their fixed one; FC07, FC11, FC12 and FC17 with any data; FC08 without a whole sub-function; FC15, FC16, FC23, FC20, FC21 without their byte count), or whose data is shorter or longer than its byte count announces (FC15, FC16, FC23, FC20, FC21) | exception 3 as a best effort, then the connection is closed (`CloseProtocolError`); nothing read after it is served (since v1.20.0; before, closed without an answer, and FC07, FC11, FC12 ignored the data). For FC01..07, FC11, FC12, FC17, FC22 and FC24 the MBAP length is checked as soon as the function code is read |
| FC21 sub-request that overruns the byte count; FC08 data of odd length | exception 3, connection kept |
| Quantity 0 or above the maximum of the function (FC01, 02, 03, 04, 15, 16, 23) | exception 3 |
| FC15, FC16, FC23: byte count that is not the one the quantity asks for (the data matching the byte count) | exception 3 |
| FC05: value other than `0x0000` and `0xFF00` | exception 3 |
| FC43/14: read device ID code outside 1..4 | exception 3 |
| FC43/14: read device ID code 4 (individual access) to a device whose conformity level has no `0x80` bit | exception 3 (since v1.20.0) |
| FC20: byte count outside 7..245 or not a multiple of 7, or a response that would not fit in one PDU; FC21: byte count outside 9..251 | exception 3 |
| FC20, FC21: reference type other than 6, file 0, record above 9999, record length 0 | exception 2 |
| Address range that runs beyond 65535 | exception 2 |
| Anything else | the `RequestHandler` decides: values, or an error that maps to an exception |
| FC24: the handler returns more than 31 values | exception 3 |
| A handler returns a response that does not fit in one PDU, or FC20 records of another length than requested | exception 4 |
| FC08: the handler returns data of odd length; FC12: more than 64 event bytes; FC17: no data (no room for the run indicator); FC43/14: a conformity level other than 0, `0x01`..`0x03`, `0x81`..`0x83`, a duplicate object identifier or an object longer than 244 bytes | exception 4 (since v1.20.0) |

Exception 3 for a PDU length error follows section 7 of the specification,
which gives Illegal Data Value for "a fault in the structure of the remainder
of a complex request, such as that the implied length is incorrect". The
tables of FC07, FC11, FC12 and FC17 list only exceptions 1 and 4; section 7
is the clause that covers their data, and it is applied to every function
code alike rather than ignoring the data for some. The connection is closed
after the exception because on Modbus TCP the MBAP length delimits the
request, and a PDU of the wrong length cannot be told from a request whose
MBAP length is wrong: the rest of that request is still in the stream, or
the server has taken the first bytes of the next one. An exception does not
put the stream back in step; closing the connection does. The exception is a
best effort: the server half-closes the connection after it and discards
what the client still sends for up to 100 ms, so that the close does not
reset the connection under the answer, but a client may still see the close
first. For a function code whose requests have a fixed size the server checks
the MBAP length as soon as it has read the function code, so it neither waits
for bytes an overcounting length announces nor takes them from the next
request. A request whose framing is consistent but whose values are not (a
quantity, a byte count that is not the one the quantity asks for while the
data matches it, an FC21 sub-request that overruns the byte count, FC08 data
of odd length) is answered and the connection kept. The Modbus Messaging on
TCP/IP Implementation Guide was not available when this was decided, and no
clause of it is claimed here.

Two consequences for an application that models a device:

- The address space, the unit identifiers it answers to and the exceptions 2,
  4, 6, 10 and 11 are the handler's. The server does not filter unit
  identifiers by itself.
- The handler sees a request only after the checks above. A request for a
  unit the handler would reject with exception 11 is therefore answered with
  exception 1 or 3 when it also has an unknown function code or an invalid
  quantity. The specification leaves this open; the five reference servers
  below answer 11 in that case.

FC43/14: the conformity level, when the handler does not give one, is that
of the highest category the device has objects for, with the bit for
individual access (`0x81`, `0x82`, `0x83`). A stream request (ReadDevId
1..3) is served at the lower of its category and the conformity level's, and
the response keeps the request's ReadDevId code (section 6.21: "must respond
in accordance with its actual conformity level"; "Same as request ReadDevId
code"). Stream access from an object identifier that is not among the
objects served at that category starts at object 0. Individual access
(ReadDevId 4) to a device whose level has no `0x80` bit is exception 3 (the
ReadDevId code is illegal for it); to an object it does not have, or above
its level, exception 2. Handler objects with a duplicate identifier, or one
longer than 244 bytes, are exception 4: the first would let a page name its
own start as Next Object ID, the second cannot be sent (objects are
indivisible). Number Of Objects counts the objects of the PDU; the
two-transaction example of 6.21 gives the total on both pages, which
contradicts the field's definition, and the client does not accept it.
These server checks are covered by unit tests (`fc43_conformance_test.go`).

The client side of the same decisions:

- FC43/14: the response's ReadDevId code may not be above the request's; a
  lower stream code for a stream request, which section 6.21 does not allow,
  is tolerated (a device answering at its own level). For individual access
  the code must be 04 and the response must carry exactly the requested
  object.
- FC20: the client refuses, before sending, a request whose response would
  not fit in a response data length of 0xF5 (section 6.14). It accepts a file
  response length below 0x07, as the specification's own worked example has
  (0x05).
- FC12: a byte count above 70 (6 + 64 event bytes) is a protocol error.
- FC01/FC02: padding bits of the last byte are ignored (sections 6.1 and 6.2
  ask for zero; a device that leaves them set is still read).
- FC08: the typed wrappers send the data field of section 6.8.1 and check
  the echo where the specification asks for one; the generic `Diagnostics`
  passes the response data through.
- `ProbeFunction` reports an exception only for a well-formed exception to
  the probed function code.

The worked examples of sections 6.1–6.6, 6.8.2, 6.10–6.12, 6.14, 6.16–6.18
and 6.21 are replayed byte for byte (`spec_examples_test.go`,
`client_file_conformance_test.go`, `server_commeventlog_test.go`,
`client_diagnostics_conformance_test.go`, `fc43_conformance_test.go`); where
an example contradicts its own field definitions (the Number Of Objects of
the two-page example and the object lengths of the single-response example of
6.21, the file response length of 6.14), the definition is followed. This is
agreement with the examples, not a conformance claim.

## Verification status

Besides its own tests the library is run against eight independent
implementations, as client and as server, on every pull request. The reference
builds are the images of
[otfabric/modbus-interop](https://github.com/otfabric/modbus-interop) v0.4.2.
A ninth, modbus4j, is GPL-3.0 and its image is not published. It is run
when `MODBUS_INTEROP_MODBUS4J_IMAGE` names a local build (`make
image-modbus4j` in modbus-interop), not in CI:

| Reference | Version | go-modbus client → reference server | reference client → go-modbus server |
|-----------|---------|-------------------------------------|-------------------------------------|
| libmodbus (C) | v3.2.0 | pass ¹ | pass ¹ |
| PyModbus (Python) | 3.16.1 | pass | pass |
| digitalpetri/modbus (Java) | 2.1.6 | pass ¹ | pass ² |
| NModbus (C#) | 3.0.83 | pass ¹ ³ | pass ³ |
| tokio-modbus (Rust) | 0.17.0 | pass | pass |
| j2mod (Java) | 3.4.0 | pass ⁴ | pass ⁴ |
| jsmodbus (JavaScript) | 5.0.0 | pass ⁴ | pass ⁴ |
| modbus-esp8266 (C++) | 4.1.1 | pass ⁴ | pass ⁴ |
| modbus4j (Java), local build | 3.1.0 | pass ⁴ | pass ⁴ |

¹ without Read Device Identification: the stack has no FC43 in that role.
² FC43 through the client's raw operation only: the stack has no call for it.
³ without Mask Write Register: NModbus has no FC22.
⁴ without what the stack does not have or does not do as the specification
asks, as its image declares it:

| Reference | Not covered, go-modbus client → reference server | Not covered, reference client → go-modbus server |
|-----------|---------------------------------------------------|---------------------------------------------------|
| j2mod | FC08, FC17, FC20, FC21, FC43; exception 1 for an unknown function | raw PDUs |
| jsmodbus | FC08, FC17, FC20 to FC24; exception 1 for an unknown function | FC08, FC17, FC20 to FC24, FC16 of more than 120 registers, raw PDUs |
| modbus-esp8266 | FC08, FC17, FC20, FC21, FC24, FC43; the reads that end at input register 65535 | FC17; FC08, FC20, FC24 and FC43 through raw PDUs only |
| modbus4j | FC08, FC20 to FC24, FC43; exceptions 1 and 11; the device state after a rejected FC15 or FC16 | FC08, FC20, FC21, FC23, FC24, FC43, raw PDUs, unit 0 |

j2mod has FC20 but answers the second of two sub-requests with the wrong
records (specification 6.14), so its image does not declare it. The
modbus4j server writes part of a rejected FC15 or FC16 and does not answer
an unknown function code over RTU or a request for another unit. Its client
sends unit 0 as a broadcast and waits for no response, which over TCP is
not a broadcast (Modbus over Serial Line V1.02, 2.2).

The client over the other transports (`TestClientTransports`): every table
read in full, exceptions 2, a request for another unit (exception 11 over
UDP, no answer over RTU), every write read back. It passes against j2mod and
modbus4j on UDP and RTU over TCP, and against jsmodbus and modbus-esp8266 on
RTU over TCP (jsmodbus without the FC16 of 123 registers, which its RTU
server does not answer; modbus4j without another unit, which its server does
not answer).

FC08, FC17, FC20, FC21 and FC24 are covered where a reference has them,
and through raw PDUs from every reference client:

| Function | go-modbus client → reference server | reference client → go-modbus server |
|----------|-------------------------------------|-------------------------------------|
| 08 Diagnostics (Return Query Data) | PyModbus, NModbus | PyModbus, j2mod (`diagnostics`); PyModbus, digitalpetri, NModbus, tokio-modbus, modbus-esp8266 (raw) |
| 17 Report Server ID | PyModbus, modbus4j | libmodbus, PyModbus, tokio-modbus, j2mod, modbus4j (`report-server-id`) |
| 20, 21 Read / Write File Record | PyModbus | PyModbus, j2mod (both), NModbus, modbus-esp8266 (FC21); PyModbus, digitalpetri, NModbus, tokio-modbus, modbus-esp8266 (raw) |
| 24 Read FIFO Queue | PyModbus, j2mod | PyModbus, j2mod (`read-fifo-queue`); PyModbus, digitalpetri, NModbus, tokio-modbus, modbus-esp8266 (raw) |

libmodbus frames a response by its function code, so its raw operation
cannot receive the normal responses of FC08, FC20, FC21 and FC24; the images
declare this (`clientRawAnyResponse`). The other servers answer these
functions with exception 1, which the suite checks.

The suite reads what each reference declares (`print-capabilities`) and
skips what it lacks.

The suite (`make interop`, package `interop`) covers FC01 to FC06, FC08,
FC15, FC16, FC17, FC20 to FC24 and FC43/14 on Modbus TCP, in both
directions where a reference has the function, and the client over UDP and
RTU over TCP (above):

- **go-modbus client → reference servers.** Every table of the reference
  device read in full, at the boundaries of its block, across byte
  boundaries and with the largest request of each function, the values
  compared with the fixture of the image and with the rules the fixture is
  generated by. Every write function with the largest request, read back on
  a second connection together with everything that must not have changed,
  and compared with what the server reports it received. FC23 with
  overlapping ranges (write before read) and with an invalid read range
  (nothing written). Device identification in every category, from a later
  object, and by individual access. Exceptions 1, 2 and 11. Two thousand
  requests on one connection; sixteen connections at once and a pooled
  client shared by 32 goroutines. Return Query Data and an unknown
  sub-function, Report Server ID, file records with two sub-requests, to
  the last record and outside the files, a file write read back on a second
  connection, and every FIFO queue of the fixture, against the servers that
  have them; Illegal Function from the others. Since v1.20.0 also: the
  FC08 wrappers with their data field (`08 00 02 00 00`, `08 00 0B 00 00`,
  `08 00 0A 00 00`, `08 00 14 00 00`, answered with exception 1 by the
  fixture) and the loopback echo check against PyModbus and NModbus; the
  FC17 run indicator (`RunIndicator`) against PyModbus; the FC43 Read Device
  ID code and object id checks, and individual access to a missing object
  (exception 2), against PyModbus, tokio-modbus and jsmodbus; FC20 responses
  up to 244 bytes and 35 sub-requests against PyModbus, and the local
  refusal of requests whose response would exceed 0xF5 bytes.
- **reference clients → go-modbus server.** 120 operations per client (fewer
  where a client lacks an operation) against a go-modbus device that serves
  the same fixture by the same rules: every operation the client has,
  `--repeat` up to 1000 requests on one connection, the client's own
  diagnostics, report-server-id, file record and FIFO queue operations where
  it has them, raw PDUs (FC08 Return Query Data, FC20 with one and two
  sub-requests, FC21, FC24, and their exceptions), exceptions 1, 2, 3 and 11.
  Each operation must have the outcome the fixture rules and the
  specification prescribe, the
  values must be those of the fixture, a write must leave the device in
  exactly the expected state, and the client's result document must equal,
  field by field, the one it gets from a reference server. Since v1.20.0
  also, through raw PDUs from libmodbus, PyModbus, digitalpetri/modbus,
  NModbus, tokio-modbus and modbus-esp8266: a request PDU with bytes beyond
  its fields (FC03, FC06, FC17, FC20, FC24, FC43) and FC08 data of odd
  length are answered with exception 3, as is an FC20 request whose
  response would exceed 0xF5 bytes; FC20 with three sub-requests and with
  120 registers; FC08 sub-functions 2, 10 and 11 answered with exception 1.
  That the server closes the connection after exception 3 for a PDU length
  error is checked by this repository's tests only: a reference client
  opens a connection per operation.

Exception 3 in the client direction is received from one stack only
(libmodbus, for FC05 with an invalid value sent with `WriteCoilRaw`): the
client cannot send a request with an invalid quantity, which is what the
reference servers answer with exception 3.

### What the suite found

In go-modbus, fixed in v1.3.0:

- The server closed the connection on an FC15, FC16 or FC23 request whose
  byte count did not match its quantity. The specification (figures 21, 22
  and 27) asks for exception 3, which is what libmodbus, PyModbus and
  digitalpetri/modbus answer.

The stricter response checks of v1.20.0 (FC08 echo, FC17 run indicator,
FC43 Read Device ID code and object id, FC20 response length) reject none of
the reference servers that serve these functions (PyModbus, NModbus,
tokio-modbus, jsmodbus).

In the reference stacks, as packaged by modbus-interop (none of these makes
a test fail; the suite records them where it meets them):

- **PyModbus 3.16.1** accepts FC05 with a value other than `0x0000` and
  `0xFF00` as ON and answers `0xFF00`. go-modbus reports the wrong echo as a
  protocol error. It answers FC43/14 stream access from an object the device
  does not have with no object at all.
- **tokio-modbus 0.17.0** closes the connection on FC05 with an invalid
  value and on an FC16 or FC23 byte count that does not match; **libmodbus
  v3.2.0** and tokio-modbus serve an FC15 request with one data byte too
  many.
- **libmodbus v3.2.0** frames a response by its function code, so its client
  cannot read the response to a function it does not know (FC08, FC20, FC21,
  FC24, FC43).
- **tokio-modbus 0.17.0** frames its server's FC17 response with an MBAP
  length one byte short; the image refuses FC17 because of it.
- **The j2mod 3.4.0 server** answers the second sub-request of an FC20
  request with the records of the wrong file (specification 6.14). The
  suite failed on it against a candidate image; modbus-interop v0.4.1 no
  longer declares file records for j2mod.
- **The modbus4j 3.1.0 server** writes part of an FC15 or FC16 request
  that runs past the end of a block and then answers exception 2. It does
  not answer an unknown function code over RTU, a quantity out of range, or
  a request for another unit. Its client sends unit 0 as a broadcast.
- **The jsmodbus 5.0.0 RTU server** does not answer FC16 with 123
  registers, and its server does not answer an unknown function code.
- **The PyModbus 3.16.1 server** cannot decode an FC20 request for an odd
  number of registers (it answers `80 01`) and ignores the reference type.
  The client tests read even lengths, and `SupportsFunction(FC20)`, whose
  probe reads one register, is not checked against it.

Further findings on these stacks are in modbus-interop's
[COMPATIBILITY.md](https://github.com/otfabric/modbus-interop/blob/v0.4.2/docs/COMPATIBILITY.md).

It has **not** been run against certified test equipment. Reports from the
field are welcome.
