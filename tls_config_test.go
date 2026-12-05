// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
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
		// What crypto/tls calls while a request reads or writes (C1).
		{"renegotiation", func(c *tls.Config) error { c.Renegotiation = tls.RenegotiateOnceAsClient; return nil }, ErrConfigurationError},
		{"rand", func(c *tls.Config) error { c.Rand = rand.Reader; return nil }, ErrConfigurationError},
		{"time with a session cache", func(c *tls.Config) error {
			c.Time = time.Now
			c.ClientSessionCache = tls.NewLRUClientSessionCache(1)
			return nil
		}, ErrConfigurationError},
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

// Time is refused only where crypto/tls would call it inside Read: with a
// ClientSessionCache whose tickets are not disabled.
func TestClientConfigureTLS_TimeWithoutSessionTickets(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(*tls.Config)
	}{
		{"no session cache", func(c *tls.Config) { c.Time = time.Now }},
		{"session tickets disabled", func(c *tls.Config) {
			c.Time = time.Now
			c.ClientSessionCache = tls.NewLRUClientSessionCache(1)
			c.SessionTicketsDisabled = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := e2eClientConfig(t, "tcp+tls", "127.0.0.1:5020")
			conf.ConfigureTLS = TLSConfigurerFunc(func(c *tls.Config) error { tc.fn(c); return nil })
			if _, err := New(conf); err != nil {
				t.Fatalf("New: %v", err)
			}
		})
	}
}

// The ClientSessionCache of the hook gets its sessions on a goroutine of the
// client's (C1): Put never runs on the goroutine that reads, a Put that
// blocks holds at most 16 more waiting, the ones beyond are dropped and
// counted in ClientInfo.EventsDropped, and a Put that panics is logged and
// the next one still runs. Get is passed through.
func TestClientSessionCache_PutOnALane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logged := make(chan string, 4)
		inner := &recordingSessionCache{block: make(chan struct{}), panicAt: 1}
		conf := e2eClientConfig(t, "tcp+tls", "127.0.0.1:5020")
		conf.Logger = &chanLogger{errorf: logged}
		conf.ConfigureTLS = TLSConfigurerFunc(func(c *tls.Config) error {
			c.ClientSessionCache = inner
			return nil
		})
		c, err := New(conf)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		cache := c.tlsConfig().ClientSessionCache
		if _, ok := cache.(*laneSessionCache); !ok {
			t.Fatalf("ClientSessionCache is %T, want the client's lane", cache)
		}
		if _, ok := cache.Get("key"); ok || inner.gets.Load() != 1 {
			t.Errorf("Get was not passed through (%d calls)", inner.gets.Load())
		}

		const extra = 3
		cache.Put("first", nil)
		synctest.Wait()
		for i := range sessionCacheLimit + extra {
			cache.Put(strconv.Itoa(i), nil) // returns at once although Put blocks
		}
		if n := inner.puts.Load(); n != 1 {
			t.Fatalf("%d Puts running while the first blocks, want 1", n)
		}
		close(inner.block)
		synctest.Wait()
		if n := inner.puts.Load(); n != 1+sessionCacheLimit {
			t.Errorf("%d Puts ran, want %d", n, 1+sessionCacheLimit)
		}
		if n := c.Info().EventsDropped; n != extra {
			t.Errorf("EventsDropped = %d, want %d", n, extra)
		}
		select {
		case msg := <-logged:
			if !strings.Contains(msg, "ClientSessionCache.Put") {
				t.Errorf("logged %q, want the Put that panicked", msg)
			}
		default:
			t.Error("the Put that panicked was not logged")
		}
	})
}

// recordingSessionCache counts its calls; the first Put blocks until block
// is closed, and the Put numbered panicAt (from 0) panics.
type recordingSessionCache struct {
	gets, puts atomic.Int32
	block      chan struct{}
	panicAt    int32
}

func (r *recordingSessionCache) Get(string) (*tls.ClientSessionState, bool) {
	r.gets.Add(1)
	return nil, false
}

func (r *recordingSessionCache) Put(string, *tls.ClientSessionState) {
	n := r.puts.Add(1) - 1
	if n == 0 {
		<-r.block
	}
	if n == r.panicAt {
		panic("session cache")
	}
}

// chanLogger sends what is logged at error level to errorf.
type chanLogger struct{ errorf chan<- string }

func (*chanLogger) Debugf(string, ...any) {}
func (*chanLogger) Infof(string, ...any)  {}
func (*chanLogger) Warnf(string, ...any)  {}
func (l *chanLogger) Errorf(format string, args ...any) {
	select {
	case l.errorf <- fmt.Sprintf(format, args...):
	default:
	}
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
