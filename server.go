// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-serial"

	"github.com/otfabric/go-modbus/internal/appframe"
	"github.com/otfabric/go-modbus/internal/connid"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

// Modbus Role PEM OID (see R-21 of the MBAPS spec).
var modbusRoleOID asn1.ObjectIdentifier = asn1.ObjectIdentifier{
	1, 3, 6, 1, 4, 1, 50316, 802, 1,
}

// UnlimitedPendingPerHost, as ServerConfig.MaxPendingPerHost, gives no
// source a share: every connection starts its admission at once, and a
// connection is not replaced for its source's share, as up to v1.27.0.
// Since v1.28.0.
const UnlimitedPendingPerHost = ^uint(0)

// defaultPendingShare sets the share of one source in admission when
// ServerConfig.MaxPendingPerHost is zero: max(1, MaxClients/8).
const defaultPendingShare = 8

// defaultTLSHandshakeTimeout is the default ServerConfig.TLSHandshakeTimeout.
const defaultTLSHandshakeTimeout = 10 * time.Second

// defaultStopTimeout is the default ServerConfig.StopTimeout.
const defaultStopTimeout = 10 * time.Second

// MaxStopTimeout is the largest ServerConfig.StopTimeout a server takes: a
// larger one is a configuration error. Since v1.32.0.
const MaxStopTimeout = 10 * time.Minute

// ClientFilter decides whether the server serves a client, by its remote
// address, before anything is read from the connection, on the connection's
// goroutine (ServerConfig.AllowClient).
type ClientFilter interface {
	AllowClient(remote net.Addr) bool
}

// ClientFilterFunc is a function that serves as a ClientFilter. A ServerConfig
// holding one is not comparable with ==: comparing it panics, as comparing
// two functions would.
type ClientFilterFunc func(remote net.Addr) bool

// AllowClient returns f(remote).
func (f ClientFilterFunc) AllowClient(remote net.Addr) bool { return f(remote) }

