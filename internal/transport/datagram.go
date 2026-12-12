// SPDX-License-Identifier: MIT

package transport

import (
	"fmt"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/protocol"
)

// MaxMBAPDatagram and MaxRTUDatagram are the largest request datagrams of
// the udp and rtuoverudp servers: one MBAP ADU (the 7-byte header and a PDU
// of at most 253 bytes) and one RTU frame.
const (
	MaxMBAPDatagram = adu.MBAPHeaderLength - 1 + adu.MBAPLengthMax
	MaxRTUDatagram  = adu.MaxRTUFrameLength
)

// ParseMBAPDatagram parses b, one datagram a udp server received, as one
// MBAP request (Modbus/TCP framing, one ADU per datagram, as this library's
// udp client sends it; no specification defines Modbus over UDP). The
// datagram must hold exactly the ADU its MBAP length announces: a protocol ID
// other than 0 fails with ErrUnknownProtocolID, a length out of range, or
// other than the datagram's, with ErrInvalidMBAPLength. The request does not
// alias b.
func ParseMBAPDatagram(b []byte) (*adu.Request, uint16, error) {
	if len(b) < adu.MBAPHeaderLength+1 {
		return nil, 0, fmt.Errorf("%w: a %d-byte datagram", protocol.ErrShortFrame, len(b))
	}
	txnID, unitID, mbapLen, err := adu.ParseMBAPHeader(b[:adu.MBAPHeaderLength])
	switch {
	case err == adu.ErrUnknownProtocolID:
		return nil, 0, protocol.ErrUnknownProtocolID
	case err != nil:
		return nil, 0, protocol.ErrInvalidMBAPLength
	case adu.MBAPHeaderLength-1+mbapLen != len(b):
		return nil, 0, fmt.Errorf("%w: it announces %d bytes, the datagram holds %d", protocol.ErrInvalidMBAPLength,
			mbapLen, len(b)-adu.MBAPHeaderLength+1)
	}
	return &adu.Request{
		UnitID:       unitID,
		FunctionCode: b[adu.MBAPHeaderLength],
		Payload:      append([]byte(nil), b[adu.MBAPHeaderLength+1:]...),
	}, txnID, nil
}

// ParseRTUDatagram parses b, one datagram an rtuoverudp server received, as
// one RTU request frame (unit id, PDU, CRC; one frame per datagram, as this
// library's rtuoverudp client sends it; no specification defines RTU framing
// over UDP). The datagram is the frame: one shorter than 4 bytes fails with
// ErrShortFrame, one longer than MaxRTUFrameLength with ErrProtocolError, one
// whose CRC does not match with ErrBadCRC. The request does not alias b.
func ParseRTUDatagram(b []byte) (*adu.Request, error) {
	switch {
	case len(b) < 4:
		return nil, fmt.Errorf("%w: a %d-byte datagram", protocol.ErrShortFrame, len(b))
	case len(b) > adu.MaxRTUFrameLength:
		return nil, fmt.Errorf("%w: a %d-byte datagram, longer than %d bytes", protocol.ErrProtocolError, len(b), adu.MaxRTUFrameLength)
	case !adu.ValidateRTUCRC(b):
		return nil, protocol.ErrBadCRC
	}
	unitID, fc, payload := adu.ParseRTUFrame(b)
	return &adu.Request{UnitID: unitID, FunctionCode: fc, Payload: payload}, nil
}
