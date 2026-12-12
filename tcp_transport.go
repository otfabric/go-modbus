// SPDX-License-Identifier: MIT

package modbus

import (
	"fmt"
	"net"
	"time"

	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// newTCPTransport returns a Modbus/TCP (MBAP) transport on socket.
func newTCPTransport(socket net.Conn, timeout time.Duration, l Logger) *inttrans.TCP {
	return inttrans.NewTCP(socket, timeout, newLogger(fmt.Sprintf("tcp-transport(%s)", socket.RemoteAddr()), l))
}

// newServerStream returns the framing of a server's accepted connection
// socket: Modbus/TCP (tcp, tcp+tls), RTU (rtuovertcp) or ASCII
// (asciiovertcp) frames.
func (ms *Server) newServerStream(socket net.Conn) inttrans.ServerStream {
	l := ms.conf.Logger
	switch ms.transportType {
	case modbusRTUOverTCP:
		return inttrans.NewRTUStream(socket, ms.conf.Timeout,
			newLogger(fmt.Sprintf("rtu-transport(%s)", socket.RemoteAddr()), l))
	case modbusASCIIOverTCP:
		as := inttrans.NewASCIIStream(socket, ms.conf.Timeout,
			newLogger(fmt.Sprintf("ascii-transport(%s)", socket.RemoteAddr()), l))
		as.OnDropped = ms.frameDropped
		return as
	default:
		tt := newTCPTransport(socket, ms.conf.Timeout, l)
		// A request of a fixed-size function code whose MBAP length
		// disagrees is rejected as soon as its function code is read (see
		// malformedRequestError).
		tt.RequestPDULength = requestPDULength
		return tt
	}
}