// Server configuration object.
type ServerConfig struct {
	// URL selects the framing and where the server listens:
	// tcp://host:port and tcp+tls://host:port (Modbus/TCP),
	// rtuovertcp://host:port and asciiovertcp://host:port (RTU and ASCII
	// frames on accepted TCP connections), udp://host:port (one Modbus/TCP
	// request per datagram), rtuoverudp://host:port (one RTU frame per
	// datagram), and rtu:///dev/ttyUSB0 and ascii:///dev/ttyUSB0 (a serial
	// line). The settings that apply to each scheme are listed in API.md
	// ("Server transports"); a datagram server refuses those that apply to
	// connections only. udp, rtuovertcp, rtuoverudp, asciiovertcp and ascii
	// since v1.35.0.
	URL string
	// Timeout is the idle timeout of a client connection: a connection on which
	// no complete request arrives for this long, while no request is being
	// served, is closed. It does not limit how long a handler may run. Each
	// response is written under a deadline of its own, of the same duration.
	// Defaults to 120 s on tcp, tcp+tls, rtuovertcp and asciiovertcp. On a
	// datagram server (udp, rtuoverudp) it is only the deadline of each
	// answer; on rtu it bounds how long the rest of a frame may take once its
	// first byte arrived, and on ascii it is the inter-character timeout that
	// drops a frame cut short (MODBUS over Serial Line V1.02, 2.5.2.1). Those
	// default to 1 s.
	Timeout time.Duration
	// MaxClients limits the number of concurrent client connections. Defaults
	// to 10. It applies to every scheme with connections (tcp, tcp+tls,
	// rtuovertcp, asciiovertcp), as AllowClient, AllowClientTimeout,
	// MaxClientsPerHost, MaxPendingPerHost, FirstRequestTimeout and
	// FrameTimeout do; udp, rtuoverudp and ascii refuse them, rtu ignores
	// them. On tcp+tls a connection whose TLS handshake has not completed
	// counts too, but when every slot is taken a new connection replaces the
	// oldest one still handshaking (see TLSHandshakeTimeout): a connection
	// that completed its handshake is never closed to make room. The
	// connection replaced is closed and the context of its handshake
	// (tls.ClientHelloInfo.Context) cancelled; while a TLS callback, the
	// signer of TLSServerCert or AllowClient still runs for it, it stays
	// counted, apart from
	// the slots: at most MaxClients such connections at once, beyond which a
	// new connection is refused (RejectMaxClients) instead of replacing one
	// this way. Since v1.28.0 a connection in admission is also replaced for
	// its source's share, and a replaced one counts toward that share (see
	// MaxPendingPerHost).
	MaxClients uint
	// AllowClient, when set, is asked about every connection (tcp, tcp+tls,
	// rtuovertcp, asciiovertcp)
	// the server admits, with the client's address: false closes it before
	// anything is read from it, and ConnectionMetrics reports it as
	// RejectNotAllowed. It runs on a goroutine of its own that the
	// connection's goroutine waits for at most AllowClientTimeout (since
	// v1.32.0; up to v1.31.0 it ran on the connection's goroutine without a
	// bound), never on the goroutine that accepts connections, after the
	// connection took its MaxClients slot and its MaxClientsPerHost count: a
	// connection refused for a limit is not asked, and one AllowClient
	// refuses, or that it has not answered within AllowClientTimeout (the
	// connection is then closed at once), holds its slot until AllowClient
	// returns. While AllowClient blocks, the other
	// connections are admitted and served; when the slots are all held by
	// such connections, a new one is refused (RejectMaxClients), or replaces
	// one (see MaxPendingPerHost and, on tcp+tls, MaxClients). Since v1.28.0
	// it is asked about at most the share of each source at once (see
	// MaxPendingPerHost). It is supplemental (it can only refuse) and
	// grants admission to what follows, the TLS handshake and
	// ServerConfig.ConnectionAuthorizer on tcp+tls, not to any request. One
	// that panics or calls runtime.Goexit refuses the connection. A
	// connection closed while it is asked (the server stopped, replaced on
	// tcp+tls) is closed without being served or reported again, whatever it
	// answers. A function serves as one through ClientFilterFunc.
	AllowClient ClientFilter
	// MaxClientsPerHost, when set, limits the connections (tcp, tcp+tls,
	// rtuovertcp, asciiovertcp)
	// one source holds at once, served or still in admission. A source is an
	// IPv4 address (an IPv4-mapped IPv6 address counts as the IPv4 address)
	// or, since v1.28.0, an IPv6 /64 prefix (up to v1.27.0, every IPv6
	// address); the port is not part of it. A connection beyond it is closed as soon as it is accepted, before
	// anything is read from it: it takes no MaxClients slot, does not
	// replace a connection still handshaking, and ConnectionMetrics reports
	// it as RejectPerHostLimit. Zero (the default) sets no limit. Clients
	// behind one NAT or proxy, or in one IPv6 /64, share a source.
	MaxClientsPerHost uint
	// MaxPendingPerHost is the share of one source (see MaxClientsPerHost)
	// in admission: the connections of a source whose admission runs at
	// once, AllowClient and on tcp+tls the TLS handshake (GetCertificate,
	// VerifyConnection, the signer of TLSServerCert), and the connections
	// replaced while such a callback still runs for them, which count
	// toward their source's share until it returns. A source's further
	// connections in admission wait for their turn in their slot, without
	// running the application's code (TLSHandshakeTimeout runs from their
	// turn); a connection that completed its
	// admission no longer counts, and a plain tcp connection without
	// AllowClient never does.
	//
	// While a slot is free, a connection is admitted whatever its source
	// holds, so a burst from one source on a server with room is admitted
	// whole. When every slot is taken, a connection whose source holds fewer
	// than its share in admission replaces a waiting connection of the
	// source that holds the most above its share, the newest one (reported
	// as RejectAdmissionEvicted on tcp, RejectTLSHandshakeEvicted on
	// tcp+tls); one whose source holds its share is refused at accept
	// (RejectPerHostLimit). A replaced connection never ran the
	// application's code and ends at once. When no source holds more than
	// its share, a tcp+tls connection replaces the oldest handshake as
	// before (see MaxClients), and a tcp connection is refused
	// (RejectMaxClients).
	//
	// So one source cannot keep a source below its share from being
	// admitted, nor keep more than its share against contention: denying
	// admission takes MaxClients/share sources at their share, at least
	// eight by default (MaxClients when it is below 8). The admission code
	// runs on at most MaxClients connections in their slots and MaxClients
	// replaced ones, and a source runs it on at most its share of them,
	// those replaced included.
	//
	// Zero (the default) is max(1, MaxClients/8). UnlimitedPendingPerHost
	// gives no source a share, as up to v1.27.0. Since v1.28.0.
	MaxPendingPerHost uint
	// FirstRequestTimeout, when set, replaces Timeout as the idle timeout of
	// a connection until its first complete request has been read: a client
	// that connects and sends no request is closed after it, and
	// ConnectionCloseMetrics reports CloseFirstRequestTimeout. It runs from
	// the moment the server starts serving the connection (on tcp+tls, once
	// its handshake completed; TLSHandshakeTimeout bounds the handshake).
	// Zero (the default) uses Timeout; negative is a configuration error.
	FirstRequestTimeout time.Duration
	// FrameTimeout, when set, bounds the time a request takes to arrive in
	// full once its first byte has been read: a request still incomplete
	// after it closes the connection, and ConnectionCloseMetrics reports
	// CloseFrameTimeout. It applies to every request, also while earlier
	// ones are being served, and together with the idle timeout: the earlier
	// of the two ends the wait. Zero (the default) leaves a request the idle
	// timeout alone, as before; negative is a configuration error. A value
	// well above the round-trip time of the slowest legitimate client keeps
	// it from cutting off a request split over several segments.
	FrameTimeout time.Duration
	// Authorizer, when set, is asked about every request before a handler
	// method serves it, and can refuse it: the handler is then not called,
	// and the client is answered with an exception (see RequestAuthorizer).
	// Nil (the default) serves every request, as before. A function serves
	// as one through RequestAuthorizerFunc.
	Authorizer RequestAuthorizer
	// ConnectionAuthorizer, when set, is asked about every tcp+tls connection
	// once its TLS handshake has completed and the client's certificate has
	// been verified, before any request is read, and can refuse it: the
	// connection is then closed and reported as RejectNotAuthorized (see
	// ConnectionAuthorizer). Nil (the default) serves every verified client,
	// as before. Setting it on a tcp server is a configuration error: there
	// is no verified identity to decide on. A function serves as one through
	// ConnectionAuthorizerFunc. Since v1.23.0.
	ConnectionAuthorizer ConnectionAuthorizer
	TLSServerCert        *tls.Certificate
	TLSClientCAs         *x509.CertPool
	// ConfigureTLS, when set, is asked once by NewServer to add to the TLS
	// configuration a tcp+tls server uses for every connection (TLSServerCert,
	// TLSClientCAs, tls.RequireAndVerifyClientCert, TLS 1.2 or later). It
	// may add to it (cipher suites, curves, GetCertificate for a certificate
	// that is rotated, VerifyPeerCertificate or VerifyConnection for checks of
	// its own, which run during the handshake on the connection's goroutine)
	// but not remove what MBAPS requires: NewServer returns a configuration
	// error when the result does not require and verify a client certificate
	// against a non-nil ClientCAs with TLS 1.2 or later, has no certificate,
	// or sets GetConfigForClient. An error it returns is wrapped in the
	// configuration error. The server keeps the configuration: it must not be
	// changed after NewServer returns. Setting it on a tcp server is a
	// configuration error. A function serves as one through
	// TLSConfigurerFunc. Since v1.24.0.
	//
	// The goroutine that reads a connection's requests runs none of the
	// application's code (since v1.32.0): NewServer also returns a
	// configuration error when the result sets Rand, which crypto/tls reads
	// from Read to encrypt an alert it sends there with a TLS 1.2 CBC cipher
	// suite (to a peer that sends a record it cannot decrypt, or asks for a
	// renegotiation). crypto/rand is used, as without ConfigureTLS. Up to
	// v1.31.0 a Rand that blocked held the reader, and the server no longer
	// noticed the client leave. The other callbacks run during the
	// handshake, on the connection's goroutine.
	ConfigureTLS TLSConfigurer
	// TLSHandshakeTimeout bounds the TLS handshake of a tcp+tls connection,
	// from accept. Defaults to 10 s. A value above MaxTimeout (10 min) is a
	// configuration error (since v1.33.0). A handshake that the application's
	// code (a verification callback, the private key) keeps running past it
	// is counted in TLSHandshakesPastDeadline.
	TLSHandshakeTimeout time.Duration
	// StopTimeout bounds Stop and Shutdown: the graceful drain of a stop
	// waits for the handlers and the other callbacks still running, and for
	// the closes of the client connections, at most this long, then
	// abandons what is left and counts it (AbandonedCallbacks). Shutdown
	// waits until its context ends or StopTimeout passes, whichever comes
	// first. Defaults to 10 s; a negative value is a configuration error.
	// Since v1.31.0. A value above MaxStopTimeout (10 min) is a
	// configuration error (since v1.32.0).
	StopTimeout time.Duration
	// AllowClientTimeout, AuthorizerTimeout and ConnectionAuthorizerTimeout
	// bound each call of AllowClient, Authorizer and ConnectionAuthorizer,
	// the server's decision hooks (since v1.32.0; up to v1.31.0 a hook that
	// did not return held its connection without a bound of the server's).
	// The hook runs on a goroutine of the library's, and the connection
	// waits for it at most this long. A call that has not returned by then
	// fails closed: AllowClient and ConnectionAuthorizer refuse the
	// connection (RejectNotAllowed, RejectNotAuthorized), with an Err that
	// matches ErrDecisionTimedOut in ServerConnectionMetrics; the Authorizer
	// refuses the request with Server Device Failure, reported to
	// AuthorizationDecisionMetrics as Failed with that error, and while
	// that call still runs the connection's further requests are refused
	// the same way without calling it. A decision that returns later is
	// discarded and counted (DecisionStats.Late). The connection keeps its
	// MaxClients slot (and its admission share) until every abandoned call
	// of it has returned, and Stop and Shutdown count it in
	// AbandonedCallbacks meanwhile. Server.DecisionStats counts the calls.
	// Zero means DefaultDecisionTimeout (5 s); a negative value, or one above
	// MaxDecisionTimeout (1 min), is a configuration error.
	AllowClientTimeout          time.Duration
	AuthorizerTimeout           time.Duration
	ConnectionAuthorizerTimeout time.Duration
	Logger                      Logger
	Metrics                     ServerMetrics
	// PDUTap, when set, receives the raw request and response PDUs of every
	// request the server dispatches, with the client's address and role (see
	// ServerPDUTap). Nil (the default) disables it; nothing is copied then.
	PDUTap ServerPDUTap

	// The serial line of an rtu:// or ascii:// server (rtu:///dev/ttyUSB0):
	// its speed (default 19200), data bits, parity and stop bits, its flow
	// control and RS-485 mode, and whether the port's settings are read back
	// after it opens. On rtu the data bits default to 8 and the stop bits to
	// the port's default (1); on ascii, as on the client, to 7 and to 2
	// without parity, 1 with (the 10-bit character of MODBUS over Serial Line
	// V1.02, 2.5.2). Parity defaults to none on both: ParityNone is its zero
	// value. A serial server is one slave on the line: it reads each
	// request, answers those its handler answers (a handler returns
	// ErrNoResponse for a unit it does not serve, as a slave stays silent
	// for another slave's unit id) and answers no broadcast (unit id 0),
	// whose writes it still serves (2.1). A frame it cannot use (bad CRC or
	// LRC, malformed, cut short) is dropped and counted (FramesDropped). A
	// callback that calls runtime.Goexit leaves its request unanswered; the
	// server goes on serving the line from the next request. tcp and tcp+tls
	// ignore these fields; udp, rtuovertcp, rtuoverudp and asciiovertcp
	// refuse them.
	Speed                uint
	DataBits             uint
	Parity               Parity
	StopBits             uint
	SerialFlowControl    serial.FlowControl
	SerialRS485          serial.RS485Config
	SerialVerifySettings bool

	// UnitIDs, when not empty, are the unit addresses this server is (built
	// with NewUnitIDSet), as a slave on a serial line has one (MODBUS over
	// Serial Line V1.02, 2.2: only the addressed slave answers). On rtu, ascii,
	// rtuovertcp, rtuoverudp and asciiovertcp a frame whose unit id is neither
	// 0 (a broadcast) nor one of them is dropped before it is served: the
	// handler does not see it, it is not answered, tapped or reported to
	// ServerMetrics, and it is counted in FramesDropped. NewUnitIDSet takes 1
	// to 247 (0 is the broadcast address, 248 to 255 are reserved), each once.
	// ascii requires it. On rtu, the empty set (the zero value) serves every
	// unit, as up to v1.34.x: on a line shared with other slaves that answers
	// their requests too (a handler that returns ErrNoResponse for them avoids
	// it), so set it there. On rtuovertcp, rtuoverudp and asciiovertcp the
	// empty set serves every unit, as a gateway does. On tcp, tcp+tls and udp a
	// set that is not empty is a configuration error. It is a set rather than a
	// slice so that ServerConfig stays comparable with ==. Since v1.35.0.
	UnitIDs UnitIDSet
}

