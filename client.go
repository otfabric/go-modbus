// SPDX-License-Identifier: MIT

package modbus

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-serial"

	"github.com/otfabric/go-modbus/internal/adu"
	"github.com/otfabric/go-modbus/internal/appframe"
	"github.com/otfabric/go-modbus/internal/deferred"
	"github.com/otfabric/go-modbus/internal/lane"
	"github.com/otfabric/go-modbus/internal/protocol"
	"github.com/otfabric/go-modbus/internal/session"
	inttrans "github.com/otfabric/go-modbus/internal/transport"
)

type Parity uint
type WordOrder uint

// Endianness for 16-bit wire encoding (re-exported from internal/adu).
type Endianness = adu.Endianness

const (
	ParityNone Parity = 0
	ParityEven Parity = 1
	ParityOdd  Parity = 2

	// endianness of 16-bit registers.
	BigEndian    = adu.BigEndian
	LittleEndian = adu.LittleEndian

	// word order of 32-bit registers.
	HighWordFirst WordOrder = 1
	LowWordFirst  WordOrder = 2
)

// MaxTimeout is the largest Config.Timeout a client takes: a larger one is a
// configuration error. Config.Timeout bounds every request, and Close
// within twice it. Since v1.32.0. Since v1.33.0 it is also the largest
// Config.DialTimeout and ServerConfig.TLSHandshakeTimeout.
const MaxTimeout = 10 * time.Minute

// Modbus client configuration object.
type Config struct {
	// URL sets the client mode and target location in the form
	// <mode>://<serial device or host:port> e.g. tcp://plc:502
	URL string
	// Speed sets the serial link speed (in bps, rtu and ascii only).
	// Defaults to 19200.
	Speed uint
	// DataBits sets the number of bits per serial character (rtu and ascii
	// only). Defaults to 8 for rtu and 7 for ascii.
	DataBits uint
	// Parity sets the serial link parity mode (rtu and ascii only)
	Parity Parity
	// StopBits sets the number of serial stop bits (rtu and ascii only).
	// Defaults to 2 without parity and 1 with parity.
	StopBits uint
	// SerialVerifySettings makes the serial transports (rtu and ascii only)
	// read the line settings back from the driver after they open the port,
	// and fail when the port did not take them (go-serial
	// Config.VerifySettings). Compared are the speed, the data bits, the stop
	// bits and the parity. Open, or the request that opens the port again,
	// then fails with go-serial's *serial.ConfigError, which wraps
	// serial.ErrInvalidConfig and names the setting, and the port is closed.
	// False (the default) uses the port as the driver set it, as before.
	// POSIX systems only: on Windows the open already fails when the driver
	// refuses a setting, and the field has no effect. A pseudo-terminal on
	// Linux takes 8 data bits without parity whatever is asked, so with this
	// set any other data bits or a parity fail there: 8E1 over socat, for
	// example.
	SerialVerifySettings bool
	// SerialUncheckedAddress makes the serial transports (rtu and ascii only)
	// open the device of URL on Windows as given (go-serial
	// Config.UncheckedAddress), as go-modbus v1.16.1 and earlier did. False
	// (the default) accepts a Windows device name only (COM3, COM10,
	// \\.\COM10, a device interface name) and refuses any other form with a
	// *serial.ConfigError wrapping serial.ErrInvalidConfig before anything
	// is opened. With it set, Windows opens whatever object the name refers
	// to before the transport can tell whether it is a serial port: set it
	// only for a device from a trusted source. No effect on other systems.
	SerialUncheckedAddress bool
	// SerialFlowControl sets the serial line's flow control (rtu and ascii
	// only; go-serial Config.FlowControl): serial.FlowRTSCTS (hardware, RTS
	// and CTS), serial.FlowXONXOFF (software) or serial.FlowDTRDSR (Windows
	// only: elsewhere the open fails with serial.ErrUnsupportedPlatform).
	// Empty or serial.FlowNone (the default) uses none. A value go-serial does
	// not know, or serial.FlowRTSCTS with SerialRS485.Enabled (RS-485 drives
	// RTS), is a configuration error. Since v1.34.0.
	SerialFlowControl serial.FlowControl
	// SerialRS485 puts the serial line's port in RS-485 mode (rtu and ascii
	// only; go-serial Config.RS485), where the driver raises and drops RTS
	// around each frame it sends: RtsHighDuringSend and RtsHighAfterSend give
	// RTS's level while and after a frame is sent, DelayRtsBeforeSend and
	// DelayRtsAfterSend the time between RTS and the frame, RxDuringTx keeps
	// the receiver on while sending. Ignored unless Enabled. A negative delay
	// or one above serial.MaxRS485Delay is a configuration error. Linux and
	// the BSDs the driver supports it on; elsewhere the open fails with
	// serial.ErrUnsupportedPlatform. Since v1.34.0.
	SerialRS485 serial.RS485Config
	// BroadcastDelay, when set, makes unit id 0 the broadcast address of the
	// serial line (rtu and ascii only; MODBUS over Serial Line V1.02, 2.1 and
	// 2.2): a write to unit 0 (function codes 05, 06, 0F, 10, 15 and 16 hex)
	// is sent once, no answer is awaited since no slave sends one, and the
	// line then stays quiet for BroadcastDelay, the turnaround delay in which
	// the slaves process it (2.4.1: typically 100 to 200 ms). The write then
	// succeeds: it was sent, and nothing says that a slave took it. Zero (the
	// default) gives unit 0 no meaning: such a write waits for an answer. A
	// negative value, one above MaxTimeout, or one set on another transport
	// is a configuration error. Since v1.36.0.
	BroadcastDelay time.Duration
	// Timeout sets the request timeout value. A request ends at Timeout or at
	// its context's deadline, whichever comes first, so a context deadline can
	// shorten a request but not extend it. On tcp, tcp+tls, rtuovertcp,
	// asciiovertcp and rtuoverudp the connection a request timed out on is
	// closed and the next request dials a new one: the late response must not
	// be taken for the answer to a later request. On rtu and ascii the next
	// request first discards what the line delivers until it is quiet.
	// A value above MaxTimeout (10 min) is a configuration error (since
	// v1.32.0).
	Timeout time.Duration
	// DialTimeout sets the maximum time for establishing a connection (TCP dial,
	// TLS handshake, UDP dial). Zero uses a sensible default (5s for TCP/UDP,
	// 15s for TLS). Does not apply to serial (rtu, ascii) transports. A
	// value above MaxTimeout (10 min) is a configuration error (since
	// v1.33.0).
	DialTimeout time.Duration
	// Dialer opens the network connections of the client (see Dialer), for
	// example to apply an address allowlist, to dial through a proxy or to use
	// an in-memory connection in tests. Nil (the default) uses net.Dialer.
	// It is used by every network transport; tcp+tls runs its TLS handshake on
	// the connection it returns. It is not used by the serial transports (rtu,
	// ascii).
	Dialer Dialer
	// TLSClientCert sets the client-side TLS key pair (tcp+tls only)
	TLSClientCert *tls.Certificate
	// TLSRootCAs sets the list of CA certificates used to authenticate
	// the server (tcp+tls only). Leaf (i.e. server) certificates can also
	// be used in case of self-signed certs, or if cert pinning is required.
	TLSRootCAs *x509.CertPool
	// ConfigureTLS, when set, is asked once by New to add to the TLS
	// configuration a tcp+tls client uses for every connection
	// (TLSClientCert, TLSRootCAs, TLS 1.2 or later, and ServerName the host
	// of URL). It may add to it (cipher suites, curves, GetClientCertificate
	// for a certificate that is rotated, VerifyPeerCertificate or
	// VerifyConnection for checks of its own, another ServerName for an
	// endpoint given by its address) but not remove what MBAPS requires: New
	// returns a configuration error when the result sets InsecureSkipVerify,
	// has a nil RootCAs (which would trust the system's roots), an empty
	// ServerName, no certificate, or allows a version below TLS 1.2. An error
	// it returns is wrapped in the configuration error. The client keeps the
	// configuration: it must not be changed after New returns. Setting it on
	// another scheme is a configuration error. Since v1.24.0.
	//
	// What crypto/tls calls while a request reads or writes its connection
	// does not run the application's code under that request (since
	// v1.31.0): New also returns a configuration error when the result sets
	// Renegotiation to anything but tls.RenegotiateNever (a renegotiation
	// runs the handshake's callbacks inside Read), sets Rand (read for every
	// record written with a CBC cipher suite), or sets Time together with a
	// ClientSessionCache (called for a session ticket that arrives inside
	// Read). A ClientSessionCache is kept, but its Put runs on a goroutine of
	// the library's, in order: a ticket that arrives while 16 wait for Put is
	// dropped and counted in ClientInfo.EventsDropped. Its Get runs during
	// the handshake, as before.
	ConfigureTLS TLSConfigurer
	// Logger provides a custom sink for log messages.
	// If nil (default), logging is disabled (no-op logger).
	// Use NewStdLogger, NewSlogLogger, or NopLogger to build a value.
	Logger Logger

	// RetryPolicy controls whether and how failed requests are retried.
	// A nil RetryPolicy (the default) is equivalent to NoRetry() — errors are
	// returned to the caller immediately without any retry attempt.
	// Use ExponentialBackoff or NewExponentialBackoff to configure automatic retries.
	// On retry the client closes and re-dials the transport before each attempt;
	// when a connection pool is configured only the failed connection is replaced.
	// With or without a RetryPolicy, a client that is open stays open: a
	// connection that is lost or no longer trustworthy is replaced by the next
	// request (see Open).
	// Retries apply to reads and writes alike; after bytes may have been sent,
	// a retry can deliver a write at least once (see API.md § 7).
	RetryPolicy RetryPolicy
	// RetryDecisionTimeout bounds each call of the ShouldRetry of a
	// RetryPolicy of the application (the policies of this package are
	// called directly): the call runs on a goroutine of the library's, and
	// the request waits for it at most this long. A call that has not
	// returned by then, that ends its goroutine, or that is not made
	// because MaxConns+1 calls of it (2 for a single connection) still run,
	// those the client stopped waiting for included, fails closed: the
	// request is not retried and returns the error of its attempt joined
	// with the reason (ErrDecisionTimedOut, or ErrCallbackExited). At most
	// MaxConns+1 calls run at once, however many requests fail at the same
	// time. The decision of a call that returns later is discarded.
	// ClientInfo.RetryDecisions counts them. Zero means
	// DefaultDecisionTimeout (5 s); a negative value, or one above
	// MaxDecisionTimeout (1 min), is a configuration error. Since v1.32.0;
	// up to v1.31.0 a ShouldRetry that did not return held its request
	// without a bound. Since v1.33.0 the limit counts every call that runs;
	// in v1.32.0 it counted only the calls the client had stopped waiting
	// for, so requests that failed at the same time could each start one.
	RetryDecisionTimeout time.Duration

	// Metrics receives callbacks for every request outcome.
	// A nil Metrics (the default) disables metric collection.
	Metrics ClientMetrics

	// PDUTap receives the raw request and response PDUs of every answered
	// request, with the time the response was received (see PDUTap).
	// A nil PDUTap (the default) disables it; nothing is copied then.
	PDUTap PDUTap

	// AllowedFunctionCodes restricts the function codes the client sends.
	// Nil or empty (the default) means no restriction. When set, a request with
	// any other function code fails with an error that wraps
	// ErrFunctionCodeNotAllowed before anything reaches the transport: no
	// connection is dialled and no byte is sent. It applies to every client
	// method, the probe helpers (SupportsFunction, ProbeFunction) and the
	// sunspec package included. The list is copied by New; changing the slice
	// afterwards has no effect. New rejects 0x00 and codes with the exception
	// bit (0x80) set.
	//
	// A read-only client for holding and input registers:
	//
	//	AllowedFunctionCodes: []modbus.FunctionCode{
	//		modbus.FCReadHoldingRegisters, modbus.FCReadInputRegisters,
	//	}
	AllowedFunctionCodes []FunctionCode

	// MinConns is the number of connections pre-warmed during Open().
	// Applies only to network transports (tcp, udp, rtuovertcp, rtuoverudp,
	// asciiovertcp).
	// Zero disables pre-warming.
	MinConns int

	// MaxConns is the maximum number of concurrent connections maintained by the
	// internal connection pool. When > 1, multiple goroutines sharing a single
	// Client can execute requests concurrently, each on its own connection.
	// Applies only to TCP-based transports. Zero and 1 both mean a single connection
	// (no pool). Values greater than 1 allocate a pool of up to MaxConns connections.
	MaxConns int
}

