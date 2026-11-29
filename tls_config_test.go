// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"errors"
	"sync/atomic"
	"testing"
)

// ServerConfig.ConfigureTLS and Config.ConfigureTLS: a hook may add to the TLS
// configuration but not remove what MBAPS requires; one that does is a
// configuration error, and the configuration it leaves is the one used.

func TestServerConfigureTLS_Refused(t *testing.T) {
	hookErr := errors.New("no key store")
	for _, tc := range []struct {
		name string
		fn   func(*tls.Config) error
		want error
	}{
		{"client auth", func(c *tls.Config) error { c.ClientAuth = tls.VerifyClientCertIfGiven; return nil }, ErrConfigurationError},
		{"no client CAs", func(c *tls.Config) error { c.ClientCAs = nil; return nil }, ErrConfigurationError},
		{"TLS 1.0", func(c *tls.Config) error { c.MinVersion = tls.VersionTLS10; return nil }, ErrConfigurationError},
		{"max below min", func(c *tls.Config) error { c.MaxVersion = tls.VersionTLS11; return nil }, ErrConfigurationError},
		{"per-client config", func(c *tls.Config) error {
			c.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return nil, nil }
			return nil
		}, ErrConfigurationError},
		{"no certificate", func(c *tls.Config) error { c.Certificates = nil; return nil }, ErrConfigurationError},
		{"hook error", func(*tls.Config) error { return hookErr }, hookErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := e2eServerConfig(t, "tcp+tls", "127.0.0.1:0")
			conf.ConfigureTLS = TLSConfigurerFunc(tc.fn)
			_, err := NewServer(&conf, e2eNewDevice())
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrConfigurationError) {
				t.Fatalf("NewServer: %v, want an error matching %v and ErrConfigurationError", err, tc.want)
			}
		})
	}
	t.Run("tcp", func(t *testing.T) {
		_, err := NewServer(&ServerConfig{URL: "tcp://127.0.0.1:0", ConfigureTLS: TLSConfigurerFunc(func(*tls.Config) error { return nil })}, e2eNewDevice())
		if !errors.Is(err, ErrConfigurationError) {
			t.Fatalf("NewServer: %v, want ErrConfigurationError", err)
		}
	})
}

// The configuration the hook returns is the one every handshake uses: its
// VerifyConnection decides, on the server's side, after the chain was
// verified.
func TestServerConfigureTLS_Used(t *testing.T) {
	var refuse atomic.Bool
	var called atomic.Int32
	m := &surfaceMetrics{}
	p := e2eStart(t, "tcp+tls", e2eNewDevice(), e2eOpts{noOpen: true, server: func(c *ServerConfig) {
		c.Metrics = m
		c.ConfigureTLS = TLSConfigurerFunc(func(cfg *tls.Config) error {
			cfg.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
			cfg.VerifyConnection = func(cs tls.ConnectionState) error {
				called.Add(1)
				if len(cs.VerifiedChains) == 0 {
					return errors.New("not verified")
				}
				if refuse.Load() {
					return errors.New("refused by the hook")
				}
				return nil
			}
			return nil
		})
	}})
	if err := p.client.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := p.client.ReadHoldingRegister(t.Context(), e2eUnit, 1); err != nil {
		t.Fatalf("read: %v", err)
	}
	if called.Load() == 0 {
		t.Fatal("VerifyConnection of the hook was not called")
	}
	_ = p.client.Close()
	refuse.Store(true)
	refused := p.newClient(nil)
	if err := refused.Open(); err == nil {
		if _, err := refused.ReadHoldingRegister(t.Context(), e2eUnit, 1); err == nil {
			t.Fatal("served although the hook's VerifyConnection refused")
		}
	}
	e2eEventually(t, "the failed handshake reported", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return len(m.handshake) == 2 && m.handshake[1].Err != nil
	})
}

func TestClientConfigureTLS_Refused(t *testing.T) {
	hookErr := errors.New("no key store")
	for _, tc := range []struct {
		name string
		fn   func(*tls.Config) error
		want error
	}{
		{"skip verify", func(c *tls.Config) error { c.InsecureSkipVerify = true; return nil }, ErrConfigurationError},
		{"system roots", func(c *tls.Config) error { c.RootCAs = nil; return nil }, ErrConfigurationError},
		{"no server name", func(c *tls.Config) error { c.ServerName = ""; return nil }, ErrConfigurationError},
		{"no certificate", func(c *tls.Config) error { c.Certificates = nil; return nil }, ErrConfigurationError},
		{"TLS 1.1", func(c *tls.Config) error { c.MinVersion = tls.VersionTLS11; return nil }, ErrConfigurationError},
		{"hook error", func(*tls.Config) error { return hookErr }, hookErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := e2eClientConfig(t, "tcp+tls", "127.0.0.1:5020")
			conf.ConfigureTLS = TLSConfigurerFunc(tc.fn)
			_, err := New(conf)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrConfigurationError) {
				t.Fatalf("New: %v, want an error matching %v and ErrConfigurationError", err, tc.want)
			}
		})
	}
	t.Run("tcp", func(t *testing.T) {
		_, err := New(Config{URL: "tcp://127.0.0.1:502", ConfigureTLS: TLSConfigurerFunc(func(*tls.Config) error { return nil })})
		if !errors.Is(err, ErrConfigurationError) {
			t.Fatalf("New: %v, want ErrConfigurationError", err)
		}
	})
}

// The client uses the configuration the hook returns: a ServerName the
// server's certificate does not carry fails the handshake, and the hook's
// VerifyConnection runs.
func TestClientConfigureTLS_Used(t *testing.T) {
	p := e2eStart(t, "tcp+tls", e2eNewDevice(), e2eOpts{noOpen: true})
	var called atomic.Int32
	ok := p.newClient(func(c *Config) {
		c.ConfigureTLS = TLSConfigurerFunc(func(cfg *tls.Config) error {
			cfg.VerifyConnection = func(tls.ConnectionState) error { called.Add(1); return nil }
			return nil
		})
	})
	if err := ok.Open(); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := ok.ReadHoldingRegister(context.Background(), e2eUnit, 1); err != nil {
		t.Fatalf("read: %v", err)
	}
	if called.Load() == 0 {
		t.Error("VerifyConnection of the hook was not called")
	}
	other := p.newClient(func(c *Config) {
		c.ConfigureTLS = TLSConfigurerFunc(func(cfg *tls.Config) error {
			cfg.ServerName = "not-the-server.example"
			return nil
		})
	})
	if err := other.Open(); err == nil {
		t.Fatal("connected although the certificate does not name the hook's ServerName")
	}
}

// TransportConfig carries the hook into the Config NewConfig builds.
func TestNewConfig_ConfigureTLS(t *testing.T) {
	var called bool
	tc := TransportConfig{URL: "tcp+tls://localhost:5020", ConfigureTLS: TLSConfigurerFunc(func(*tls.Config) error { called = true; return nil })}
	pki := e2ePKI(t)
	tc.TLSClientCert, tc.TLSRootCAs = &pki.clientCert, pki.ca.pool
	if _, err := New(NewConfig(tc, ExecutionConfig{}, ObservabilityConfig{})); err != nil {
		t.Fatalf("New: %v", err)
	}
	if !called {
		t.Error("the hook of TransportConfig was not called")
	}
}