// CoilsRequest is passed to HandleCoils for both read (FC01) and write (FC05/FC15) requests.
//
// When IsWrite is true, Args contains the coil values to write and the handler should
// apply them. When IsWrite is false, the handler should return the current values.
// Note that FC05 (write single coil) and FC15 (write multiple coils) both map to
// IsWrite=true — the handler cannot distinguish between them.
type CoilsRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	Addr         uint16
	Quantity     uint16
	IsWrite      bool
	Args         []bool
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// DiscreteInputsRequest is passed to HandleDiscreteInputs for read requests (FC02).
// Discrete inputs are read-only by definition, so there is no IsWrite field.
type DiscreteInputsRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	Addr         uint16
	Quantity     uint16
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// HoldingRegistersRequest is passed to HandleHoldingRegisters for both read (FC03)
// and write (FC06/FC16) requests.
//
// When IsWrite is true, Args contains the register values to write and the handler
// should apply them. When IsWrite is false, the handler should return the current
// values. Note that FC06 (write single register) and FC16 (write multiple registers)
// both map to IsWrite=true — the handler cannot distinguish between them.
type HoldingRegistersRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	Addr         uint16
	Quantity     uint16
	IsWrite      bool
	Args         []uint16
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// InputRegistersRequest is passed to HandleInputRegisters for read requests (FC04).
// Input registers are read-only by definition, so there is no IsWrite field.
type InputRegistersRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	Addr         uint16
	Quantity     uint16
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// ErrNoResponse is returned by a handler method to leave the request unanswered:
// the server sends nothing and keeps the connection, so the client runs into its
// timeout. It is how a server models a device that stays silent, such as the
// units behind a gateway that received a broadcast (unit id 0), or one that is
// simulated as unresponsive. Requests the client sent after it are served as usual.
//
// It has this meaning only when returned by a handler; no client method returns it.
var ErrNoResponse = errors.New("modbus: no response")

// RequestHandler is the interface implemented by the application to serve Modbus
// requests. Each connected client is served in its own goroutine, so handler
// methods may be called concurrently from different client goroutines.
// Implementations must be safe for concurrent use (e.g. use sync.Mutex or
// other synchronization when accessing shared state).
//
// Each handler method receives a context that is cancelled when the client
// disconnects (also while the handler is running; a client that merely shuts
// down its sending side counts as disconnected), when the server stops and
// when the application closes the connection (Server.CloseConnection). A
// handler method that panics is stopped there and logged at error level with
// its stack; the client receives a ServerDeviceFailure exception response,
// and the connection and the server go on. One that calls runtime.Goexit
// ends the connection's goroutine: the request is not answered, its outcome
// is reported to ServerMetrics.OnError with ErrCallbackExited, and the
// connection is closed (CloseCallbackExited); the server goes on.
//
// Why the context ended. context.Cause of a cancelled handler context (and of
// the context ServerConfig.Authorizer and ServerConfig.ConnectionAuthorizer
// receive, which is the same) says which event cancelled it first:
// ErrServerStopped for Shutdown or Stop, ErrConnectionClosed for
// Server.CloseConnection, and an error matching ErrConnectionEnded for any
// other end of the connection, the client's disconnect among them. ctx.Err()
// is context.Canceled in each case, as before v1.25.0. The first two are the
// events that end a decision of the server's own decision points (see
// ErrDecisionEnded); a client that leaves does not end one. A cause keeps the
// first event: one whose client left and whose server then stopped keeps
// ErrConnectionEnded. A handler that decides something itself, and must not
// grant once the server stopped, asks DecisionEnded after its decision,
// which reports the server's state when it is called. Since v1.25.0.
//
// Request identity. Every request struct carries ConnectionID and RequestSeq,
// the identifiers the server's own reports give the request:
// AuthorizationRequest, AuthorizationDecisionEvent, ServerPDUExchange,
// ProtocolViolation. A handler that reports something of its own about a
// request (an application-level fact, an audit record) puts them in it, so
// that it joins the server's reports of the same request by key. They are
// per process and per connection respectively (see ConnectionID and
// AuthorizationRequest.RequestSeq), for correlation, not for metric labels.
// They cost nothing when unused. Since v1.25.0.
//
// An error returned by a handler method is sent to the client as the matching
// Modbus exception (ServerDeviceFailure when there is none), with one exception:
// ErrNoResponse makes the server send nothing at all. The server calls the
// error's methods (Is, Unwrap) to choose the exception; one that does not
// return normally is logged the same way and answered with ServerDeviceFailure.
//
// Ownership. The slices in a request (Args, WriteValues, Data, Requests,
// Records) are the handler's: the server made them for this call and does not
// use them again. A slice, or a response struct, that a handler returns is read
// by the server after the handler has returned, while it encodes the response,
// and not kept after that: return a copy of shared state, not a view of it
// (h.regs[a:b]) that another call may be writing to. This holds for the
// optional handler interfaces as well.
//
// Stopping the server from a handler. A handler method may call Stop or
// Shutdown, and so may a method of ServerConfig.Metrics (ServerMetrics and
// its optional extensions: ConnectionMetrics, ConnectionLifecycleMetrics,
// ConnectionCloseMetrics, TLSHandshakeMetrics, AcceptErrorMetrics,
// ProtocolViolationMetrics, ServerConnectionMetrics,
// AuthorizationDecisionMetrics), ServerConfig.AllowClient,
// ServerConfig.PDUTap, ServerConfig.Authorizer,
// ServerConfig.ConnectionAuthorizer and the Logger.
// The call stops the server as a call from any other goroutine does: it stops
// accepting, cancels the context of every connection and closes the
// listener and the client sockets. Then it waits for the server's goroutines,
// the handlers running for other connections included, until at most one
// connection (or a goroutine that delivers the events of the accept loop:
// the one of its reports, for a ConnectionMetrics, ServerConnectionMetrics
// or AcceptErrorMetrics method, or the one of its log entries, for a log
// entry of a refusal or a failed Accept) still runs: the one it was called
// on. Since v1.34.0 these are two goroutines: a Stop called from one waits
// for the other, within ServerConfig.StopTimeout. It leaves that one running and counts it in
// AbandonedCallbacks until it returns (and in AbandonedCallbacksTotal).
// Stop returns then, and within ServerConfig.StopTimeout in any case.
// Shutdown also returns when its context ends, and at once when that
// context is already done: Shutdown with the handler's own context, which the
// shutdown cancels, returns context.Canceled without waiting.
//
// The server recognises such a call by the frame through which the library
// called the application's code, not by the goroutine (since v1.32.0; up to
// v1.31.0 it compared goroutine identifiers): it can tell that it was called
// from a callback, not of which connection, nor of which server or client. A
// Stop or Shutdown called from a callback of another server or of a client
// therefore also leaves one of its connections running, counted, when one is
// still in a callback. One called on a goroutine that a callback started and
// waits for is not recognised: it waits for that callback, as for any other,
// until StopTimeout.
//
// When the call returns, the listener and the client sockets are closed and
// every other goroutine of the server has ended. The caller's connection is
// still served on the caller's goroutine until the request in progress is
// complete: that request is not answered (its connection is closed), its
// handler is still called, with its context cancelled, when the call came
// from OnRequest or OnAuthorizationDecision (but not when ServerConfig.
// Authorizer is still to decide: a decision made after the stop refuses), and
// its outcome is reported to ServerMetrics as usual. Then
// no further request of the connection is dispatched and its goroutines end;
// they may still write log entries. A Stop on any other goroutine (go
// srv.Stop() from a handler, say) waits for them too, and so for the handler
// that started it to return, until StopTimeout.
type RequestHandler interface {
	HandleCoils(ctx context.Context, req *CoilsRequest) (res []bool, err error)
	HandleDiscreteInputs(ctx context.Context, req *DiscreteInputsRequest) (res []bool, err error)
	HandleHoldingRegisters(ctx context.Context, req *HoldingRegistersRequest) (res []uint16, err error)
	HandleInputRegisters(ctx context.Context, req *InputRegistersRequest) (res []uint16, err error)
}