// Dialer opens a network connection to addr, the host:port of Config.URL as
// written there (not resolved). network is "tcp" for tcp, tcp+tls, rtuovertcp
// and asciiovertcp, and "udp" for udp and rtuoverudp.
//
// ctx carries the dial timeout (Config.DialTimeout or its default) and, when
// the dial replaces a lost connection during a request, that request's
// context: the dialer should honour it. ctx ends once the dial returns (for
// tcp+tls, once the TLS handshake is done), so the connection must not depend
// on it.
//
// Like net.Dialer.DialContext, a Dialer returns a connection exactly when the
// error is nil. A connection returned together with an error is closed; a nil
// connection without an error fails the dial. The error is wrapped, so
// errors.Is and errors.As reach it.
//
// For udp and rtuoverudp, each Read of the connection must return one datagram
// and each Write must send one, as a connected *net.UDPConn does.
//
// A Dialer, or a method of a connection it returned, that does not return
// normally is stopped there and logged at error level with its stack, through
// Config.Logger, and fails as if it had returned an error that describes it:
// the dial fails, or the request using the connection does and the connection
// is not used again. The methods of the errors a Dialer's connection returns
// (Error, Timeout, Is, As, Unwrap) are the application's code too: since
// v1.31.0 the client calls them once, on the connection's goroutine that ran
// the method, within the connection's bound, and answers from what it found
// until the request has let the connection go; from then on errors.Is and
// errors.As on the request's error reach the application's error, on the
// caller's goroutine.
//
// Where it runs: for Open, on a goroutine of its own, which Open waits for
// at most Config.DialTimeout (since v1.31.0); for a connection of a pool, on
// a goroutine of its own, which the request that needs it waits for within
// its context and Config.DialTimeout, giving its pool slot back when it stops
// waiting (since v1.31.0); for a re-dial of the single connection, on a
// goroutine of its own, without the connection's turn. The request that needs
// the re-dial waits for it within its context and Config.DialTimeout; one
// that stopped waiting leaves it running as the client's one re-dial, which
// later requests wait for, within their own bounds, rather than start another.
// A dial left running is counted in ClientInfo.AbandonedDials until it
// returns, and in AbandonedDialsTotal. Close cancels ctx and does not wait
// for it; a connection it returns after Close is closed. A request made on
// the same client with ctx (or a context derived from it) fails at once with
// ErrReentrantRequest. One made from the Dialer or the connection's methods
// with another context is not recognised (since v1.32.0: the library does
// not identify goroutines): it waits within its own context, and the request
// it runs in ends at its own bounds (Config.Timeout plus 100 ms for the
// connection's methods, Config.DialTimeout for a dial). Up to v1.28.0 a
// re-dial ran on the request's goroutine while it held the turn, and such a
// request waited for its context to end; from v1.29.0 to v1.31.0 one made on
// the goroutine of a re-dial or of a connection's method failed at once.
//
// The connection's I/O (since v1.30.0): Read and Write run on a goroutine of
// the connection's own, one per direction, while the request using the
// connection holds it and waits for them. The request passes its deadline
// (Config.Timeout, or its context's) to SetDeadline, and waits at most until
// that deadline plus 100 ms: a connection that does not honour its deadlines
// is abandoned then. The request fails with ErrRequestTimedOut, the
// connection's Close runs on a goroutine of its own, and the next request
// dials a new connection. The client counts the abandoned connections whose
// Read, Write or Close has not returned in ClientInfo.AbandonedConns; while
// MaxConns+1 of them (2 for a single connection) remain, a request that needs
// a new connection fails at once with ErrRequestTimedOut instead of dialling.
// A Close while a Read or Write runs makes its caller stop waiting at once. A
// Read or Write that calls runtime.Goexit fails the request with
// ErrCallbackExited. Up to v1.29.0 they ran on the request's goroutine, which
// waited for them however long they took.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// TransportConfig groups transport-related settings. Use with NewConfig
// for a structured alternative to the flat Config literal.
type TransportConfig struct {
	URL           string
	Speed         uint
	DataBits      uint
	Parity        Parity
	StopBits      uint
	DialTimeout   time.Duration
	Dialer        Dialer
	TLSClientCert *tls.Certificate
	TLSRootCAs    *x509.CertPool
	// ConfigureTLS: see Config.ConfigureTLS (tcp+tls only). Since v1.24.0.
	ConfigureTLS TLSConfigurer
	// SerialVerifySettings and SerialUncheckedAddress: see the Config
	// fields of the same name (rtu and ascii only, false by default).
	SerialVerifySettings   bool
	SerialUncheckedAddress bool
	// SerialFlowControl and SerialRS485: see the Config fields of the same
	// name (rtu and ascii only). Since v1.34.0.
	SerialFlowControl serial.FlowControl
	SerialRS485       serial.RS485Config
	// BroadcastDelay: see Config.BroadcastDelay (rtu and ascii only). Since
	// v1.36.0.
	BroadcastDelay time.Duration
}

