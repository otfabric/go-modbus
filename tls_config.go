// SPDX-License-Identifier: MIT

package modbus

import (
	"crypto/tls"
	"fmt"
	"net"

	"github.com/otfabric/go-modbus/internal/lane"
)

// The TLS configuration hooks (ServerConfig.ConfigureTLS, Config.ConfigureTLS)
// let an application add to the configuration the library builds: cipher
// suites and curves, a certificate that is rotated (GetCertificate,
// GetClientCertificate), its own checks of the peer (VerifyPeerCertificate,
// VerifyConnection), a key log for a test. What MBAPS requires stays: the
// result must still verify the peer's certificate against the configured
// roots, with TLS 1.2 or later, and a hook that removes any of it is a
// configuration error. A hook can therefore restrict whom the library trusts,
// never widen it.

// TLSConfigurer adds to the TLS configuration of a tcp+tls server or client
// (ServerConfig.ConfigureTLS, Config.ConfigureTLS): ConfigureTLS is called
// once, by NewServer or New, with the configuration the library would use,
// and may change it within what MBAPS requires (see the fields). A function
// serves as one through TLSConfigurerFunc. Since v1.24.0.
type TLSConfigurer interface {
	ConfigureTLS(cfg *tls.Config) error
}

// TLSConfigurerFunc is a function that serves as a TLSConfigurer. A
// ServerConfig holding one is not comparable with ==: comparing it panics, as
// comparing two functions would. Since v1.24.0.
type TLSConfigurerFunc func(cfg *tls.Config) error

// ConfigureTLS returns f(cfg).
func (f TLSConfigurerFunc) ConfigureTLS(cfg *tls.Config) error { return f(cfg) }

// newServerTLSConfig returns the TLS configuration of a tcp+tls server: the
// one the server has always used, given to conf.ConfigureTLS when it is set
// and checked afterwards.
func newServerTLSConfig(conf *ServerConfig) (*tls.Config, error) {
	c := &tls.Config{
		Certificates: []tls.Certificate{*conf.TLSServerCert},
		ClientCAs:    conf.TLSClientCAs,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}
	if conf.ConfigureTLS == nil {
		return c, nil
	}
	if err := conf.ConfigureTLS.ConfigureTLS(c); err != nil {
		return nil, fmt.Errorf("%w: %w", newConfigurationError("ConfigureTLS", "the hook failed"), err)
	}
	switch {
	case c.ClientAuth != tls.RequireAndVerifyClientCert:
		return nil, newConfigurationError("ConfigureTLS", "ClientAuth must stay tls.RequireAndVerifyClientCert: MBAPS requires mutual authentication (R-08, R-19)")
	case c.ClientCAs == nil:
		return nil, newConfigurationError("ConfigureTLS", "ClientCAs must not be nil")
	case c.GetConfigForClient != nil:
		// A per-handshake configuration would escape these checks.
		return nil, newConfigurationError("ConfigureTLS", "GetConfigForClient is not supported")
	case len(c.Certificates) == 0 && c.GetCertificate == nil:
		return nil, newConfigurationError("ConfigureTLS", "Certificates or GetCertificate must be set")
	// What crypto/tls calls from Read runs on the connection's reader,
	// which runs no application code (see ServerConfig.ConfigureTLS).
	case c.Rand != nil:
		return nil, newConfigurationError("ConfigureTLS", "Rand must stay nil: crypto/tls reads it on the connection's reader for an alert it sends from Read")
	}
	if err := checkTLSVersions(c); err != nil {
		return nil, err
	}
	return c, nil
}