// MaskWriteRequest is passed to MaskWriteHandler.HandleMaskWrite for FC22
// (Mask Write Register) requests.
type MaskWriteRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	Addr         uint16
	AndMask      uint16
	OrMask       uint16
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// MaskWriteHandler is an optional interface for serving FC22 (Mask Write Register).
// If the RequestHandler also implements MaskWriteHandler, the server dispatches
// FC22 requests to HandleMaskWrite instead of returning Illegal Function.
type MaskWriteHandler interface {
	HandleMaskWrite(ctx context.Context, req *MaskWriteRequest) error
}

// ReadWriteRegistersRequest is passed to ReadWriteHandler.HandleReadWriteRegisters
// for FC23 (Read/Write Multiple Registers) requests.
type ReadWriteRegistersRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	ReadAddr     uint16
	ReadQty      uint16
	WriteAddr    uint16
	WriteValues  []uint16
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// ReadWriteHandler is an optional interface for serving FC23 (Read/Write Multiple
// Registers). If the RequestHandler also implements ReadWriteHandler, the server
// dispatches FC23 requests to HandleReadWriteRegisters instead of returning
// Illegal Function.
type ReadWriteHandler interface {
	HandleReadWriteRegisters(ctx context.Context, req *ReadWriteRegistersRequest) (readValues []uint16, err error)
}

// ExceptionStatusRequest is passed to ExceptionStatusHandler for FC07 requests.
type ExceptionStatusRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// ExceptionStatusHandler is an optional interface for serving FC07 (Read Exception
// Status). The spec labels this "Serial Line only," but it is supported on all
// transports because it can traverse gateways transparently.
type ExceptionStatusHandler interface {
	HandleExceptionStatus(ctx context.Context, req *ExceptionStatusRequest) (uint8, error)
}

// CommEventCounterRequest is passed to CommEventCounterHandler for FC0B requests.
type CommEventCounterRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// CommEventCounterHandler is an optional interface for serving FC0B (Get Comm Event
// Counter). The spec labels this "Serial Line only," but it is supported on all
// transports because it can traverse gateways transparently.
type CommEventCounterHandler interface {
	HandleCommEventCounter(ctx context.Context, req *CommEventCounterRequest) (*CommEventCounterResponse, error)
}

// CommEventLogRequest is passed to CommEventLogHandler for FC0C requests.
type CommEventLogRequest struct {
	ClientAddr   string
	ClientRole   string
	UnitID       uint8
	FunctionCode FunctionCode
	// ConnectionID and RequestSeq identify the request as the server's own
	// reports do (see RequestHandler, "Request identity"). Since v1.25.0.
	ConnectionID ConnectionID
	RequestSeq   uint64
}

// CommEventLogHandler is an optional interface for serving FC0C (Get Comm Event
// Log). The spec labels this "Serial Line only," but it is supported on all
// transports because it can traverse gateways transparently.
type CommEventLogHandler interface {
	HandleCommEventLog(ctx context.Context, req *CommEventLogRequest) (*CommEventLogResponse, error)
}

// Modbus server object.
type Server struct {
	conf    ServerConfig
	logger  *logger
	lock    sync.Mutex
	started bool
	handler RequestHandler
	metrics ServerMetrics
	// The optional extensions of metrics the server looks for on
	// every connection or request, found once by NewServer (nil: not
	// implemented).
	tlsMetrics       TLSHandshakeMetrics
	acceptMetrics    AcceptErrorMetrics
	violationMetrics ProtocolViolationMetrics
	connMetrics      ServerConnectionMetrics
	decisionMetrics  AuthorizationDecisionMetrics
	// tcpClients holds the sockets of the connected clients.
	tcpClients []net.Conn
	// tlsPending holds, oldest first, the sockets of tcpClients whose TLS
	// handshake has not completed (tcp+tls only).
	tlsPending []net.Conn
	// pendingIDs holds the ConnectionID of every socket in tlsPending, for
	// the report of one that is evicted.
	pendingIDs map[net.Conn]ConnectionID
	// conns holds every connection of tcpClients by its ConnectionID, for
	// CloseConnection.
	conns         map[ConnectionID]*serverConn
	transportType transportType
	// tlsConfig is the TLS configuration of a tcp+tls server, built by
	// NewServer (see ServerConfig.ConfigureTLS) and never changed.
	tlsConfig *tls.Config

	// run is what the last Start created. The fields below it are copies of its
	// members, written by Start under lock and kept after the server has stopped.
	run         *serverRun
	wg          *runGroup
	tcpListener net.Listener
	stopCancel  context.CancelCauseFunc
	stopCtx     context.Context

	// listen opens the listener of Start; nil is net.Listen. Tests replace it
	// with an in-memory listener.
	listen func(network, address string) (net.Listener, error)
	// listenPacket opens the socket of a datagram server in Start; nil is
	// net.ListenPacket. udpConn is the socket the last Start opened.
	listenPacket func(network, address string) (net.PacketConn, error)
	udpConn      net.PacketConn

	// framesDropped counts the request frames dropped without being served
	// (see FramesDropped).
	framesDropped atomic.Uint64
	// filterUnits: ServerConfig.UnitIDs is not empty, and a frame for
	// another unit is dropped (see otherUnit).
	filterUnits bool

	// evictedHandshakes counts the connections closed to make room for a
	// newer one (RejectTLSHandshakeEvicted) whose goroutine has not ended:
	// their handshake may still be running the application's code. Guarded
	// by lock; it outlives a Start..Stop cycle, as tcpClients does.
	evictedHandshakes uint
	// The admission of connections by source, for MaxPendingPerHost (see
	// admit). admittingBySource counts the connections of tcpClients in
	// admission (serverConn.admitting), runningBySource those of them that
	// started it (serverConn.running), and evictedBySource the connections
	// of evictedHandshakes. waitingBySource holds, oldest first, the
	// connections in admission that wait for their turn. admitSeq numbers
	// the connections admitted (serverConn.seq). Guarded by lock.
	admittingBySource map[string]uint
	runningBySource   map[string]uint
	evictedBySource   map[string]uint
	waitingBySource   map[string][]*serverConn
	admitSeq          uint64

	// acceptLogDropped counts the log entries of the accept loop dropped
	// while the Logger was busy or after the run stopped, and
	// acceptReportsDropped the reports of the accept loop (refused
	// connections, failed accepts), security events, dropped while the
	// application's metrics were busy or after the run stopped (see
	// acceptLane).
	acceptLogDropped     atomic.Uint64
	acceptReportsDropped atomic.Uint64

	// readerLogDropped counts the log entries the readers of connections
	// dropped (see serveConn).
	readerLogDropped atomic.Uint64

	// abandonedCloses counts the closes of client connections that a
	// Shutdown gave up on when its context ended: TLS connections whose
	// close_notify had not been written, whose sockets it then closed.
	abandonedCloses atomic.Uint64

	// tlsPastDeadline and tlsPastDeadlineTotal count the TLS handshakes
	// still running past TLSHandshakeTimeout (see TLSHandshakesPastDeadline).
	tlsPastDeadline      atomic.Int64
	tlsPastDeadlineTotal atomic.Uint64

	// abandonedCallbacks counts the shares of stopped cycles whose callbacks
	// still ran when a Shutdown gave up on them, until they end (see
	// AbandonedCallbacks).
	abandonedCallbacks atomic.Int64
	// abandonedCallbacksTotal counts, since NewServer, the shares added to
	// abandonedCallbacks.
	abandonedCallbacksTotal atomic.Uint64

	// allowHook, authHook and connAuthHook bound the calls of
	// ServerConfig.AllowClient, ServerConfig.Authorizer and
	// ServerConfig.ConnectionAuthorizer (see decisionHook).
	allowHook, authHook, connAuthHook decisionHook
}