// ExecutionConfig groups execution and retry settings. Use with NewConfig
// for a structured alternative to the flat Config literal.
type ExecutionConfig struct {
	Timeout     time.Duration
	RetryPolicy RetryPolicy
	MinConns    int
	MaxConns    int
	// AllowedFunctionCodes restricts the function codes the client sends
	// (see Config.AllowedFunctionCodes). Nil or empty means no restriction.
	AllowedFunctionCodes []FunctionCode
}

// ObservabilityConfig groups logging and metrics settings. Use with NewConfig
// for a structured alternative to the flat Config literal.
type ObservabilityConfig struct {
	Logger  Logger
	Metrics ClientMetrics
	PDUTap  PDUTap
}

// NewConfig builds a Config from grouped sub-configurations. This is a
// convenience alternative to the flat Config literal for larger setups.
func NewConfig(tc TransportConfig, ec ExecutionConfig, oc ObservabilityConfig) Config {
	return Config{
		URL:                  tc.URL,
		Speed:                tc.Speed,
		DataBits:             tc.DataBits,
		Parity:               tc.Parity,
		StopBits:             tc.StopBits,
		DialTimeout:          tc.DialTimeout,
		Dialer:               tc.Dialer,
		TLSClientCert:        tc.TLSClientCert,
		TLSRootCAs:           tc.TLSRootCAs,
		ConfigureTLS:         tc.ConfigureTLS,
		Timeout:              ec.Timeout,
		RetryPolicy:          ec.RetryPolicy,
		MinConns:             ec.MinConns,
		MaxConns:             ec.MaxConns,
		Logger:               oc.Logger,
		Metrics:              oc.Metrics,
		PDUTap:               oc.PDUTap,
		AllowedFunctionCodes: ec.AllowedFunctionCodes,

		SerialVerifySettings:   tc.SerialVerifySettings,
		SerialUncheckedAddress: tc.SerialUncheckedAddress,
		SerialFlowControl:      tc.SerialFlowControl,
		SerialRS485:            tc.SerialRS485,
		BroadcastDelay:         tc.BroadcastDelay,
	}
}

// clientState holds the mutable fields of Client, guarded by lock.
type clientState struct {
	engine *session.Engine
	// closing is the Close in progress, nil while no Close is closing an
	// engine.
	closing                   *clientClosing
	lastResponseTransactionID uint16
}

// clientClosing is the close of an engine's connections, which runs on a
// goroutine of its own: closing a connection of Config.Dialer runs the
// application's code. done is closed when it has ended. drained is closed
// when the Close that started it has drained the requests in flight, after
// it has set deadline, the end of the close's bound: no Close waits for it
// past that.
type clientClosing struct {
	done     chan struct{}
	drained  chan struct{}
	deadline time.Time
}

// The states of a Close that waits for its clientClosing.
const (
	closeWaiting int32 = iota
	closeEnded
	closeAbandoned
)

// wait waits for c to end, at most until its deadline, and reports whether
// it ended.
func (c *clientClosing) wait() bool {
	// done is closed after drained: a close that has ended has drained.
	<-c.drained
	select {
	case <-c.done:
		return true
	default:
	}
	timer := time.NewTimer(time.Until(c.deadline))
	defer timer.Stop()
	select {
	case <-c.done:
		return true
	case <-timer.C:
		return false
	}
}

// Modbus client object.
type Client struct {
	// serial is the port wrapper of an rtu:// or ascii:// client's last
	// connection (SerialPort).
	serial atomic.Pointer[serialPortWrapper]

	conf          Config
	endpoint      string
	logger        *logger
	lock          sync.Mutex
	state         clientState
	transportType transportType
	// allowedFCs is the function code allow-list built by New from
	// Config.AllowedFunctionCodes. Nil means no restriction. It is never
	// modified after New, so it is read without the lock.
	allowedFCs *[256]bool
	// tap is Config.PDUTap. It is never modified after New, so it is read
	// without the lock.
	tap PDUTap
	// metrics is Config.Metrics called through call (guardedMetrics), nil
	// without one. It is never modified after New.
	metrics ClientMetrics
	// tlsMetrics and anomalyMetrics are the optional extensions of
	// Config.Metrics, nil when it does not implement them. Never modified
	// after New.
	tlsMetrics     TLSHandshakeMetrics
	anomalyMetrics ResponseAnomalyMetrics
	// tlsConf is the TLS configuration of a tcp+tls client, built by New (see
	// Config.ConfigureTLS) and never modified.
	tlsConf *tls.Config
	// abandonedCloses counts the Close calls that returned while the
	// connections they closed were still closing (see Close).
	abandonedCloses atomic.Uint64
	// abandonedRequests counts the attempts in flight that a Close's drain
	// did not see finish within Config.Timeout (see Close).
	abandonedRequests atomic.Uint64
	// abandonedConns counts the Config.Dialer connections abandoned with a
	// Read, Write or Close still running (see appConn).
	abandonedConns atomic.Int64
	// abandonedConnsTotal counts the connections added to abandonedConns,
	// since New.
	abandonedConnsTotal atomic.Uint64
	// liveConns counts the Config.Dialer connections dialled and not yet
	// abandoned or closed (see reserveDialerConn).
	liveConns atomic.Int64
	// gate is shared by the session engines of every Open (see
	// session.Gate): the one re-dial of the single connection, and the
	// goroutines that run the client's transport code for a request.
	gate *session.Gate
	// eventsDropped counts the ordinary observations and log entries the
	// client dropped (see deferred.Limit and ClientInfo.EventsDropped), and
	// securityEventsDropped the security observations: the connection events
	// of ClientConnectionMetrics, and the TLSHandshakeMetrics and
	// ResponseAnomalyMetrics reports of requests (see deferred.SecurityLimit
	// and ClientInfo.SecurityEventsDropped).
	eventsDropped         atomic.Uint64
	securityEventsDropped atomic.Uint64
	// transportFailures holds the failures of the methods of Config.Dialer
	// connections until they can be logged (see callTransport).
	transportFailures failureLog
	// failureLane logs transportFailures (see logTransportFailures).
	failureLane *lane.Lane
	// connReporter delivers to ClientConnectionMetrics, on a lane of the
	// client's, across Open and Close (see session.Reporter); nil without
	// one. sessionLane runs ClientSessionCache.Put (see laneSessionCache);
	// nil without one.
	connReporter *session.Reporter
	sessionLane  *lane.Lane
	// abandonedDeliveries counts the client's lanes (connReporter's,
	// failureLane, sessionLane) that a Close left running in the
	// application's code, until they end; abandonedDeliveriesTotal counts
	// them since New (see settleLanes).
	abandonedDeliveries      atomic.Int64
	abandonedDeliveriesTotal atomic.Uint64
	// retryHook bounds the calls of an application's Config.RetryPolicy
	// (see guardedRetry).
	retryHook decisionHook
}

