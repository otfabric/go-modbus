# Modbus protocol introduction

For readers who do not know Modbus yet. It explains the words and the shape
of the protocol that the other documents of `go-modbus` assume. It does not
replace the Modbus specifications.

## What it is

Modbus reads and writes numbers in a device. Modicon made it in 1979 for its
controllers; it is free to use and simple, and so it is found almost
everywhere: energy meters, inverters, pumps, sensors, PLCs. The Modbus
Organization publishes the specifications.

It is as simple as it sounds. Modbus moves 16-bit registers and single bits
and knows nothing about their meaning. What register 100 holds, in which unit
and in which number format, is in the manual of the device.

`go-modbus` implements client and server over all common transports;
[LIMITATIONS.md](LIMITATIONS.md) lists what it does not do.

## Roles and data model

The **client** asks and the **server** answers. A server never speaks first,
so a client polls. Older texts say master and slave.

A server has four tables, each addressed from 0 to 65535:

| Table | Size | Access |
|---|---|---|
| Coils | 1 bit | read and write |
| Discrete inputs | 1 bit | read |
| Holding registers | 16 bits | read and write |
| Input registers | 16 bits | read |

A 32-bit value or a floating-point number takes two registers. The
specification does not say which comes first, so devices differ; this is the
**word order** you have to look up or try.

Manuals often count from 1 and put the table in front: `40001` is the first
holding register, which is address 0 on the wire. When every value looks
shifted by one place, this is the reason.

## On the wire

A request is a **function code** and its data. The transport adds the rest:

```text
Modbus TCP, port 502          Modbus RTU, RS-485 or RS-232
  └─ MBAP header, 7 octets      └─ unit ID, 1 octet
       └─ function code, data        └─ function code, data
                                     └─ CRC, 2 octets
```

| Function code | Action |
|---|---|
| 1, 2 | read coils, read discrete inputs |
| 3, 4 | read holding registers, read input registers |
| 5, 6 | write one coil, write one register |
| 15, 16 | write several coils, several registers |

| Layer | Role | Package |
|---|---|---|
| Transports, client, server | everything on the wire | `modbus` (module root) |
| Values | numbers and texts from registers | `codec` |
| Planning | many reads in few requests | `batch` |

The **unit ID** picks a device on a serial line, from 1 to 247. In Modbus TCP
it matters when a gateway has a serial line behind it. One read returns at
most 125 registers.

## A typical exchange

Read two holding registers from address 100 of unit 1, over TCP:

```text
request    00 01  00 00  00 06  01   03  00 64  00 02
           │      │      │      │    │   │      └─ two registers
           │      │      │      │    │   └─ from address 100
           │      │      │      │    └─ function 3
           │      │      │      └─ unit 1
           │      │      └─ six octets follow
           │      └─ always 0 for Modbus
           └─ transaction ID, repeated in the answer

response   00 01  00 00  00 07  01   03  04  43 66 80 00
                                         │   └─ two registers: 230.5 as a float
                                         └─ four octets of data
```

If the device refuses, it answers with the function code plus 128 and an
**exception code**: 1 function not supported, 2 address does not exist, 3
value not allowed, 4 failure in the device. If it does not answer at all, the
unit ID, the serial settings or the wiring is usually wrong.

## Terms

| Term | Meaning |
|---|---|
| Register | a 16-bit word, sent with the most significant octet first |
| Coil | a single bit that can be written |
| Function code | the number that says what to do |
| Unit ID | the address of a device on a line or behind a gateway |
| PDU, ADU | function code and data; the same with the transport's header and checksum |
| MBAP | the header of Modbus TCP |
| RTU, ASCII | the binary and the text form on a serial line |
| Word order | which register of a 32-bit value comes first |
| Exception | the answer of a device that refuses |
| Register map | the table in the manual that gives the registers a meaning |

## Security

Classic Modbus has none: whoever reaches the device can read and write.
**Modbus/TCP Security** puts it inside TLS on port 802, with certificates on
both sides; few devices support it yet. The usual protection is a separate
network. [SECURITY.md](SECURITY.md) has the settings of this library.

## What to read next

- [README.md](README.md): install and quick start
- [CODECS.md](CODECS.md): number formats and word order
- [LIMITATIONS.md](LIMITATIONS.md): what is not implemented
- the [Modbus specifications](https://www.modbus.org/), free to download
