// SPDX-License-Identifier: MIT

package modbus

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"
)

// addrConn is a net.Conn that only knows its remote address.
type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c *addrConn) RemoteAddr() net.Addr { return c.remote }

func pendingFrom(hosts ...string) []net.Conn {
	conns := make([]net.Conn, len(hosts))
	for i, h := range hosts {
		conns[i] = &addrConn{remote: &net.TCPAddr{IP: net.ParseIP(h), Port: 40000 + i}}
	}
	return conns
}

// When every slot is taken, the connection replaced is the oldest one still
// handshaking from the host with the most of them, or from the new
// connection's own host when it has as many.
func TestPickPendingVictim(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending []string
		host    string
		want    int
	}{
		{"none pending", nil, "10.0.0.9", -1},
		{"same host", []string{"10.0.0.1", "10.0.0.1"}, "10.0.0.1", 0},
		{"other host with more", []string{"10.0.0.2", "10.0.0.1", "10.0.0.1"}, "10.0.0.9", 1},
		{"new host, tie: oldest", []string{"10.0.0.2", "10.0.0.1"}, "10.0.0.9", 0},
		{"own host as many as any", []string{"10.0.0.2", "10.0.0.1"}, "10.0.0.1", 1},
		{"own host fewer", []string{"10.0.0.1", "10.0.0.2", "10.0.0.2"}, "10.0.0.1", 1},
	} {
		if got := pickPendingVictim(pendingFrom(tc.pending...), tc.host); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// namedAddr is an address with a host name and a port, not an IP address.
type namedAddr string

func (a namedAddr) Network() string { return "tcp" }
func (a namedAddr) String() string  { return string(a) }

// The source a connection counts against: an IPv4 address, an IPv4-mapped
// IPv6 address as its IPv4 address, an IPv6 address by its /64, without zone
// or port.
func TestSourceOf(t *testing.T) {
	for _, tc := range []struct {
		remote net.Addr
		want   string
	}{
		{&net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 1}, "10.0.0.1"},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:10.0.0.1"), Port: 2}, "10.0.0.1"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1}, "2001:db8::/64"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8::ffff:1:2"), Port: 1}, "2001:db8::/64"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8:0:1::1"), Port: 1}, "2001:db8:0:1::/64"},
		{&net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 1, Zone: "eth0"}, "fe80::/64"},
		{&net.TCPAddr{IP: net.ParseIP("::1"), Port: 1}, "::/64"},
		{&net.UnixAddr{Name: "sock", Net: "unix"}, "sock"},
		{namedAddr("gateway:502"), "gateway"},
		{pipeListenerAddr{}, "pipe"},
		{nil, ""},
	} {
		if got := sourceOf(&addrConn{remote: tc.remote}); got != tc.want {
			t.Errorf("sourceOf(%v) = %q, want %q", tc.remote, got, tc.want)
		}
	}
}

func TestTLSHandshakeTimeoutDefault(t *testing.T) {
	pair, err := tls.X509KeyPair([]byte(serverCert), []byte(serverKey))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(&ServerConfig{
		URL:           "tcp+tls://127.0.0.1:0",
		TLSServerCert: &pair,
		TLSClientCAs:  x509.NewCertPool(),
	}, chaosNewDevice(1))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if got := srv.conf.TLSHandshakeTimeout; got != 10*time.Second {
		t.Errorf("default TLSHandshakeTimeout %v, want 10 s", got)
	}
}