// New creates, configures and returns a modbus client object.
func New(conf Config) (mc *Client, err error) {
	var clientType string
	var splitURL []string

	mc = &Client{
		conf: conf,
		tap:  conf.PDUTap,
		gate: session.NewGate(),

		failureLane: lane.New(1, nil, nil),
	}

	splitURL = strings.SplitN(mc.conf.URL, "://", 2)
	if len(splitURL) == 2 {
		clientType = splitURL[0]
		mc.endpoint = splitURL[1]
	}

	mc.logger = newLogger(
		fmt.Sprintf("modbus-client(%s)", mc.endpoint), conf.Logger)
	if conf.Metrics != nil {
		mc.metrics = guardedMetrics{m: conf.Metrics, mc: mc}
		mc.tlsMetrics, _ = conf.Metrics.(TLSHandshakeMetrics)
		mc.anomalyMetrics, _ = conf.Metrics.(ResponseAnomalyMetrics)
	}
	if fn := mc.connectionObserver(); fn != nil {
		mc.connReporter = session.NewReporter(fn, lane.New(deferred.Limit, &mc.securityEventsDropped, mc.connectionEventsDropped))
	}

	switch clientType {
	case "rtu":
		// set useful defaults
		if mc.conf.Speed == 0 {
			mc.conf.Speed = 19200
		}

		// note: the "modbus over serial line v1.02" document specifies an
		// 11-bit character frame, with even parity and 1 stop bit as default,
		// and mandates the use of 2 stop bits when no parity is used.
		// This stack defaults to 8/N/2 as most devices seem to use no parity,
		// but giving 8/N/1, 8/E/1 and 8/O/1 a shot may help with serial
		// issues.
		if mc.conf.DataBits == 0 {
			mc.conf.DataBits = 8
		}

		if mc.conf.StopBits == 0 {
			if mc.conf.Parity == ParityNone {
				mc.conf.StopBits = 2
			} else {
				mc.conf.StopBits = 1
			}
		}

		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 300 * time.Millisecond
		}

		mc.transportType = modbusRTU

	case "rtuovertcp":
		if mc.conf.Speed == 0 {
			mc.conf.Speed = 19200
		}

		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusRTUOverTCP

	case "rtuoverudp":
		if mc.conf.Speed == 0 {
			mc.conf.Speed = 19200
		}

		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusRTUOverUDP

	case "ascii":
		if mc.conf.Speed == 0 {
			mc.conf.Speed = 19200
		}

		// note: the "modbus over serial line v1.02" document specifies a
		// 10-bit character frame for ASCII mode: 7 data bits, even parity
		// and 1 stop bit, with 2 stop bits when no parity is used.
		if mc.conf.DataBits == 0 {
			mc.conf.DataBits = 7
		}

		if mc.conf.StopBits == 0 {
			if mc.conf.Parity == ParityNone {
				mc.conf.StopBits = 2
			} else {
				mc.conf.StopBits = 1
			}
		}

		// ASCII mode tolerates inter-character gaps of up to 1s.
		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusASCII

	case "asciiovertcp":
		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusASCIIOverTCP

	case "tcp":
		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusTCP

	case "tcp+tls":
		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		// expect a client-side certificate for mutual auth as the
		// modbus/mpab protocol has no inherent auth facility.
		// (see requirements R-08 and R-19 of the MBAPS spec)
		if mc.conf.TLSClientCert == nil {
			mc.logger.Errorf("missing client certificate")
			err = newConfigurationError("TLSClientCert", "required for tcp+tls scheme")
			return
		}

		// expect a CertPool object containing at least 1 CA or
		// leaf certificate to validate the server-side cert
		if mc.conf.TLSRootCAs == nil {
			mc.logger.Errorf("missing CA/server certificate")
			err = newConfigurationError("TLSRootCAs", "required for tcp+tls scheme")
			return
		}

		if mc.tlsConf, err = newClientTLSConfig(&mc.conf, mc.endpoint); err != nil {
			return nil, err
		}
		mc.wrapSessionCache(mc.tlsConf)

		mc.transportType = modbusTCPOverTLS

	case "udp":
		if mc.conf.Timeout == 0 {
			mc.conf.Timeout = 1 * time.Second
		}

		mc.transportType = modbusTCPOverUDP

	default:
		if len(splitURL) != 2 {
			mc.logger.Errorf("missing client type in URL '%s'", conf.URL)
			err = newConfigurationError("URL", fmt.Sprintf("missing scheme in %q", conf.URL))
		} else {
			mc.logger.Errorf("unsupported client type '%s'", clientType)
			err = newConfigurationError("URL", fmt.Sprintf("unsupported scheme %q", clientType))
		}
		return
	}

	if mc.conf.Timeout > MaxTimeout {
		return nil, newConfigurationError("Timeout", fmt.Sprintf("must not exceed MaxTimeout (%v)", MaxTimeout))
	}
	if mc.conf.DialTimeout > MaxTimeout {
		return nil, newConfigurationError("DialTimeout", fmt.Sprintf("must not exceed MaxTimeout (%v)", MaxTimeout))
	}

	if mc.conf.ConfigureTLS != nil && mc.transportType != modbusTCPOverTLS {
		return nil, newConfigurationError("ConfigureTLS", "requires the tcp+tls scheme")
	}

	if mc.conf.MaxConns > 1 && !mc.supportsPooling() {
		mc.logger.Warningf("MaxConns %d has no effect on %s transport (pooling not supported); using single connection",
			mc.conf.MaxConns, clientType)
		mc.conf.MaxConns = 1
		mc.conf.MinConns = 0
	}

	if mc.conf.MinConns > mc.conf.MaxConns && mc.conf.MaxConns > 0 {
		mc.logger.Warningf("MinConns (%d) > MaxConns (%d), clamping MinConns to MaxConns",
			mc.conf.MinConns, mc.conf.MaxConns)
		mc.conf.MinConns = mc.conf.MaxConns
	}

	if mc.retryHook.bound, err = decisionTimeout("RetryDecisionTimeout", mc.conf.RetryDecisionTimeout); err != nil {
		return nil, err
	}
	mc.retryHook.name = "RetryPolicy.ShouldRetry"
	// As many as the client keeps of its Dialer's connections.
	mc.retryHook.limit = mc.abandonedConnLimit()

	if err = checkSerialLine(mc.conf.SerialFlowControl, mc.conf.SerialRS485); err != nil {
		return nil, err
	}
	if d := mc.conf.BroadcastDelay; d != 0 {
		if d < 0 || d > MaxTimeout {
			return nil, newConfigurationError("BroadcastDelay", fmt.Sprintf("%v is outside 0..%v", d, MaxTimeout))
		}
		if mc.transportType != modbusRTU && mc.transportType != modbusASCII {
			return nil, newConfigurationError("BroadcastDelay", "requires the rtu or ascii scheme")
		}
	}

	if len(mc.conf.AllowedFunctionCodes) > 0 {
		// Own copy: the caller's slice must not change the list later.
		mc.conf.AllowedFunctionCodes = append([]FunctionCode(nil), mc.conf.AllowedFunctionCodes...)
		allowed := new([256]bool)
		for _, fc := range mc.conf.AllowedFunctionCodes {
			if fc == 0 || fc.IsException() {
				mc.logger.Errorf("invalid function code 0x%02X in AllowedFunctionCodes", uint8(fc))
				err = newConfigurationError("AllowedFunctionCodes",
					fmt.Sprintf("0x%02X is not a request function code (valid: 0x01..0x7F)", uint8(fc)))
				return
			}
			allowed[uint8(fc)] = true
		}
		mc.allowedFCs = allowed
	}

	return
}

// checkSerialLine checks Config.SerialFlowControl and Config.SerialRS485: a
// flow control go-serial knows, not RTS/CTS on an RS-485 line (which drives
// RTS itself), and RTS delays go-serial takes.
func checkSerialLine(flow serial.FlowControl, rs485 serial.RS485Config) error {
	if f, err := serial.ParseFlowControl(string(flow)); err != nil || (flow != "" && f != flow) {
		return newConfigurationError("SerialFlowControl",
			fmt.Sprintf("%q is not a flow control (valid: none, rts-cts, dtr-dsr, xon-xoff)", string(flow)))
	}
	if !rs485.Enabled {
		return nil
	}
	if flow == serial.FlowRTSCTS {
		return newConfigurationError("SerialFlowControl", "rts-cts with SerialRS485.Enabled: RS-485 drives RTS")
	}
	for _, d := range []struct {
		name string
		v    time.Duration
	}{{"SerialRS485.DelayRtsBeforeSend", rs485.DelayRtsBeforeSend}, {"SerialRS485.DelayRtsAfterSend", rs485.DelayRtsAfterSend}} {
		if d.v < 0 || d.v > serial.MaxRS485Delay {
			return newConfigurationError(d.name, fmt.Sprintf("%v is outside 0..%v", d.v, serial.MaxRS485Delay))
		}
	}
	return nil
}

// ValidateConfig checks the configuration for errors without creating a
// connection. It returns nil if the configuration is valid. Use this in CLIs
// or config-driven systems to validate early.
func ValidateConfig(conf Config) error {
	_, err := New(conf)
	return err
}