// serverRun groups what belongs to one Start..Stop cycle. Every goroutine of a
// cycle is handed its serverRun and uses nothing else to reach the listener,
// the stop context or the WaitGroup: a Server that is started again gets a new
// one, and goroutines of the previous cycle that are still winding down (after
// a Shutdown whose context expired) cannot mix with the new cycle.
type serverRun struct {
	ctx context.Context
	// cancel cancels ctx with ErrServerStopped as its cause (Shutdown).
	cancel   context.CancelCauseFunc
	listener net.Listener
	// closer ends what the run serves on: the listener, or an rtu server's
	// serial port.
	closer io.Closer
	// wg counts the accept loop, the client goroutines and the goroutines
	// that deliver the events of the accept loop (reports, log) of this
	// cycle.
	wg *runGroup
	// reports takes the reports of the accept loop to the application's
	// metrics, log its log entries to the Logger (see acceptLane).
	reports acceptLane
	log     acceptLane
	// abandoned is set when a Shutdown of this cycle returned because its
	// context ended: what is still queued for the application is dropped.
	abandoned atomic.Bool
	// failed is closed once the serial line the run serves has failed, with
	// failure the reason (see Server.Wait). Set in Start.
	failed  chan struct{}
	failure error
}

// runShare is one count of serverRun.wg: one connection (its goroutine and
// the goroutine that reads its requests), or the goroutine of a lane of the
// accept loop (serverRun.reports, serverRun.log).
// Its fields other than wg are guarded by wg.mu.
type runShare struct {
	wg   *runGroup
	once sync.Once
	// released is set when a Shutdown called from a callback stopped waiting
	// for the share, the one it leaves running (see Server.Shutdown): the
	// share's goroutines then make no further callback that the shutdown
	// did not wait for: no request is dispatched and no response is written.
	released atomic.Bool
	// abandoned is set when a Shutdown gave up on the share while it ran:
	// it is counted in Server.AbandonedCallbacks until it ends.
	abandoned bool
}

// done gives the share's count back to wg, once.
func (s *runShare) done() { s.once.Do(func() { s.wg.doneShare(s) }) }

// NewServer returns a new modbus server for conf and reqHandler, or a
// *ConfigurationError for a configuration it cannot use. It copies conf: a
// field changed after NewServer returns has no effect on the server. The
// optional extensions of conf.Metrics are found here, once (see
// Server.MetricsExtensions).
func NewServer(conf *ServerConfig, reqHandler RequestHandler) (
	ms *Server, err error) {
	if conf == nil {
		return nil, newConfigurationError("conf", "must not be nil")
	}
	if reqHandler == nil {
		return nil, newConfigurationError("reqHandler", "must not be nil")
	}
	var serverType string
	var splitURL []string

	ms = &Server{
		conf:    *conf,
		handler: reqHandler,
		metrics: conf.Metrics,
		wg:      &runGroup{},
	}
	ms.tlsMetrics, _ = conf.Metrics.(TLSHandshakeMetrics)
	ms.acceptMetrics, _ = conf.Metrics.(AcceptErrorMetrics)
	ms.violationMetrics, _ = conf.Metrics.(ProtocolViolationMetrics)
	ms.connMetrics, _ = conf.Metrics.(ServerConnectionMetrics)
	ms.decisionMetrics, _ = conf.Metrics.(AuthorizationDecisionMetrics)

	splitURL = strings.SplitN(ms.conf.URL, "://", 2)
	if len(splitURL) == 2 {
		serverType = splitURL[0]
		ms.conf.URL = splitURL[1]
	}

	ms.logger = newLogger(
		fmt.Sprintf("modbus-server(%s)", ms.conf.URL), ms.conf.Logger)

	if ms.conf.URL == "" {
		ms.logger.Errorf("missing host part in URL '%s'", conf.URL)
		err = newConfigurationError("URL", "missing host")
		return
	}

	if ms.conf.FirstRequestTimeout < 0 {
		return nil, newConfigurationError("FirstRequestTimeout", "must not be negative")
	}
	if ms.conf.FrameTimeout < 0 {
		return nil, newConfigurationError("FrameTimeout", "must not be negative")
	}
	if ms.conf.StopTimeout < 0 {
		return nil, newConfigurationError("StopTimeout", "must not be negative")
	}
	if ms.conf.StopTimeout == 0 {
		ms.conf.StopTimeout = defaultStopTimeout
	}
	if ms.conf.StopTimeout > MaxStopTimeout {
		return nil, newConfigurationError("StopTimeout", fmt.Sprintf("must not exceed MaxStopTimeout (%v)", MaxStopTimeout))
	}
	if ms.conf.TLSHandshakeTimeout > MaxTimeout {
		return nil, newConfigurationError("TLSHandshakeTimeout", fmt.Sprintf("must not exceed MaxTimeout (%v)", MaxTimeout))
	}
	for _, h := range []struct {
		hook  *decisionHook
		field string
		name  string
		d     time.Duration
	}{
		{&ms.allowHook, "AllowClientTimeout", "ServerConfig.AllowClient", ms.conf.AllowClientTimeout},
		{&ms.authHook, "AuthorizerTimeout", "RequestAuthorizer.AuthorizeRequest", ms.conf.AuthorizerTimeout},
		{&ms.connAuthHook, "ConnectionAuthorizerTimeout", "ConnectionAuthorizer.AuthorizeConnection", ms.conf.ConnectionAuthorizerTimeout},
	} {
		if h.hook.bound, err = decisionTimeout(h.field, h.d); err != nil {
			return nil, err
		}
		h.hook.name = h.name
	}

	switch serverType {
	case "tcp":
		if ms.conf.Timeout == 0 {
			ms.conf.Timeout = 120 * time.Second
		}
		if ms.conf.MaxClients == 0 {
			ms.conf.MaxClients = 10
		}
		if ms.conf.ConnectionAuthorizer != nil {
			return nil, newConfigurationError("ConnectionAuthorizer", "requires the tcp+tls scheme")
		}
		if ms.conf.ConfigureTLS != nil {
			return nil, newConfigurationError("ConfigureTLS", "requires the tcp+tls scheme")
		}
		ms.transportType = modbusTCP

	case "tcp+tls":
		if ms.conf.Timeout == 0 {
			ms.conf.Timeout = 120 * time.Second
		}
		if ms.conf.MaxClients == 0 {
			ms.conf.MaxClients = 10
		}
		if ms.conf.TLSHandshakeTimeout == 0 {
			ms.conf.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
		}
		if ms.conf.TLSServerCert == nil {
			ms.logger.Errorf("missing server certificate")
			err = newConfigurationError("TLSServerCert", "required for tcp+tls scheme")
			return
		}
		if ms.conf.TLSClientCAs == nil {
			ms.logger.Errorf("missing CA/client certificates")
			err = newConfigurationError("TLSClientCAs", "required for tcp+tls scheme")
			return
		}
		if ms.tlsConfig, err = newServerTLSConfig(&ms.conf); err != nil {
			return nil, err
		}
		ms.transportType = modbusTCPOverTLS

	case "rtuovertcp", "asciiovertcp":
		if err = refuseFields(serverType, &ms.conf, tlsFields, serialFields); err != nil {
			return nil, err
		}
		if ms.conf.Timeout == 0 {
			ms.conf.Timeout = 120 * time.Second
		}
		if ms.conf.MaxClients == 0 {
			ms.conf.MaxClients = 10
		}
		ms.transportType = modbusRTUOverTCP
		if serverType == "asciiovertcp" {
			ms.transportType = modbusASCIIOverTCP
		}

	case "rtu", "ascii":
		if serverType == "ascii" {
			err = refuseFields(serverType, &ms.conf, connectionFields, tlsFields)
			if err == nil && ms.conf.UnitIDs.IsEmpty() {
				// One slave address on the line (MODBUS over Serial Line
				// V1.02, 2.2): without it the server would answer the
				// frames of every other slave.
				err = newConfigurationError("UnitIDs", "required for the ascii scheme: the unit addresses this server answers")
			}
		} else {
			err = refuseTLS(&ms.conf)
		}
		if err != nil {
			return nil, err
		}
		if ms.conf.Timeout == 0 {
			ms.conf.Timeout = time.Second
		}
		if ms.conf.Speed == 0 {
			ms.conf.Speed = 19200
		}
		if err = checkSerialLine(ms.conf.SerialFlowControl, ms.conf.SerialRS485); err != nil {
			return nil, err
		}
		// The client's defaults: 2 stop bits when no parity is used, 1
		// with parity (MODBUS over Serial Line V1.02, 2.5.1 for RTU, 2.5.2
		// for ASCII). Up to v1.34.x an rtu server left the stop bits to
		// the port (1) without parity; an explicit StopBits is kept.
		if ms.conf.StopBits == 0 {
			ms.conf.StopBits = 1
			if ms.conf.Parity == ParityNone {
				ms.conf.StopBits = 2
			}
		}
		ms.transportType = modbusRTU
		if serverType == "ascii" {
			// The 10-bit character of ASCII mode: 7 data bits (2.5.2).
			if ms.conf.DataBits == 0 {
				ms.conf.DataBits = 7
			}
			ms.transportType = modbusASCII
		}

	case "udp", "rtuoverudp":
		if err = refuseFields(serverType, &ms.conf, connectionFields, tlsFields, serialFields); err != nil {
			return nil, err
		}
		if ms.conf.Timeout == 0 {
			ms.conf.Timeout = time.Second
		}
		ms.transportType = modbusTCPOverUDP
		if serverType == "rtuoverudp" {
			ms.transportType = modbusRTUOverUDP
		}

	default:
		err = newConfigurationError("URL", fmt.Sprintf("unsupported scheme %q", serverType))
		return
	}

	if err = ms.setUnitIDs(serverType); err != nil {
		return nil, err
	}

	return
}

