// SPDX-License-Identifier: MIT

package modbus

// The optional extensions of ServerMetrics and ClientMetrics are found by type
// assertion on ServerConfig.Metrics and Config.Metrics. A type that wraps a
// metrics value (to add a label, to fan out to two backends, to count calls)
// and does not implement the extensions itself hides them: the library finds
// nothing, and no error says so. A wrapper must therefore implement and
// forward every extension of the value it wraps, and an application can
// assert at compile time that its type implements the ones it relies on:
//
//	var _ modbus.AuthorizationDecisionMetrics = (*myMetrics)(nil)
//
// Server.MetricsExtensions and ClientInfo.MetricsExtensions say at run time
// what the library found.

// ServerMetricsExtensions says which optional extensions of ServerMetrics the
// ServerConfig.Metrics of a server implements, as NewServer found them; each
// field is named after its interface. A field that is false is an extension
// the server does not call. Since v1.24.0.
type ServerMetricsExtensions struct {
	ConnectionMetrics            bool
	ConnectionLifecycleMetrics   bool
	ConnectionCloseMetrics       bool
	TLSHandshakeMetrics          bool
	AcceptErrorMetrics           bool
	ProtocolViolationMetrics     bool
	ServerConnectionMetrics      bool
	AuthorizationDecisionMetrics bool
}

// MetricsExtensions returns the optional extensions of ServerMetrics the
// server found on ServerConfig.Metrics. NewServer copies the configuration,
// so the result never changes; it is all false without Metrics. It is safe
// for concurrent use. Since v1.24.0.
func (ms *Server) MetricsExtensions() ServerMetricsExtensions {
	m := ms.metrics
	var e ServerMetricsExtensions
	_, e.ConnectionMetrics = m.(ConnectionMetrics)
	_, e.ConnectionLifecycleMetrics = m.(ConnectionLifecycleMetrics)
	_, e.ConnectionCloseMetrics = m.(ConnectionCloseMetrics)
	e.TLSHandshakeMetrics = ms.tlsMetrics != nil
	e.AcceptErrorMetrics = ms.acceptMetrics != nil
	e.ProtocolViolationMetrics = ms.violationMetrics != nil
	e.ServerConnectionMetrics = ms.connMetrics != nil
	e.AuthorizationDecisionMetrics = ms.decisionMetrics != nil
	return e
}

// ClientMetricsExtensions says which optional extensions of ClientMetrics the
// Config.Metrics of a client implements, as New found them; each field is
// named after its interface. A field that is false is an extension the
// client does not call. Since v1.24.0.
type ClientMetricsExtensions struct {
	AttemptMetrics          bool
	ClientConnectionMetrics bool
	TLSHandshakeMetrics     bool
	ResponseAnomalyMetrics  bool
}

// metricsExtensions returns the optional extensions of ClientMetrics the
// client found on Config.Metrics.
func (mc *Client) metricsExtensions() ClientMetricsExtensions {
	m := mc.conf.Metrics
	var e ClientMetricsExtensions
	_, e.AttemptMetrics = m.(AttemptMetrics)
	_, e.ClientConnectionMetrics = m.(ClientConnectionMetrics)
	e.TLSHandshakeMetrics = mc.tlsMetrics != nil
	e.ResponseAnomalyMetrics = mc.anomalyMetrics != nil
	return e
}