// Open opens the underlying transport (network socket or serial line).
// If MaxConns > 1 and the transport supports pooling (tcp, udp, rtuovertcp, rtuoverudp, asciiovertcp — not tcp+tls),
// a connection pool pre-warmed with MinConns connections is created; subsequent requests draw from the
// pool and may execute concurrently. For serial and tcp+tls, a single transport is used.
//
// Open is idempotent: calling it on an already-open client is a no-op and returns nil.
// A client can be re-opened after Close to establish a new connection.
//
// Once Open has succeeded the client stays open until Close: no request fails
// with ErrClientNotOpen in between. When the client has no usable connection
// (the peer closed it, or it was dropped after an error that may have left it
// out of sync, see Config.Timeout) the next request dials a new one; if that
// fails, the request fails with the dial error and the one after it tries again.
//
// Open takes no context, and Close does not end an Open that is in progress: a
// Close called while Open is still dialling finds nothing to close and returns
// nil, and Open then completes and leaves the client open. To end up closed,
// call Close after Open has returned (its dials are bounded by DialTimeout).
// OpenContext is Open with a context that ends the dials.
func (mc *Client) Open() error {
	return mc.open(context.Background())
}

// OpenContext is Open bounded by ctx: it returns the same results as Open
// (nil, or the error of the dial that failed), and ctx ends the dials it
// makes. On a client that is not open, a ctx that is already done returns
// ctx.Err() before anything is dialled. When ctx ends while OpenContext dials, the dial fails and
// OpenContext returns an error that matches ctx.Err() (errors.Is), closes
// what it had dialled and leaves the client closed; the same holds when ctx
// is done once the dials have succeeded. The dials are bounded by DialTimeout
// (or its default) as well. OpenContext does not wait for a Config.Dialer
// that ignores its ctx: it returns when ctx ends or DialTimeout passes, and
// closes the connection such a dial returns later. When the dial has already
// failed by the time ctx is found done, the error matches the dial's error as
// well. The serial transports (rtu, ascii)
// open their device without a context: ctx is checked before and after.
//
// Close does not end an OpenContext in progress, as it does not end an Open:
// it finds nothing to close and returns nil, and OpenContext then completes
// as if Close had not been called. To end an OpenContext, cancel its context.
//
// Like Open, OpenContext on an open client is a no-op and returns nil,
// whatever ctx.
func (mc *Client) OpenContext(ctx context.Context) error {
	return mc.open(ctx)
}

// open is Open and OpenContext. ctx bounds the dials; context.Background()
// never ends, so Open behaves as it did before OpenContext existed.
func (mc *Client) open(ctx context.Context) error {
	mc.lock.Lock()
	open := mc.state.engine != nil
	mc.lock.Unlock()
	if open {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	usePool := mc.conf.MaxConns > 1 && mc.supportsPooling()

	var obs session.AttemptObserver
	if am, ok := mc.conf.Metrics.(AttemptMetrics); ok {
		obs = &attemptBridge{am: am, mc: mc}
	}

	eng := session.NewEngine(session.Config{
		Dial:     mc.dialSessionTransport,
		UsePool:  usePool,
		MinConns: mc.conf.MinConns,
		MaxConns: mc.conf.MaxConns,
		Retry:    mc.retryPolicy(),
		Logger:   mc.conf.Logger,
		Attempts: obs,
		Broken:   mc.brokenBy(),
		Suspect:  mc.suspectResponse(),

		ResyncSuspect: mc.resyncSuspect(),
		Reporter:      mc.connReporter,

		Defer:     mc.defersObservations(),
		OnDropped: mc.observationsDropped,

		SecurityDropped:   &mc.securityEventsDropped,
		OnSecurityDropped: mc.securityObservationsDropped,

		DialBound:    mc.dialBound(),
		Gate:         mc.gate,
		AppTransport: mc.conf.Dialer != nil,
	})
	defer mc.logTransportFailures()

	if err := eng.Open(ctx); err != nil {
		if cerr := ctx.Err(); cerr != nil && !errors.Is(err, cerr) {
			// The dial failed while ctx ended: say so, whatever the dial reported.
			err = fmt.Errorf("%w: %w", cerr, err)
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		// ctx ended once the dials had succeeded: the client stays closed.
		_ = eng.Close()
		return err
	}

	mc.lock.Lock()
	if mc.state.engine != nil {
		// Another Open got there first.
		mc.lock.Unlock()
		_ = eng.Close()
		return nil
	}
	mc.state.engine = eng
	mc.lock.Unlock()
	return nil
}

// brokenBy returns the rule that decides, for this client's transport, whether
// an error leaves the single connection unusable (see session.Config.Broken).
//
// On a Modbus/TCP stream (tcp, tcp+tls) every error does: after a timeout, a
// short read or a framing error the stream may hold the rest of an old frame,
// and a later request could be answered with it. The connection is closed and
// the next request dials a new one.
//
// The serial framings tunnelled over TCP or UDP (rtuovertcp, asciiovertcp,
// rtuoverudp) carry no transaction ID, so an answer that arrives after its
// request timed out or was abandoned could be read as the answer to a later
// request. Every error, timeouts and cancellations included, therefore closes
// the socket as well: a new connection cannot deliver an old answer.
//
// The serial-line transports (rtu, ascii) keep their port across timeouts and
// bad frames (a unit that does not answer is routine on a bus): the transport
// discards what the line delivers until it is quiet before the next request.
// Modbus/TCP over UDP keeps its socket too, as datagrams keep requests apart.
// They are replaced only when the link itself is down.
func (mc *Client) brokenBy() func(error) bool {
	switch mc.transportType {
	case modbusTCP, modbusTCPOverTLS, modbusRTUOverTCP, modbusRTUOverUDP, modbusASCIIOverTCP:
		return nil
	default:
		return linkDown
	}
}

// linkDown reports whether err says that the link is gone, as opposed to a
// request that timed out or a response that was damaged.
func linkDown(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, ErrSerialPortNotOpen) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && !netErr.Timeout()
}

// suspectResponse returns the check applied to every response received without
// error (see session.Config.Suspect). On a Modbus/TCP stream a response that
// fails it closes the connection. The serial framings have no transaction ID, so
// their responses are also checked against the echo the request calls for: on a
// tunnel (rtuovertcp, asciiovertcp, rtuoverudp) a mismatch closes the socket,
// on a serial line (rtu, ascii) it makes the next request first discard what
// the line delivers (see session.Config.ResyncSuspect). Modbus/TCP over UDP is
// not checked.
func (mc *Client) suspectResponse() func(*adu.Request, *adu.Response) bool {
	switch mc.transportType {
	case modbusTCP, modbusTCPOverTLS:
		return mbapResponseOutOfSync
	case modbusRTU, modbusASCII, modbusRTUOverTCP, modbusRTUOverUDP, modbusASCIIOverTCP:
		return serialResponseOutOfSync
	default:
		return nil
	}
}

// resyncSuspect reports whether a suspect response keeps the link and realigns
// it instead of closing it: on a serial line, which is not re-opened lightly.
func (mc *Client) resyncSuspect() bool {
	return mc.transportType == modbusRTU || mc.transportType == modbusASCII
}

// serialResponseOutOfSync is mbapResponseOutOfSync for the serial framings,
// which also check the echo of the write requests whose response repeats the
// request (MODBUS Application Protocol V1.1b3, 6.5, 6.6, 6.11, 6.12, 6.16): a
// response to another request of the same function is otherwise only told
// apart by its content.
func serialResponseOutOfSync(req *adu.Request, res *adu.Response) bool {
	if mbapResponseOutOfSync(req, res) {
		return true
	}
	if res.FunctionCode != req.FunctionCode {
		// An exception response: nothing to compare.
		return false
	}
	switch FunctionCode(req.FunctionCode) {
	case FCWriteSingleCoil, FCWriteSingleRegister, FCMaskWriteRegister:
		return !bytes.Equal(res.Payload, req.Payload)
	case FCWriteMultipleCoils, FCWriteMultipleRegisters:
		return len(req.Payload) < 4 || !bytes.Equal(res.Payload, req.Payload[:4])
	default:
		return false
	}
}

// mbapResponseOutOfSync reports whether res, received as the answer to req on a
// Modbus/TCP stream, shows that the stream can no longer be trusted: it comes
// from another unit or answers another function, or its length disagrees with
// what its own content announces (a frame cut short or run together with the
// next one). The caller still gets the response and reports the protocol error;
// the connection is just not used again.
func mbapResponseOutOfSync(req *adu.Request, res *adu.Response) bool {
	if res.UnitID != req.UnitID {
		return true
	}
	if res.FunctionCode == req.FunctionCode|0x80 {
		return len(res.Payload) != 1
	}
	if res.FunctionCode != req.FunctionCode || len(res.Payload) == 0 {
		return true
	}
	// The same table tells the RTU transport how long a response is.
	n, err := protocol.ExpectedRTUResponseLength(protocol.FunctionCode(res.FunctionCode), res.Payload[0])
	if err != nil || n < 0 {
		// Unknown or variable-length function: nothing to compare with.
		return false
	}
	return len(res.Payload) != 1+n
}

func (mc *Client) dialTimeout() time.Duration {
	if mc.conf.DialTimeout > 0 {
		return mc.conf.DialTimeout
	}
	if mc.transportType == modbusTCPOverTLS {
		return 15 * time.Second
	}
	return 5 * time.Second
}

// errDialNoConn is what a dial fails with when Config.Dialer returns neither a
// connection nor an error.
var errDialNoConn = errors.New("dialer returned no connection")

// dialError reports a failed dial or TLS handshake. It wraps the cause, and
// reports a timeout when the cause does, so that os.IsTimeout and the
// request-timeout mapping of the session engine see it as before.
type dialError struct {
	op      string // "dial" or "tls handshake"
	network string
	addr    string
	err     error
}

func (e *dialError) Error() string {
	if e.causeNamesDial() {
		// "dial tcp 10.0.0.5:502: connect: connection refused" already says
		// what failed and where: do not say it twice.
		return "modbus: " + e.err.Error()
	}
	return fmt.Sprintf("modbus: %s %s %s: %v", e.op, e.network, e.addr, e.err)
}

// causeNamesDial reports whether the cause is a *net.OpError for the same
// dial: same operation, network and address. A host name that resolved to
// another address, a failed name lookup or a dialer's own error keep the
// prefix, which then adds the address of the URL.
func (e *dialError) causeNamesDial() bool {
	if e.op != "dial" {
		return false
	}
	var oe *net.OpError
	return errors.As(e.err, &oe) && oe.Op == "dial" && oe.Net == e.network &&
		oe.Addr != nil && oe.Addr.String() == e.addr
}

func (e *dialError) Unwrap() error { return e.err }

func (e *dialError) Timeout() bool {
	var t interface{ Timeout() bool }
	return errors.As(e.err, &t) && t.Timeout()
}

// dialConn opens a network connection to the endpoint with Config.Dialer, or
// with net.Dialer when there is none. ctx must already carry the dial timeout.
// A connection of Config.Dialer is application code: it is called through
// call (see dialApp).
func (mc *Client) dialConn(ctx context.Context, network string) (conn net.Conn, err error) {
	if dial := mc.conf.Dialer; dial != nil {
		conn, err = mc.dialApp(ctx, dial, network)
	} else {
		var d net.Dialer
		conn, err = d.DialContext(ctx, network, mc.endpoint)
	}
	if err != nil {
		if conn != nil {
			// A misbehaving dialer returned a connection with its error: do not leak it.
			_ = conn.Close()
		}
		return nil, &dialError{op: "dial", network: network, addr: mc.endpoint, err: err}
	}
	if conn == nil {
		return nil, &dialError{op: "dial", network: network, addr: mc.endpoint, err: errDialNoConn}
	}
	return conn, nil
}

// dialNetwork is dialConn bounded by the dial timeout.
func (mc *Client) dialNetwork(ctx context.Context, network string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, mc.dialTimeout())
	defer cancel()
	return mc.dialConn(ctx, network)
}