// refuseTLS returns a configuration error when conf sets a hook of the
// tcp+tls scheme: ConnectionAuthorizer and ConfigureTLS decide on, and
// configure, the TLS of a connection, which no other scheme has.
func refuseTLS(conf *ServerConfig) error {
	if conf.ConnectionAuthorizer != nil {
		return newConfigurationError("ConnectionAuthorizer", "requires the tcp+tls scheme")
	}
	if conf.ConfigureTLS != nil {
		return newConfigurationError("ConfigureTLS", "requires the tcp+tls scheme")
	}
	return nil
}

// fieldGroup names a group of ServerConfig fields that apply to some schemes
// only.
type fieldGroup uint8

const (
	// connectionFields apply to the schemes with connections (tcp, tcp+tls,
	// rtuovertcp, asciiovertcp): admission and the timeouts of a connection.
	// A datagram server admits no connection, and has none to filter by its
	// address (the source address of a datagram is not authenticated) or to
	// time out; a serial line has none either.
	connectionFields fieldGroup = iota
	// tlsFields apply to tcp+tls only.
	tlsFields
	// serialFields apply to a serial line (rtu, ascii) only.
	serialFields
)

// refuseFields returns a configuration error naming the first field of
// groups that conf sets: those fields do not apply to scheme. The schemes new
// in v1.35.0 refuse every field that does not apply to them; tcp and rtu
// ignore them, as they did before.
func refuseFields(scheme string, conf *ServerConfig, groups ...fieldGroup) error {
	why := "does not apply to the " + scheme + " scheme"
	for _, g := range groups {
		var fields []struct {
			field string
			set   bool
		}
		switch g {
		case connectionFields:
			fields = []struct {
				field string
				set   bool
			}{
				{"MaxClients", conf.MaxClients != 0},
				{"MaxClientsPerHost", conf.MaxClientsPerHost != 0},
				{"MaxPendingPerHost", conf.MaxPendingPerHost != 0},
				{"AllowClient", conf.AllowClient != nil},
				{"AllowClientTimeout", conf.AllowClientTimeout != 0},
				{"FirstRequestTimeout", conf.FirstRequestTimeout != 0},
				{"FrameTimeout", conf.FrameTimeout != 0},
			}
		case tlsFields:
			fields = []struct {
				field string
				set   bool
			}{
				{"TLSServerCert", conf.TLSServerCert != nil},
				{"TLSClientCAs", conf.TLSClientCAs != nil},
				{"TLSHandshakeTimeout", conf.TLSHandshakeTimeout != 0},
				{"ConnectionAuthorizerTimeout", conf.ConnectionAuthorizerTimeout != 0},
				{"ConnectionAuthorizer", conf.ConnectionAuthorizer != nil},
				{"ConfigureTLS", conf.ConfigureTLS != nil},
			}
		case serialFields:
			fields = []struct {
				field string
				set   bool
			}{
				{"Speed", conf.Speed != 0},
				{"DataBits", conf.DataBits != 0},
				{"Parity", conf.Parity != ParityNone},
				{"StopBits", conf.StopBits != 0},
				{"SerialFlowControl", conf.SerialFlowControl != ""},
				{"SerialRS485", conf.SerialRS485 != (serial.RS485Config{})},
				{"SerialVerifySettings", conf.SerialVerifySettings},
			}
		}
		for _, f := range fields {
			if f.set {
				return newConfigurationError(f.field, why)
			}
		}
	}
	return nil
}

// setUnitIDs checks ServerConfig.UnitIDs for scheme. On tcp, tcp+tls and
// udp, whose masters expect an answer from the server whatever the unit, a
// set that is not empty is refused: a gateway's handler decides there.
// NewUnitIDSet has checked each unit.
func (ms *Server) setUnitIDs(scheme string) error {
	if ms.conf.UnitIDs.IsEmpty() {
		return nil
	}
	if ms.transportType == modbusTCP || ms.transportType == modbusTCPOverTLS || ms.transportType == modbusTCPOverUDP {
		return newConfigurationError("UnitIDs", "does not apply to the "+scheme+" scheme: its master expects an answer to every unit")
	}
	ms.filterUnits = true
	return nil
}

// otherUnit reports whether unit, a request's unit id, is another slave's:
// UnitIDs is set and holds neither it nor is it the broadcast address 0.
func (ms *Server) otherUnit(unit uint8) bool {
	return ms.filterUnits && unit != 0 && !ms.conf.UnitIDs.Contains(unit)
}

// Start begins accepting client connections. It is safe to call multiple times;
// subsequent calls on an already-started server are no-ops. A server that has
// been stopped can be started again.
func (ms *Server) Start() (err error) {
	ms.lock.Lock()
	defer ms.lock.Unlock()

	if ms.started {
		return
	}

	run := &serverRun{wg: &runGroup{}, failed: make(chan struct{})}
	run.ctx, run.cancel = context.WithCancelCause(context.Background())
	ms.stopCtx, ms.stopCancel = run.ctx, run.cancel

	switch ms.transportType {
	case modbusTCP, modbusTCPOverTLS, modbusRTUOverTCP, modbusASCIIOverTCP:
		listen := ms.listen
		if listen == nil {
			listen = net.Listen
		}
		run.listener, err = listen("tcp", ms.conf.URL)
		if err != nil {
			run.cancel(ErrServerStopped)
			return
		}
		ms.tcpListener = run.listener
		// The accept loop is part of what Stop and Shutdown wait for. It
		// runs no application code.
		run.wg.Add(1)
		go ms.acceptTCPClients(run)
		run.closer = run.listener

	case modbusRTU, modbusASCII:
		spw := newSerialPortWrapper(&serialPortConfig{
			Device: ms.conf.URL, Speed: ms.conf.Speed, DataBits: ms.conf.DataBits, Parity: ms.conf.Parity,
			StopBits: ms.conf.StopBits, VerifySettings: ms.conf.SerialVerifySettings,
			FlowControl: ms.conf.SerialFlowControl, RS485: ms.conf.SerialRS485,
		})
		if err = spw.Open(); err != nil {
			run.cancel(ErrServerStopped)
			return
		}
		run.closer = spw
		// The transport is made here, before Start returns: making it
		// discards what the port received before (stale bytes), and a
		// request the master sends once Start returned must not be.
		var lt lineTransport
		if ms.transportType == modbusRTU {
			rt := inttrans.NewRTU(spw, ms.conf.URL, ms.conf.Speed, ms.conf.Timeout,
				newLogger(fmt.Sprintf("rtu-server(%s)", ms.conf.URL), ms.conf.Logger))
			rt.OnDropped = ms.frameDropped
			lt = rt
		} else {
			al := inttrans.NewASCIILine(spw, ms.conf.Timeout,
				newLogger(fmt.Sprintf("ascii-server(%s)", ms.conf.URL), ms.conf.Logger))
			al.OnDropped = ms.frameDropped
			lt = al
		}
		run.wg.Add(1)
		go ms.serveLine(run, lt, ConnectionID(connid.Next()), new(uint64))

	case modbusTCPOverUDP, modbusRTUOverUDP:
		listen := ms.listenPacket
		if listen == nil {
			listen = net.ListenPacket
		}
		pc, lerr := listen("udp", ms.conf.URL)
		if lerr != nil {
			run.cancel(ErrServerStopped)
			return lerr
		}
		ms.udpConn = pc
		run.closer = pc
		ms.startDatagrams(run, pc)

	default:
		run.cancel(ErrServerStopped)
		err = ErrConfigurationError
		return
	}

	ms.run = run
	ms.wg = run.wg
	ms.started = true

	return
}