// newClientTLSConfig returns the TLS configuration of a tcp+tls client for
// endpoint, given to conf.ConfigureTLS when it is set and checked
// afterwards. ServerName is the host part of the endpoint, as
// tls.DialWithDialer derives it; a hook may set another name to verify the
// server's certificate against, for an endpoint given by its address.
func newClientTLSConfig(conf *Config, endpoint string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		host = endpoint
	}
	c := &tls.Config{
		Certificates: []tls.Certificate{*conf.TLSClientCert},
		RootCAs:      conf.TLSRootCAs,
		MinVersion:   tls.VersionTLS12,
		ServerName:   host,
	}
	if conf.ConfigureTLS == nil {
		return c, nil
	}
	if err := conf.ConfigureTLS.ConfigureTLS(c); err != nil {
		return nil, fmt.Errorf("%w: %w", newConfigurationError("ConfigureTLS", "the hook failed"), err)
	}
	switch {
	case c.InsecureSkipVerify:
		return nil, newConfigurationError("ConfigureTLS", "InsecureSkipVerify must stay false")
	case c.RootCAs == nil:
		// nil would trust the system roots.
		return nil, newConfigurationError("ConfigureTLS", "RootCAs must not be nil")
	case c.ServerName == "":
		return nil, newConfigurationError("ConfigureTLS", "ServerName must not be empty")
	case len(c.Certificates) == 0 && c.GetClientCertificate == nil:
		return nil, newConfigurationError("ConfigureTLS", "Certificates or GetClientCertificate must be set")
	// What crypto/tls calls while a request reads or writes, and so while it
	// holds its connection: no configuration may run the application's code
	// there (see Config.ConfigureTLS).
	case c.Renegotiation != tls.RenegotiateNever:
		return nil, newConfigurationError("ConfigureTLS", "Renegotiation must stay tls.RenegotiateNever: a renegotiation runs the handshake's callbacks while a request reads")
	case c.Rand != nil:
		return nil, newConfigurationError("ConfigureTLS", "Rand must stay nil: crypto/tls reads it while a request writes")
	case c.Time != nil && c.ClientSessionCache != nil && !c.SessionTicketsDisabled:
		return nil, newConfigurationError("ConfigureTLS", "Time must stay nil with a ClientSessionCache: crypto/tls calls it for a session ticket while a request reads")
	}
	if err := checkTLSVersions(c); err != nil {
		return nil, err
	}
	return c, nil
}

// sessionCacheLimit is how many sessions a laneSessionCache keeps waiting for
// ClientSessionCache.Put: beyond it, a new one is dropped.
const sessionCacheLimit = 16

// laneSessionCache is the ClientSessionCache of Config.ConfigureTLS as the
// client gives it to crypto/tls: crypto/tls calls Put for a session ticket
// that arrives while a request reads, so Put runs on a goroutine of the
// library's (a lane, in order, at most sessionCacheLimit waiting: the ones
// beyond are dropped and counted in ClientInfo.EventsDropped), and the
// request does not wait for it. Get runs during the handshake, on the dial's
// goroutine, and is passed through.
type laneSessionCache struct {
	cache tls.ClientSessionCache
	mc    *Client
	lane  *lane.Lane
}

// wrapSessionCache returns c with its ClientSessionCache, if any, put on a
// lane of mc.
func (mc *Client) wrapSessionCache(c *tls.Config) {
	if c.ClientSessionCache == nil || c.SessionTicketsDisabled {
		return
	}
	mc.sessionLane = lane.New(sessionCacheLimit, &mc.eventsDropped, nil)
	c.ClientSessionCache = &laneSessionCache{
		cache: c.ClientSessionCache,
		mc:    mc,
		lane:  mc.sessionLane,
	}
}

func (l *laneSessionCache) Get(key string) (*tls.ClientSessionState, bool) {
	return l.cache.Get(key)
}

func (l *laneSessionCache) Put(key string, cs *tls.ClientSessionState) {
	l.lane.Do(func() {
		_ = l.mc.call("tls.Config.ClientSessionCache.Put", func() error {
			l.cache.Put(key, cs)
			return nil
		})
	})
}

// checkTLSVersions refuses a configuration that allows a version below TLS
// 1.2, the minimum the server and the client have always required.
func checkTLSVersions(c *tls.Config) error {
	if c.MinVersion < tls.VersionTLS12 {
		return newConfigurationError("ConfigureTLS", fmt.Sprintf("MinVersion %s is below TLS 1.2", tls.VersionName(c.MinVersion)))
	}
	if c.MaxVersion != 0 && c.MaxVersion < c.MinVersion {
		return newConfigurationError("ConfigureTLS", fmt.Sprintf("MaxVersion %s is below MinVersion", tls.VersionName(c.MaxVersion)))
	}
	return nil
}