// dialTLS opens a TCP connection with dialConn and runs the TLS handshake on
// it; the dial timeout bounds both, as it bounded tls.DialWithDialer.
func (mc *Client) dialTLS(ctx context.Context) (*tls.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, mc.dialTimeout())
	defer cancel()
	raw, err := mc.dialConn(ctx, "tcp")
	if err != nil {
		return nil, err
	}
	sock := tls.Client(raw, mc.tlsConfig())
	// The handshake signs with the private key of TLSClientCert, which may be
	// the application's own crypto.Signer.
	start := time.Now()
	err = mc.callIn(ctx, "TLS handshake", func() error { return sock.HandshakeContext(ctx) })
	mc.reportTLSHandshake(ctx, connIDFrom(ctx), sock, time.Since(start), err)
	if err != nil {
		_ = sock.Close()
		return nil, &dialError{op: "tls handshake", network: "tcp", addr: mc.endpoint, err: err}
	}
	return sock, nil
}

// tlsConfig returns the client TLS configuration. ServerName is the host part
// of the endpoint, as tls.DialWithDialer derives it.
// It is the one New built (see Config.ConfigureTLS).
func (mc *Client) tlsConfig() *tls.Config {
	if mc.tlsConf != nil {
		return mc.tlsConf
	}
	// A Client the tests made without New: the configuration without a hook.
	c, _ := newClientTLSConfig(&Config{TLSClientCert: mc.conf.TLSClientCert, TLSRootCAs: mc.conf.TLSRootCAs}, mc.endpoint)
	return c
}

// SerialPort returns the serial port of an rtu:// or ascii:// client while it
// is open, and nil otherwise: another transport, or no connection open. It is
// there to read the port's state when a request failed — its modem lines
// (serial.ModemLines) or the errors its receiver flagged — and not to read,
// write or close it: those take bytes from the client or end its connection.
//
// The port is the client's and is lent: it stays valid until the client's
// connection closes (Close, or a failed request that ends the connection), and
// a later Open opens a new port that SerialPort then returns. Calls on a port
// the client has closed return go-serial's error for a closed port. Since
// v1.34.0.
func (mc *Client) SerialPort() serial.Port {
	spw := mc.serial.Load()
	if spw == nil {
		return nil
	}
	spw.mu.Lock()
	defer spw.mu.Unlock()
	return spw.port
}

// dialSessionTransport dials and returns a new internal transport for the session engine.
// Safe to call without mc.lock because it only reads immutable config fields set at construction time.
func (mc *Client) dialSessionTransport(ctx context.Context) (session.Transport[*adu.Request, *adu.Response], error) {
	switch mc.transportType {
	case modbusRTU:
		spw := newSerialPortWrapper(&serialPortConfig{
			Device:   mc.endpoint,
			Speed:    mc.conf.Speed,
			DataBits: mc.conf.DataBits,
			Parity:   mc.conf.Parity,
			StopBits: mc.conf.StopBits,

			VerifySettings:   mc.conf.SerialVerifySettings,
			UncheckedAddress: mc.conf.SerialUncheckedAddress,
			FlowControl:      mc.conf.SerialFlowControl,
			RS485:            mc.conf.SerialRS485,
		})
		if err := spw.Open(); err != nil {
			return nil, err
		}
		mc.serial.Store(spw)
		rt := inttrans.NewRTU(
			spw, mc.endpoint, mc.conf.Speed, mc.conf.Timeout,
			newLogger(fmt.Sprintf("rtu-transport(%s)", mc.endpoint), mc.conf.Logger))
		rt.BroadcastDelay = mc.conf.BroadcastDelay
		rt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return rt, nil

	case modbusRTUOverTCP:
		sock, err := mc.dialNetwork(ctx, "tcp")
		if err != nil {
			return nil, err
		}
		rt := inttrans.NewRTU(
			sock, mc.endpoint, mc.conf.Speed, mc.conf.Timeout,
			newLogger(fmt.Sprintf("rtu-transport(%s)", mc.endpoint), mc.conf.Logger))
		rt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return rt, nil

	case modbusRTUOverUDP:
		sock, err := mc.dialNetwork(ctx, "udp")
		if err != nil {
			return nil, err
		}
		usw := newUDPSockWrapper(sock)
		rt := inttrans.NewRTU(
			usw, mc.endpoint, mc.conf.Speed, mc.conf.Timeout,
			newLogger(fmt.Sprintf("rtu-transport(%s)", mc.endpoint), mc.conf.Logger))
		rt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return rt, nil

	case modbusASCII:
		spw := newSerialPortWrapper(&serialPortConfig{
			Device:   mc.endpoint,
			Speed:    mc.conf.Speed,
			DataBits: mc.conf.DataBits,
			Parity:   mc.conf.Parity,
			StopBits: mc.conf.StopBits,

			VerifySettings:   mc.conf.SerialVerifySettings,
			UncheckedAddress: mc.conf.SerialUncheckedAddress,
			FlowControl:      mc.conf.SerialFlowControl,
			RS485:            mc.conf.SerialRS485,
		})
		if err := spw.Open(); err != nil {
			return nil, err
		}
		mc.serial.Store(spw)
		at := inttrans.NewASCII(
			spw, mc.conf.Timeout,
			newLogger(fmt.Sprintf("ascii-transport(%s)", mc.endpoint), mc.conf.Logger))
		at.BroadcastDelay = mc.conf.BroadcastDelay
		at.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return at, nil

	case modbusASCIIOverTCP:
		sock, err := mc.dialNetwork(ctx, "tcp")
		if err != nil {
			return nil, err
		}
		at := inttrans.NewASCII(
			sock, mc.conf.Timeout,
			newLogger(fmt.Sprintf("ascii-transport(%s)", mc.endpoint), mc.conf.Logger))
		at.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return at, nil

	case modbusTCP:
		sock, err := mc.dialNetwork(ctx, "tcp")
		if err != nil {
			return nil, err
		}
		tt := inttrans.NewTCP(
			sock, mc.conf.Timeout,
			newLogger(fmt.Sprintf("tcp-transport(%s)", sock.RemoteAddr()), mc.conf.Logger))
		tt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return tt, nil

	case modbusTCPOverTLS:
		sock, err := mc.dialTLS(ctx)
		if err != nil {
			return nil, err
		}
		tt := inttrans.NewTCP(
			newTLSSockWrapper(sock), mc.conf.Timeout,
			newLogger(fmt.Sprintf("tcp-transport(%s)", sock.RemoteAddr()), mc.conf.Logger))
		tt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return tt, nil

	case modbusTCPOverUDP:
		sock, err := mc.dialNetwork(ctx, "udp")
		if err != nil {
			return nil, err
		}
		usw := newUDPSockWrapper(sock)
		tt := inttrans.NewTCP(
			usw, mc.conf.Timeout,
			newLogger(fmt.Sprintf("tcp-transport(%s)", sock.RemoteAddr()), mc.conf.Logger))
		tt.OnAnomaly = mc.anomalyFunc(connIDFrom(ctx))
		return tt, nil

	default:
		return nil, ErrConfigurationError
	}
}