// Shutdown gracefully shuts down the server. It stops accepting new
// connections, cancels all per-connection contexts, closes client sockets,
// and waits for the accept loop and the in-flight handler goroutines to exit.
// A request a client sent ahead and the server had read but not yet
// dispatched is not dispatched after the stop, and a decision that returns
// after it refuses (see ErrDecisionEnded).
// If ctx expires before all handlers finish, Shutdown returns ctx.Err().
// Whatever ctx, Shutdown waits at most ServerConfig.StopTimeout: it then
// returns an error matching context.DeadlineExceeded, as if ctx had ended
// (since v1.31.0; up to v1.30.0 a Shutdown whose context did not end, and
// Stop, waited without a bound for a callback that ignored the stop).
//
// A Shutdown that returned because ctx ended, or StopTimeout passed, leaves
// only the application's
// callbacks that ignored the stop, each on its own goroutine (a connection's,
// or one that delivers the accept loop's events): no goroutine of the
// library waits for them, and the connection's reader ends even when the
// request queue is full. They are counted in AbandonedCallbacks until they
// return. Since v1.29.0; up to v1.28.0 a goroutine waited for them on
// Shutdown's behalf, and a reader with a full queue waited for its callback.
//
// The client sockets are closed without the server's lock and concurrently:
// the close of a tcp+tls connection first sends close_notify, which a peer
// that does not read holds for up to the 5 s write deadline crypto/tls sets,
// and n such peers cost one such wait, not n. When ctx ends first, Shutdown
// closes the sockets under the TLS connections whose close_notify has not
// been sent, and returns ctx.Err(); the peer then sees the connection end
// without close_notify.
//
// Only the first Shutdown or Stop of a Start..Stop cycle waits. A call made
// while that one is still waiting, or after it returned because its context
// ended, finds the server stopped and returns nil at once, although handler
// goroutines of the cycle may still be running; nothing else waits for them.
//
// Shutdown may be called from the application's code that the server runs: a
// RequestHandler method, a method of ServerConfig.Metrics (ServerMetrics or
// one of its optional extensions), ServerConfig.AllowClient,
// ServerConfig.PDUTap, ServerConfig.Authorizer,
// ServerConfig.ConnectionAuthorizer, the Logger. It
// then waits for the goroutines of the server until at most one connection,
// or one of the goroutines that deliver the events of the accept loop, still
// runs (the one it was called on), and leaves that one running, counted in
// AbandonedCallbacks (see RequestHandler, "Stopping the server from a
// handler"). When ctx is already
// done once the listener and the client sockets are closed, as the context a
// handler received is (the shutdown cancels it), such a call returns ctx.Err()
// without waiting.
func (ms *Server) Shutdown(ctx context.Context) error {
	// Called from a callback the library made (of this server, or of
	// another server or client): it must not wait for the goroutine it runs
	// on. Which one it cannot tell (see package appframe).
	inside := appframe.Inside()
	ms.lock.Lock()
	if !ms.started {
		ms.lock.Unlock()
		return nil
	}
	ms.started = false
	run := ms.run
	run.cancel(ErrServerStopped)

	listenErr := run.closer.Close()
	socks := slices.Clone(ms.tcpClients)
	ms.lock.Unlock()

	// The sockets are closed outside the lock: the close of a TLS connection
	// writes close_notify, which waits for a peer that does not read.
	closing := closeClients(socks)

	if inside {
		if err := ctx.Err(); err != nil {
			ms.abandon(run, closing, false)
			return err
		}
	}

	// The library's bound: the drain ends at StopTimeout whatever ctx. No
	// goroutine waits for the cycle on Shutdown's behalf: when ctx ends or
	// StopTimeout passes first, what is left of the cycle is the
	// application's code that ignored the stop, each on its own goroutine,
	// and nothing of the library beside it (C11).
	//
	// Called from a callback, Shutdown waits until at most one share of the
	// cycle runs (its caller's, when it was called from one of this
	// server's callbacks), and leaves that one running, counted.
	bound := time.NewTimer(ms.conf.StopTimeout)
	defer bound.Stop()
	closed := func() <-chan struct{} { return closing.done }
	drained := run.wg.Zero
	if inside {
		drained = run.wg.AtMostOneShare
	}
	for _, ended := range []func() <-chan struct{}{closed, drained} {
		select {
		case <-ended():
		case <-ctx.Done():
			ms.abandon(run, closing, false)
			return ctx.Err()
		case <-bound.C:
			ms.abandon(run, closing, false)
			return &stopTimeoutError{bound: ms.conf.StopTimeout}
		}
	}
	if inside {
		// The share left running, if any, makes no further callback.
		ms.abandon(run, closing, true)
	}
	return listenErr
}

// stopTimeoutError is the error of a Shutdown or Stop that stopped waiting at
// ServerConfig.StopTimeout. It matches context.DeadlineExceeded.
type stopTimeoutError struct{ bound time.Duration }

func (e *stopTimeoutError) Error() string {
	return fmt.Sprintf("modbus: the server had not stopped after StopTimeout (%v): what still ran is abandoned", e.bound)
}

func (e *stopTimeoutError) Unwrap() error { return context.DeadlineExceeded }

// abandon is what a Shutdown does when its context ended or StopTimeout
// passed before the cycle did, or what a Shutdown called from a callback
// does once at most one share runs: nothing more is delivered for run, the
// closes still running are abandoned, and the callbacks still running are
// counted in abandonedCallbacks until they return, and in
// abandonedCallbacksTotal. With release they make no further callback.
func (ms *Server) abandon(run *serverRun, closing *clientsClosing, release bool) {
	run.abandoned.Store(true)
	run.wg.abandon(&ms.abandonedCallbacks, &ms.abandonedCallbacksTotal, release)
	ms.abandonCloses(closing)
}

// EventsDropped returns how many log entries and reports the server dropped
// since NewServer, because a bounded queue was full while the application's
// code was slow, or because the run they belonged to had stopped: the reports
// of the accept loop beyond the 64 waiting for delivery
// (ConnectionMetrics.OnConnectionRejected and ServerConnectionMetrics for a
// refusal, AcceptErrorMetrics), its log entries beyond the 64 waiting for the
// Logger, and the log entries of a connection's reader beyond 256 waiting for
// the connection's goroutine. It is the total: the reports it counts are
// also counted in SecurityEventsDropped. Each loss is also logged at warning
// level once delivery goes on. Since v1.30.0. Since v1.34.0 a refusal's
// report and its log entry wait apart, each in its own queue of 64, and each
// one dropped counts once (up to v1.33.x they waited together, and counted
// once for both).
func (ms *Server) EventsDropped() uint64 {
	return ms.acceptLogDropped.Load() + ms.acceptReportsDropped.Load() + ms.readerLogDropped.Load()
}

// SecurityEventsDropped returns how many security reports the server dropped
// since NewServer: the reports of the accept loop
// (ConnectionMetrics.OnConnectionRejected and ServerConnectionMetrics for a
// refused connection, AcceptErrorMetrics for a failed Accept) that found 64
// waiting while the application's metrics were busy, or that were left when
// the run stopped (see Server.Shutdown). A refusal counts once for both of
// its reports; when the run stops while OnConnectionRejected runs, the
// ServerConnectionMetrics report that would follow it is not made and counts
// once. Log entries, which the Logger takes
// in a queue of their own, never take the places of these reports, and are
// not counted here. A loss is counted when it happens; it is also logged at
// warning level once the reports go on. EventsDropped includes it. The other
// security reports of the server (TLSHandshakeMetrics,
// ProtocolViolationMetrics, AuthorizationDecisionMetrics, those of a served
// connection) are made on the connection's goroutine, without a queue, and
// are not counted here. Since v1.34.0.
func (ms *Server) SecurityEventsDropped() uint64 {
	return ms.acceptReportsDropped.Load()
}

// AbandonedCallbacks returns how many of the application's callbacks are
// still running that a Shutdown or Stop stopped waiting for: because its
// context ended or ServerConfig.StopTimeout passed (since v1.31.0), or
// because it was called from a callback (since v1.32.0: it then leaves one
// connection running, see RequestHandler, "Stopping the server from a
// handler"). Those of a connection (its RequestHandler, ServerMetrics,
// Authorizer, AllowClient, a Logger entry, …) count one per connection (on
// a serial line, one for the line; on a datagram server, one per request
// being served, at most 16), the
// delivery of the accept loop's reports (ConnectionMetrics,
// AcceptErrorMetrics, ServerConnectionMetrics for a refusal) one, and the
// delivery of its log entries one (since v1.34.0; up to v1.33.x one goroutine
// delivered both). Each is
// taken off when it returns, also after the server was started again. No
// goroutine of the library runs beside them: each runs on its connection's
// goroutine, or on the goroutine that delivered the event. Since v1.29.0.
// AbandonedCallbacksTotal counts them cumulatively.
func (ms *Server) AbandonedCallbacks() int {
	return int(ms.abandonedCallbacks.Load())
}