// Close closes the underlying transport (or connection pool).
// It is safe to call Close multiple times; subsequent calls are no-ops.
//
// Modbus has no release service, so Close is an abort with a bounded,
// graceful drain (since v1.31.0). The client stops taking requests as soon
// as Close is called: new requests, callers waiting for a connection (or
// for a dial) and requests waiting between two retry attempts return
// promptly with ErrClientNotOpen. The requests already exchanging with the
// device are given until Config.Timeout to finish, and keep their outcome.
// Those still running then are abandoned: the connections are closed under
// them, they fail with ErrClientNotOpen (also one that gets its response
// before its connection is closed, since v1.32.0), and they are counted in
// ClientInfo.AbandonedRequests. Up to v1.30.0 Close closed the connections
// at once, under every request in flight. After Close returns, the client
// can be re-opened by calling Open again.
//
// Close acts on what Open has established. Called while an Open (or an
// OpenContext) is still dialling it closes nothing and returns nil; that Open
// then succeeds and the client is open (see Open).
//
// The connections are closed on a goroutine of the library, since closing a
// connection of Config.Dialer runs the application's code. Close waits for
// that at most Config.Timeout more: when the connections are still closing
// then, it returns an error matching os.ErrDeadlineExceeded and the close
// goes on. Close therefore returns within twice Config.Timeout. The closes
// are reported to ClientConnectionMetrics, the failures of the connection's
// methods logged and the TLS sessions stored (ClientSessionCache.Put) on the
// client's lanes, goroutines of the library (since v1.31.0). Close waits for
// what they have queued within the same bound, and counts a lane whose
// callback is still running then in ClientInfo.AbandonedDeliveries until it
// returns, and in AbandonedDeliveriesTotal (since v1.32.0; up to v1.31.0
// Close neither waited for them nor counted them). Called from a callback of
// the library (of this client or another), Close does not wait for the
// lanes, which the callback may run on: it counts the ones that have not
// delivered what was queued. A Close called while another one is closing
// returns once that one has, or at the same deadline, with nil; so does a
// Close that the Close of a Dialer connection makes.
func (mc *Client) Close() error {
	// Called from a callback, Close does not wait for the client's lanes:
	// it may run on one (see settleLanes).
	inside := appframe.Inside()
	mc.lock.Lock()
	eng := mc.state.engine
	mc.state.engine = nil
	if eng == nil {
		closing := mc.state.closing
		mc.lock.Unlock()
		if closing != nil {
			closing.wait()
		}
		return nil
	}
	closing := &clientClosing{done: make(chan struct{}), drained: make(chan struct{})}
	mc.state.closing = closing
	mc.lock.Unlock()

	// A graceful drain first: Modbus has no release service, so the
	// attempts in flight finish, within Config.Timeout, or are abandoned
	// when the connections are closed under them, and counted. The
	// connections then have Config.Timeout to close.
	if n := eng.Drain(mc.conf.Timeout); n > 0 {
		mc.abandonedRequests.Add(uint64(n))
	}
	closing.deadline = time.Now().Add(mc.conf.Timeout)
	close(closing.drained)

	// state: closeWaiting until either the goroutine ends (closeEnded: this
	// Close reports the closes) or this Close stops waiting (closeAbandoned:
	// the goroutine reports them), whichever comes first.
	var report func()
	var err error
	var state atomic.Int32
	go func() {
		defer func() {
			mc.lock.Lock()
			if mc.state.closing == closing {
				mc.state.closing = nil
			}
			mc.lock.Unlock()
			ended := state.CompareAndSwap(closeWaiting, closeEnded)
			close(closing.done)
			if !ended {
				// This Close has returned: the closes are reported here.
				if report != nil {
					report()
				}
				mc.logTransportFailures()
			}
		}()
		report, err = eng.CloseDeferred()
	}()

	if !closing.wait() && state.CompareAndSwap(closeWaiting, closeAbandoned) {
		mc.abandonedCloses.Add(1)
		mc.settleLanes(closing.deadline, inside)
		return fmt.Errorf("modbus: the connections were still closing after %v: %w", mc.conf.Timeout, os.ErrDeadlineExceeded)
	}
	<-closing.done
	// The closes are reported once the connections are closed, on the
	// client's lanes, so that ClientConnectionMetrics may call Close (which
	// then returns at once); Close then waits for the lanes within its
	// bound, and counts what they still run.
	if report != nil {
		report()
	}
	mc.logTransportFailures()
	mc.settleLanes(closing.deadline, inside)
	return err
}

// settleLanes waits, until deadline, for the deliveries queued on the
// client's lanes (ClientConnectionMetrics, the failure log, the
// ClientSessionCache's Put) before it was called, and counts each lane that
// has not delivered them by then in abandonedDeliveries, until its goroutine
// ends, and in abandonedDeliveriesTotal: Close leaves it running in the
// application's code. Called from a callback (inside), it does not wait, as
// the callback may run on one of the lanes: it counts the lanes that have
// not delivered them yet.
//
// The lanes are taken in turn, and the mark of each is taken once the one
// before it has delivered (or the bound has passed): what the lane of
// ClientConnectionMetrics hands to the failure lane while Close waits for it
// (the failure of an observer that does not return normally) is waited for
// too (since v1.34.0, when that failure moved to the failure lane).
func (mc *Client) settleLanes(deadline time.Time, inside bool) {
	lanes := [...]*lane.Lane{mc.connReporter.Lane(), mc.failureLane, mc.sessionLane}
	var expired <-chan time.Time
	if !inside {
		t := time.NewTimer(time.Until(deadline))
		defer t.Stop()
		expired = t.C
	} else {
		expired = closedTime
	}
	for _, l := range lanes {
		reached := l.Reached(l.Mark())
		select {
		case <-reached:
			continue
		default:
		}
		select {
		case <-reached:
		case <-expired:
			l.Abandon(&mc.abandonedDeliveries, &mc.abandonedDeliveriesTotal)
			// The bound has passed: the lanes after this one are not
			// waited for either.
			expired = closedTime
		}
	}
}

// closedTime is a channel that is always closed.
var closedTime = func() chan time.Time {
	c := make(chan time.Time)
	close(c)
	return c
}()

// LastObservedTransactionID returns the most recently observed MBAP transaction ID
// on this client instance. For RTU, ASCII and other non-MBAP transports it is always 0.
// In pooled/concurrent use (MaxConns > 1), this is a shared diagnostic value and
// is not correlated to any specific request.
func (mc *Client) LastObservedTransactionID() uint16 {
	mc.lock.Lock()
	defer mc.lock.Unlock()
	return mc.state.lastResponseTransactionID
}

// TransportKind describes the transport protocol in use by a Client.
type TransportKind string

const (
	TransportRTU          TransportKind = "rtu"
	TransportRTUOverTCP   TransportKind = "rtuovertcp"
	TransportRTUOverUDP   TransportKind = "rtuoverudp"
	TransportTCP          TransportKind = "tcp"
	TransportTCPOverTLS   TransportKind = "tcp+tls"
	TransportTCPOverUDP   TransportKind = "udp"
	TransportASCII        TransportKind = "ascii"
	TransportASCIIOverTCP TransportKind = "asciiovertcp"
)

// ClientInfo contains read-only diagnostic information about a Client's
// current state and configuration.
type ClientInfo struct {
	// IsOpen is true when the client has an active transport/connection.
	IsOpen bool
	// Endpoint is the resolved target address (host:port or serial device path).
	Endpoint string
	// Transport identifies the transport protocol.
	Transport TransportKind
	// PoolEnabled is true when the client uses a connection pool (MaxConns > 1).
	PoolEnabled bool
	// MaxConns is the configured maximum connection count.
	MaxConns int
	// MetricsExtensions says which optional extensions of ClientMetrics
	// Config.Metrics implements, as New found them (see
	// ClientMetricsExtensions). Since v1.24.0.
	MetricsExtensions ClientMetricsExtensions
	// EventsDropped counts, since New, the events requests did not log or
	// report because one request made more than 256 of them while it held its
	// connection: the events of a request are delivered once it has let its
	// connection go (see Config.Metrics), and kept until then up to that
	// bound. Each such loss is also logged at warning level. Since v1.29.0.
	// Since v1.31.0 it also counts the connection events that
	// ClientConnectionMetrics was too busy to take (256 wait at most; each
	// such loss is logged too), and the TLS session tickets the
	// ClientSessionCache of Config.ConfigureTLS was too busy to take. Since
	// v1.32.0 it also counts the failures of a Config.Dialer connection's
	// methods the failure log dropped (16 wait at most to be logged; each
	// such loss is logged too), and every loss is counted when it happens,
	// not once the callback that holds the lane returns. It is the total of
	// every loss: the ones counted in SecurityEventsDropped are counted here
	// too.
	EventsDropped uint64
	// SecurityEventsDropped counts, since New, the security observations
	// the client dropped: the connection events ClientConnectionMetrics was
	// too busy to take (256 wait at most), and the TLSHandshakeMetrics and
	// ResponseAnomalyMetrics reports beyond the 64 one request can keep while
	// it holds its connection. Each loss is counted when it happens and
	// logged at warning level, off the goroutine that delivers the
	// connection events. Log entries and ordinary metrics have capacity of
	// their own and never take the places of these observations (see
	// OBSERVABILITY.md, "Security-event capacity"). EventsDropped includes
	// them. Since v1.34.0.
	SecurityEventsDropped uint64
	// AbandonedDial is true while a re-dial of the single connection runs
	// that no request waits for any more: the request that started it stopped
	// waiting at its context or at Config.DialTimeout, and Config.Dialer or
	// the TLS handshake has not returned. While it runs, a request that needs
	// a connection waits for it, within its own bounds, instead of starting
	// another (see Config.Dialer). Since v1.29.0. Since v1.32.0 it is true
	// whenever AbandonedDials is not zero.
	AbandonedDial bool
	// AbandonedDials is the number of dials running that nothing waits for
	// any more: such a re-dial of the single connection, and the dials of
	// Open, OpenContext or of a pool connection whose caller stopped waiting
	// at its context, at Config.DialTimeout or at Close, that have not
	// returned. Since v1.32.0.
	AbandonedDials int
	// AbandonedDialsTotal counts, since New, the dials counted in
	// AbandonedDials, whether or not they have returned since (a re-dial
	// counts once). It never decreases. Since v1.32.0.
	AbandonedDialsTotal uint64
	// AbandonedConns is the number of Config.Dialer connections the client
	// abandoned whose Read, Write or Close has not returned: one whose Read
	// or Write did not return within 100 ms of the deadline the request set
	// (Config.Timeout, or its context), or that was closed while one ran.
	// While MaxConns+1 of them (2 for a single connection) still run, a
	// request that needs a new connection fails at once with
	// ErrRequestTimedOut instead of dialling. Since v1.30.0.
	AbandonedConns int
	// AbandonedConnsTotal counts, since New, the connections counted in
	// AbandonedConns, whether or not their methods have returned since. It
	// never decreases. Since v1.32.0.
	AbandonedConnsTotal uint64
	// AbandonedRequests is the number of requests a Close abandoned: they
	// were exchanging with the device (or dialling for it) when Close began,
	// and had not finished when its drain ended, Config.Timeout later; Close
	// then closed the connections under them, and they failed with
	// ErrClientNotOpen. Since v1.31.0. It is cumulative: a request counted
	// has ended by the time Close returns, and needs no gauge.
	AbandonedRequests uint64
	// AbandonedCloses counts, since New, the Close calls that returned with
	// an error matching os.ErrDeadlineExceeded because the connections they
	// closed had not finished closing within Close's bound (see Close). It never decreases. Since v1.33.0 (counted, not exposed,
	// since v1.31.0).
	AbandonedCloses uint64
	// AbandonedDeliveries is the number of the client's delivery goroutines
	// that a Close left in the application's code, until they return: the
	// one that calls ClientConnectionMetrics, the one that writes the
	// failures of Config.Dialer connections to the Logger, and the one that
	// calls the ClientSessionCache's Put (see Config.ConfigureTLS). Close
	// waits for what they have to deliver once it has closed the
	// connections (the closes it reports included), within the bound of its
	// close (Config.Timeout); one that has not delivered it by then is
	// counted until its goroutine has nothing left to deliver. A Close
	// called from a callback does not wait for them and counts the ones that
	// are still delivering. Since v1.32.0.
	AbandonedDeliveries int
	// AbandonedDeliveriesTotal counts, since New, the delivery goroutines
	// counted in AbandonedDeliveries, whether or not they have returned
	// since. It never decreases. Since v1.32.0.
	AbandonedDeliveriesTotal uint64
	// RetryDecisions counts the calls of the ShouldRetry of a RetryPolicy of
	// the application (see Config.RetryDecisionTimeout). Since v1.32.0.
	RetryDecisions DecisionStats
}

// Info returns a snapshot of the client's current diagnostic state.
// It is safe for concurrent use.
func (mc *Client) Info() ClientInfo {
	dials := mc.gate.Abandoned()
	// Loaded once: EventsDropped is never below SecurityEventsDropped.
	securityDropped := mc.securityEventsDropped.Load()
	mc.lock.Lock()
	defer mc.lock.Unlock()
	return ClientInfo{
		IsOpen:      mc.state.engine != nil,
		Endpoint:    mc.endpoint,
		Transport:   mc.transportKind(),
		PoolEnabled: mc.conf.MaxConns > 1 && mc.supportsPooling(),
		MaxConns:    mc.conf.MaxConns,

		MetricsExtensions: mc.metricsExtensions(),

		EventsDropped:         mc.eventsDropped.Load() + securityDropped,
		SecurityEventsDropped: securityDropped,
		AbandonedDial:         dials > 0,
		AbandonedDials:        dials,
		AbandonedDialsTotal:   mc.gate.AbandonedTotal(),
		AbandonedConns:        int(mc.abandonedConns.Load()),
		AbandonedConnsTotal:   mc.abandonedConnsTotal.Load(),

		AbandonedRequests: mc.abandonedRequests.Load(),
		AbandonedCloses:   mc.abandonedCloses.Load(),

		AbandonedDeliveries:      int(mc.abandonedDeliveries.Load()),
		AbandonedDeliveriesTotal: mc.abandonedDeliveriesTotal.Load(),

		RetryDecisions: mc.retryHook.stats(),
	}
}

func (mc *Client) supportsPooling() bool {
	return mc.transportType == modbusTCP ||
		mc.transportType == modbusRTUOverTCP ||
		mc.transportType == modbusRTUOverUDP ||
		mc.transportType == modbusTCPOverUDP ||
		mc.transportType == modbusASCIIOverTCP
}

func (mc *Client) transportKind() TransportKind {
	switch mc.transportType {
	case modbusRTU:
		return TransportRTU
	case modbusRTUOverTCP:
		return TransportRTUOverTCP
	case modbusRTUOverUDP:
		return TransportRTUOverUDP
	case modbusTCP:
		return TransportTCP
	case modbusTCPOverTLS:
		return TransportTCPOverTLS
	case modbusTCPOverUDP:
		return TransportTCPOverUDP
	case modbusASCII:
		return TransportASCII
	case modbusASCIIOverTCP:
		return TransportASCIIOverTCP
	default:
		return ""
	}
}