// AbandonedCallbacksTotal returns how many callbacks a Shutdown or Stop
// stopped waiting for since NewServer, as AbandonedCallbacks counts them,
// whether or not they have returned since. It never decreases. Since
// v1.32.0.
func (ms *Server) AbandonedCallbacksTotal() uint64 {
	return ms.abandonedCallbacksTotal.Load()
}

// TLSHandshakesPastDeadline returns the number of TLS handshakes of tcp+tls
// connections that are still running more than ServerConfig.TLSHandshakeTimeout
// plus 100 ms after they began. At the timeout the server closes the
// connection's socket, so what keeps such a handshake running is the
// application's code it calls: a verification callback of ConfigureTLS
// (VerifyPeerCertificate, VerifyConnection) or the private key of
// TLSServerCert. Such a handshake authorizes nothing (the connection is
// refused once it returns) and keeps the connection's slot until it
// returns. Since v1.33.0.
func (ms *Server) TLSHandshakesPastDeadline() int {
	return int(ms.tlsPastDeadline.Load())
}

// TLSHandshakesPastDeadlineTotal returns how many TLS handshakes have run
// past their deadline, as TLSHandshakesPastDeadline counts them, since
// NewServer, whether or not they have returned since. It never decreases.
// Since v1.33.0.
func (ms *Server) TLSHandshakesPastDeadlineTotal() uint64 {
	return ms.tlsPastDeadlineTotal.Load()
}

// AbandonedCloses returns how many closes of client connections a Shutdown
// gave up on when its context ended, since NewServer: TLS connections whose
// close_notify had not been written, whose sockets it then closed. It never
// decreases. Since v1.33.0 (counted, not exposed, since v1.31.0).
func (ms *Server) AbandonedCloses() uint64 {
	return ms.abandonedCloses.Load()
}

// clientsClosing is the close of the client sockets Shutdown found.
type clientsClosing struct {
	// tls are the TLS connections, closed concurrently; ended[i] is set when
	// the Close of tls[i] has returned.
	tls   []*tls.Conn
	ended []atomic.Bool
	// pending counts the closes that have not returned; done is closed when
	// it reaches zero.
	pending atomic.Int64
	done    chan struct{}
}

// closeClients closes socks, the client sockets of a server that is shutting
// down, and returns their closing, which is done once all have closed.
//
// A TCP socket, or one whose TLS handshake has not completed, closes at once.
// A TLS connection first sends close_notify, which crypto/tls bounds with a
// write deadline of 5 s, and which a peer that does not read holds for all of
// that time: each TLS connection is closed on a goroutine of its own, so that
// n such peers cost the shutdown one bound, not n of them.
func closeClients(socks []net.Conn) *clientsClosing {
	c := &clientsClosing{done: make(chan struct{})}
	for _, sock := range socks {
		if tc, ok := sock.(*tls.Conn); ok {
			c.tls = append(c.tls, tc)
			continue
		}
		_ = sock.Close()
	}
	c.ended = make([]atomic.Bool, len(c.tls))
	c.pending.Store(int64(len(c.tls)))
	if len(c.tls) == 0 {
		close(c.done)
	}
	for i, tc := range c.tls {
		go func() {
			_ = tc.Close()
			c.ended[i].Store(true)
			if c.pending.Add(-1) == 0 {
				close(c.done)
			}
		}()
	}
	return c
}

// abandon ends the closes that are still running when the Shutdown context
// ends: it closes the socket under every TLS connection of c, which ends a
// close_notify still waiting for its peer (the connection's own goroutine
// may be the one sending it) at once, and returns the number of closes of c
// that had not returned.
func (c *clientsClosing) abandon() int {
	n := 0
	for i, tc := range c.tls {
		if !c.ended[i].Load() {
			n++
		}
		_ = tc.NetConn().Close()
	}
	return n
}

// abandonCloses abandons the closes of c that are still running and counts
// them in abandonedCloses.
func (ms *Server) abandonCloses(c *clientsClosing) {
	if n := c.abandon(); n > 0 {
		ms.abandonedCloses.Add(uint64(n))
	}
}

// Addr returns the address the server listens on, with the port the system
// chose when the URL names port 0. It is nil before the first Start; after a
// stop it is the address the server last listened on.
func (ms *Server) Addr() net.Addr {
	ms.lock.Lock()
	defer ms.lock.Unlock()
	if ms.udpConn != nil {
		return ms.udpConn.LocalAddr()
	}
	if ms.tcpListener == nil {
		return nil
	}
	return ms.tcpListener.Addr()
}

// FramesDropped returns how many request frames the server received and
// dropped, since NewServer, without serving them and without closing a
// connection for them (since v1.35.0):
//
//   - on a serial line (rtu, ascii) and on asciiovertcp, a frame whose CRC
//     or LRC does not match, or that is malformed, too long or cut short: the
//     server answers nothing, as a device that detects a communication error
//     does (Modbus Application Protocol V1.1b3, 7), and reads the next frame;
//   - on a datagram server (udp, rtuoverudp), a datagram that is not one
//     well-formed request (it is larger than the largest request, shorter
//     than a header, its MBAP length or CRC does not match), and a request
//     that found 16 requests already waiting for a handler;
//   - with ServerConfig.UnitIDs, a frame for another unit (not logged: on a
//     shared line it is ordinary traffic).
//
// A frame that ends a connection (an MBAP header the server cannot frame,
// an rtuovertcp frame whose CRC does not match) is not counted here:
// ConnectionCloseMetrics and ProtocolViolationMetrics report it.
func (ms *Server) FramesDropped() uint64 {
	return ms.framesDropped.Load()
}

// frameDropped counts a request frame dropped for err (see FramesDropped).
func (ms *Server) frameDropped(error) {
	ms.framesDropped.Add(1)
}

// Stop stops the server and blocks until all handler goroutines have exited,
// at most ServerConfig.StopTimeout: it then abandons the callbacks still
// running, counts them in AbandonedCallbacks, and returns an error matching
// context.DeadlineExceeded. It is equivalent to
// Shutdown(context.Background()), and like Shutdown it waits only when it is
// the first such call of a Start..Stop cycle: a Stop after a Shutdown whose
// context ended, or while another Stop is waiting, returns nil at once.
//
// Called from a RequestHandler method, a method of ServerConfig.Metrics
// (ServerMetrics or one of its optional extensions),
// ServerConfig.AllowClient, ServerConfig.PDUTap, ServerConfig.Authorizer,
// ServerConfig.ConnectionAuthorizer or the Logger,
// Stop returns once at most one connection, or one of the goroutines that
// deliver the events of the accept loop, still runs: the one it was called on, which
// it leaves running, counted in AbandonedCallbacks (see RequestHandler,
// "Stopping the server from a handler").
func (ms *Server) Stop() error {
	return ms.Shutdown(context.Background())
}

// Wait blocks until the server no longer serves, and says why (since
// v1.36.0): ErrServerStopped once Shutdown or Stop was called, or, on an rtu
// or ascii server, an error matching ErrSerialLineFailed when its port failed
// (a USB adapter was unplugged, say). A server whose line failed serves
// nothing more, and does not open the port again by itself: Stop it, then
// Start it once the port is back. Wait returns ctx.Err() when ctx ends first,
// and ErrServerStopped at once when the server is not started. It covers the
// Start before the call: a later Start needs a Wait of its own. Any number of
// goroutines may wait.
func (ms *Server) Wait(ctx context.Context) error {
	ms.lock.Lock()
	run := ms.run
	started := ms.started
	ms.lock.Unlock()
	if run == nil || !started {
		return ErrServerStopped
	}
	select {
	case <-run.ctx.Done():
		return ErrServerStopped
	case <-run.failed:
		return run.failure
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ValidateServerConfig checks the server configuration and handler for errors
// without starting a server. Returns nil if valid.
func ValidateServerConfig(conf *ServerConfig, reqHandler RequestHandler) error {
	_, err := NewServer(conf, reqHandler)
	return err
}
