// SPDX-License-Identifier: MIT

package modbus

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The share of one source in admission (ServerConfig.MaxPendingPerHost): by
// default max(1, MaxClients/8). While a slot is free every connection is
// admitted; a source runs at most its share of admissions (AllowClient, the
// TLS handshake) at once, the others wait for their turn. When the slots are
// taken, a connection from a source below its share replaces a waiting one
// of the source that holds the most above its share, and one from a source
// at its share is refused. The server runs on in-memory connections with the
// remote addresses the test gives them, inside a testing/synctest bubble.

// dialFrom returns the client end of a new connection from remote, once the
// server accepted it.
func (l *pipeListener) dialFrom(t *testing.T, remote string) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	addr := &net.TCPAddr{IP: net.ParseIP(remote), Port: 40000}
	if addr.IP == nil {
		t.Fatalf("dialFrom: %q is not an IP address", remote)
	}
	select {
	case l.conns <- &addrConn{Conn: server, remote: addr}:
	case <-l.done:
		t.Fatal("dialFrom: the listener is closed")
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// sourceFilter is a ServerConfig.AllowClient that allows every connection;
// for a source in blocked (every source when blocked is nil) it waits until
// gate closes. It counts the calls running by source.
type sourceFilter struct {
	gate    chan struct{}
	blocked map[string]bool

	mu      sync.Mutex
	running map[string]int
}

func newSourceFilter(blocked ...string) *sourceFilter {
	f := &sourceFilter{gate: make(chan struct{}), running: map[string]int{}}
	if len(blocked) > 0 {
		f.blocked = map[string]bool{}
		for _, b := range blocked {
			f.blocked[b] = true
		}
	}
	return f
}

func (f *sourceFilter) AllowClient(remote net.Addr) bool {
	src := sourceOf(&addrConn{remote: remote})
	f.mu.Lock()
	f.running[src]++
	f.mu.Unlock()
	if f.blocked == nil || f.blocked[src] {
		<-f.gate
	}
	f.mu.Lock()
	f.running[src]--
	f.mu.Unlock()
	return true
}

func (f *sourceFilter) runningFor(src string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running[src]
}

func (f *sourceFilter) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.running {
		n += r
	}
	return n
}

// startShareServer starts a tcp server on a pipeListener with the default
// share, the AllowClient filter and the metrics rm.
func startShareServer(t *testing.T, maxClients uint, rm *rejectMetrics, filter ClientFilter, mut func(*ServerConfig)) (*Server, *pipeListener) {
	t.Helper()
	return startAdmissionServer(t, func(c *ServerConfig) {
		c.MaxClients = maxClients
		c.MaxPendingPerHost = 0
		c.Metrics = rm
		c.AllowClient = filter
		if mut != nil {
			mut(c)
		}
	})
}

// rejectedFrom returns the refusals of rm whose address is from remote.
func rejectedFrom(rm *rejectMetrics, remote string) []rejectedConn {
	var out []rejectedConn
	for _, r := range rm.snapshot() {
		if strings.HasPrefix(r.addr, remote+":") || strings.HasPrefix(r.addr, "["+remote+"]:") {
			out = append(out, r)
		}
	}
	return out
}

// One source floods a tcp server whose AllowClient blocks for it, while the
// Logger blocks on every warning: the source fills the free slots, runs its
// share of AllowClient calls and no more, and its connections beyond the
// slots are refused for its share. Each connection of a second source
// replaces a waiting one of the first and is served.
func TestServerSourceShare_FloodLeavesOtherSourcesAdmitted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients, share = 16, 2
		const flooder, other = "192.0.2.1", "192.0.2.2"
		rm := &rejectMetrics{}
		filter := newSourceFilter(flooder)
		logger := newGatedLogger()
		ms, ln := startShareServer(t, maxClients, rm, filter, func(c *ServerConfig) { c.Logger = logger })
		for range maxClients + 4 {
			ln.dialFrom(t, flooder)
		}
		synctest.Wait()
		if got := filter.runningFor(flooder); got != share {
			t.Errorf("AllowClient runs for %d connections of the flooding source, want its share of %d", got, share)
		}

		for range 5 {
			c := ln.dialFrom(t, other)
			synctest.Wait()
			wantRawServed(t, c)
		}
		if got := e2eServerConns(ms); got != maxClients {
			t.Errorf("the server holds %d connections, want %d", got, maxClients)
		}
		if got := filter.runningFor(flooder); got != share {
			t.Errorf("AllowClient runs for %d connections of the flooding source, want %d", got, share)
		}
		if _, waiting := logger.snapshot(); waiting != 1 {
			t.Errorf("%d warnings wait in the Logger, want 1 (the others queued behind it)", waiting)
		}
		// The refusals and replacements are reported once the Logger
		// returns.
		close(logger.gate)
		synctest.Wait()
		if n := countReasons(rm, RejectPerHostLimit); n != 4 {
			t.Errorf("%d connections refused for the source's share, want 4", n)
		}
		if n := countReasons(rm, RejectAdmissionEvicted); n != 5 {
			t.Errorf("%d waiting connections replaced, want 5", n)
		}
		if r := rejectedFrom(rm, other); len(r) != 0 {
			t.Errorf("the other source was refused: %v", r)
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// Eight sources, each at its share, hold every slot: a further connection
// from one of them is refused for its share, one from a ninth source for
// MaxClients. It takes eight sources to deny admission.
func TestServerSourceShare_EightSourcesDenyANinth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients, share = 16, 2
		rm := &rejectMetrics{}
		filter := newSourceFilter()
		ms, ln := startShareServer(t, maxClients, rm, filter, nil)
		for s := 1; s <= 8; s++ {
			for range share {
				ln.dialFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
			}
		}
		synctest.Wait()
		for s := 1; s <= 8; s++ {
			ln.dialFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
		}
		ln.dialFrom(t, "192.0.2.9")
		synctest.Wait()
		if got := filter.total(); got != maxClients {
			t.Errorf("AllowClient runs for %d connections, want %d", got, maxClients)
		}
		if n := countReasons(rm, RejectPerHostLimit); n != 8 {
			t.Errorf("%d refused for a source's share, want 8 (one per source)", n)
		}
		if r := rejectedFrom(rm, "192.0.2.9"); len(r) != 1 || r[0].reason != RejectMaxClients {
			t.Errorf("the ninth source: %v, want one refusal for MaxClients", r)
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// An explicit MaxPendingPerHost sets the share: with 4 of 16, four sources
// at their share deny a fifth.
func TestServerSourceShare_ExplicitShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients, share = 16, 4
		rm := &rejectMetrics{}
		filter := newSourceFilter()
		ms, ln := startShareServer(t, maxClients, rm, filter, func(c *ServerConfig) { c.MaxPendingPerHost = share })
		for s := 1; s <= 4; s++ {
			for range share {
				ln.dialFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
			}
		}
		synctest.Wait()
		ln.dialFrom(t, "192.0.2.1")
		ln.dialFrom(t, "192.0.2.5")
		synctest.Wait()
		if got := filter.runningFor("192.0.2.1"); got != share {
			t.Errorf("AllowClient runs for %d connections of one source, want its share of %d", got, share)
		}
		if r := rejectedFrom(rm, "192.0.2.1"); len(r) != 1 || r[0].reason != RejectPerHostLimit {
			t.Errorf("a source at its share: %v, want one refusal for its share", r)
		}
		if r := rejectedFrom(rm, "192.0.2.5"); len(r) != 1 || r[0].reason != RejectMaxClients {
			t.Errorf("a fifth source: %v, want one refusal for MaxClients", r)
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// Under contention a source keeps no more than its share: eight sources
// that each open one connection more than their share, one after the other,
// end with their share each, the connections above it replaced.
func TestServerSourceShare_ContentionTrimsToShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients, share = 16, 2
		rm := &rejectMetrics{}
		filter := newSourceFilter()
		ms, ln := startShareServer(t, maxClients, rm, filter, nil)
		for s := 1; s <= 8; s++ {
			for range share + 1 {
				ln.dialFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
				synctest.Wait()
			}
		}
		for s := 1; s <= 8; s++ {
			src := net.IPv4(192, 0, 2, byte(s)).String()
			if got := filter.runningFor(src); got != share {
				t.Errorf("AllowClient runs for %d connections of %s, want its share of %d", got, src, share)
			}
		}
		if got := e2eServerConns(ms); got != maxClients {
			t.Errorf("the server holds %d connections, want %d", got, maxClients)
		}
		// Sources 1 to 5 filled the free slots with one connection above
		// their share each; those were replaced. The third connections of
		// sources 6 to 8 were refused.
		if n := countReasons(rm, RejectAdmissionEvicted); n != 5 {
			t.Errorf("%d connections replaced, want 5", n)
		}
		if n := countReasons(rm, RejectPerHostLimit); n != 3 {
			t.Errorf("%d refused for a source's share, want 3", n)
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// An IPv6 source is its /64, and an IPv4-mapped IPv6 address is its IPv4
// address: with every slot held, a source at its share through distinct
// addresses is refused, another /64 is another source.
func TestServerSourceShare_IPv6Prefix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients = 16
		rm := &rejectMetrics{}
		filter := newSourceFilter()
		ms, ln := startShareServer(t, maxClients, rm, filter, nil)
		for _, a := range []string{"2001:db8::1", "2001:db8::2", "::ffff:192.0.2.7", "192.0.2.7"} {
			ln.dialFrom(t, a)
		}
		for s := 1; s <= 6; s++ {
			for range 2 {
				ln.dialFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
			}
		}
		synctest.Wait()
		ln.dialFrom(t, "2001:db8::3")
		ln.dialFrom(t, "::ffff:192.0.2.7")
		ln.dialFrom(t, "2001:db8:0:1::1")
		synctest.Wait()
		if n := countReasons(rm, RejectPerHostLimit); n != 2 {
			t.Errorf("%d refused for a source's share, want 2 (rejections %v)", n, rm.snapshot())
		}
		if r := rejectedFrom(rm, "2001:db8:0:1::1"); len(r) != 1 || r[0].reason != RejectMaxClients {
			t.Errorf("another /64: %v, want one refusal for MaxClients", r)
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// dialGrouped connects share+2 times from distinct addresses of one /64,
// once from another /64, and share+1 times from one IPv4 address, first as
// IPv4-mapped IPv6. With a limit of share per source, three are refused.
func dialGrouped(t *testing.T, ln *pipeListener, share int) {
	t.Helper()
	for i := range share + 2 {
		ln.dialFrom(t, fmt.Sprintf("2001:db8::%x", i+1))
	}
	ln.dialFrom(t, "2001:db8:0:1::1")
	for range share {
		ln.dialFrom(t, "::ffff:192.0.2.7")
	}
	ln.dialFrom(t, "192.0.2.7")
}

// An explicit MaxClientsPerHost groups established connections the same way.
func TestServerMaxClientsPerHost_IPv6Prefix(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 3
		rm := &rejectMetrics{}
		ms, ln := startAdmissionServer(t, func(c *ServerConfig) {
			c.MaxClients = 16
			c.MaxClientsPerHost = limit
			c.Metrics = rm
		})
		dialGrouped(t, ln, limit)
		synctest.Wait()

		if got, want := e2eServerConns(ms), 2*limit+1; got != want {
			t.Errorf("the server holds %d connections, want %d", got, want)
		}
		if n := countReasons(rm, RejectPerHostLimit); n != 3 {
			t.Errorf("%d refused for MaxClientsPerHost, want 3 (rejections %v)", n, rm.snapshot())
		}
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// sourceGate is a GetCertificate that, for a source in blocked, waits until
// release closes, whatever the handshake's context; it counts the calls
// running by source.
type sourceGate struct {
	release chan struct{}
	blocked map[string]bool
	mu      sync.Mutex
	running map[string]int
}

func newSourceGate(blocked ...string) *sourceGate {
	g := &sourceGate{release: make(chan struct{}), blocked: map[string]bool{}, running: map[string]int{}}
	for _, b := range blocked {
		g.blocked[b] = true
	}
	return g
}

func (g *sourceGate) install(c *tls.Config) {
	cert := c.Certificates[0]
	c.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		src := sourceOf(hello.Conn)
		g.mu.Lock()
		g.running[src]++
		g.mu.Unlock()
		defer func() {
			g.mu.Lock()
			g.running[src]--
			g.mu.Unlock()
		}()
		if g.blocked[src] {
			<-g.release // ignores the handshake's context
		}
		return &cert, nil
	}
}

func (g *sourceGate) runningFor(src string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running[src]
}

func (p *pipeTLS) clientFrom(t *testing.T, remote string) *tls.Conn {
	t.Helper()
	return tls.Client(p.ln.dialFrom(t, remote), &tls.Config{
		RootCAs:      p.pki.ca.pool,
		Certificates: []tls.Certificate{p.pki.clientCert},
		ServerName:   "localhost",
		Time:         func() time.Time { return p.now },
	})
}

// startFrom begins a TLS handshake with the server on a new connection from
// remote, as start does.
func (p *pipeTLS) startFrom(t *testing.T, remote string) {
	t.Helper()
	c := p.clientFrom(t, remote)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.HandshakeContext(ctx) }()
	synctest.Wait()
}

// connectFrom opens a TLS connection from remote, completes its handshake
// and waits until the server completed its side.
func (p *pipeTLS) connectFrom(t *testing.T, remote string) *tls.Conn {
	t.Helper()
	c := p.clientFrom(t, remote)
	if err := c.HandshakeContext(context.Background()); err != nil {
		t.Fatalf("handshake from %s: %v", remote, err)
	}
	synctest.Wait()
	return c
}

// startShareTLS starts a tcp+tls server on a pipeListener with the default
// share, MaxClients maxClients, the AllowClient filter and the
// GetCertificate g.
func startShareTLS(t *testing.T, pki *e2ePKIData, now time.Time, maxClients uint, rm *rejectMetrics, filter ClientFilter, g *sourceGate, logger Logger) *pipeTLS {
	t.Helper()
	return startPipeTLSServer(t, pki, now, func(conf *ServerConfig) {
		conf.MaxClients = maxClients
		conf.MaxPendingPerHost = 0
		conf.Metrics = rm
		conf.AllowClient = filter
		if logger != nil {
			conf.Logger = logger
		}
		base := conf.ConfigureTLS
		conf.ConfigureTLS = TLSConfigurerFunc(func(c *tls.Config) error {
			if err := base.ConfigureTLS(c); err != nil {
				return err
			}
			g.install(c)
			return nil
		})
	})
}

// On tcp+tls, once MaxClients replaced handshakes still run their
// GetCertificate, one source floods with an AllowClient that blocks for it:
// a second source's connections, opened one after the other, are each
// admitted by replacing a waiting connection of the first, and served. A
// Logger that blocks on every warning does not hold that up.
func TestServerSourceShare_TLSFloodAfterReplacedBound(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		const maxClients = 8 // a share of 1
		const flooder, other = "192.0.2.1", "192.0.2.2"
		stalled := func(s int) string { return net.IPv4(192, 0, 2, byte(10+s)).String() }
		g := newSourceGate()
		for s := 1; s <= maxClients; s++ {
			g.blocked[stalled(s)] = true
		}
		filter := newSourceFilter(flooder)
		rm := &rejectMetrics{}
		logger := newGatedLogger()
		p := startShareTLS(t, pki, now, maxClients, rm, filter, g, logger)

		// Eight sources stall in GetCertificate; eight more replace them,
		// complete their handshakes and leave: MaxClients replaced
		// handshakes still run.
		for s := 1; s <= maxClients; s++ {
			p.startFrom(t, stalled(s))
		}
		var replacing []*tls.Conn
		for s := 1; s <= maxClients; s++ {
			replacing = append(replacing, p.connectFrom(t, net.IPv4(192, 0, 2, byte(20+s)).String()))
		}
		for _, c := range replacing {
			_ = c.Close()
		}
		synctest.Wait()
		if got := p.evicted(); got != maxClients {
			t.Fatalf("%d replaced handshakes still run, want %d", got, maxClients)
		}

		// The flood fills the free slots; one connection runs AllowClient.
		for range maxClients + 4 {
			p.startFrom(t, flooder)
		}
		if got := filter.runningFor(flooder); got != 1 {
			t.Errorf("AllowClient runs for %d connections of the flooding source, want its share of 1", got)
		}

		for range 4 {
			c := p.connectFrom(t, other)
			// The server's handler answers with an exception: served.
			sendReadRequest(t, c)
			_ = c.SetReadDeadline(time.Now().Add(e2eWait))
			if _, err := io.ReadFull(c, make([]byte, 9)); err != nil {
				t.Fatalf("response: %v", err)
			}
		}
		if got := p.evicted(); got != maxClients {
			t.Errorf("%d replaced handshakes counted, want %d: a waiting connection replaced runs no callback", got, maxClients)
		}
		close(logger.gate)
		synctest.Wait()
		if n := countReasons(rm, RejectPerHostLimit); n != 4 {
			t.Errorf("%d refused for the source's share, want 4", n)
		}
		if n := countReasons(rm, RejectTLSHandshakeEvicted); n != maxClients+4 {
			t.Errorf("%d handshakes replaced, want %d", n, maxClients+4)
		}
		if r := rejectedFrom(rm, other); len(r) != 0 {
			t.Errorf("the other source was refused: %v", r)
		}
		close(filter.gate)
		close(g.release)
		synctest.Wait()
		if err := p.server.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// A replaced connection whose callback still runs counts toward its
// source's share: on tcp+tls with MaxClients 8 (a share of 1), a source
// whose only handshake was replaced while GetCertificate ran is refused
// until it returns, while the slots are taken by others.
func TestServerSourceShare_ReplacedCountsTowardShare(t *testing.T) {
	pki := e2ePKI(t)
	now := time.Now()
	synctest.Test(t, func(t *testing.T) {
		const maxClients = 8
		const source = "192.0.2.1"
		g := newSourceGate()
		for s := 1; s <= 9; s++ {
			g.blocked[net.IPv4(192, 0, 2, byte(s)).String()] = true
		}
		rm := &rejectMetrics{}
		p := startShareTLS(t, pki, now, maxClients, rm, nil, g, nil)
		p.startFrom(t, source)
		// Seven other sources fill the slots; an eighth replaces the
		// oldest handshake, the source's.
		for s := 2; s <= 9; s++ {
			p.startFrom(t, net.IPv4(192, 0, 2, byte(s)).String())
		}
		if got := p.evicted(); got != 1 {
			t.Fatalf("%d handshakes replaced, want 1", got)
		}
		for range 3 {
			p.startFrom(t, source)
		}
		if got := g.runningFor(source); got != 1 {
			t.Errorf("%d handshakes of the source in GetCertificate, want its share of 1", got)
		}
		if n := countReasons(rm, RejectPerHostLimit); n != 3 {
			t.Errorf("%d refused for the source's share, want 3 (rejections %v)", n, rm.snapshot())
		}
		close(g.release)
		synctest.Wait()
		if err := p.server.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}

// On a server with free slots, a burst from one source is admitted whole:
// over tcp with an AllowClient that takes a while, connections opened one
// after the other and used afterwards are all served; over tcp+tls,
// handshakes begun at once all complete, one after the other. Admitted
// connections do not count toward the share.
func TestServerSourceShare_BurstOnIdleServer(t *testing.T) {
	const maxClients = 10 // the default: a share of 1
	t.Run("tcp with AllowClient", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rm := &rejectMetrics{}
			slow := ClientFilterFunc(func(net.Addr) bool { time.Sleep(time.Millisecond); return true })
			ms, ln := startShareServer(t, maxClients, rm, slow, nil)
			var conns []net.Conn
			for range maxClients {
				conns = append(conns, ln.dialFrom(t, "192.0.2.1"))
			}
			for _, c := range conns {
				wantRawServed(t, c)
			}
			if r := rm.snapshot(); len(r) != 0 {
				t.Errorf("rejections %v, want none", r)
			}
			if err := ms.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		})
	})
	t.Run("tcp", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			rm := &rejectMetrics{}
			ms, ln := startShareServer(t, maxClients, rm, nil, nil)
			for range maxClients {
				ln.dialFrom(t, "192.0.2.1")
				synctest.Wait()
			}
			if got := e2eServerConns(ms); got != maxClients {
				t.Errorf("the server holds %d connections of one source, want %d", got, maxClients)
			}
			if r := rm.snapshot(); len(r) != 0 {
				t.Errorf("rejections %v, want none", r)
			}
			if err := ms.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		})
	})
	t.Run("tcp+tls", func(t *testing.T) {
		pki := e2ePKI(t)
		now := time.Now()
		synctest.Test(t, func(t *testing.T) {
			rm := &rejectMetrics{}
			g := newSourceGate()
			p := startShareTLS(t, pki, now, maxClients, rm, nil, g, nil)
			errs := make(chan error, maxClients)
			for range maxClients {
				c := p.clientFrom(t, "192.0.2.1")
				go func() { errs <- c.HandshakeContext(context.Background()) }()
			}
			for range maxClients {
				if err := <-errs; err != nil {
					t.Errorf("handshake: %v", err)
				}
			}
			synctest.Wait()
			if got := e2eServerConns(p.server); got != maxClients {
				t.Errorf("the server holds %d connections of one source, want %d", got, maxClients)
			}
			if r := rm.snapshot(); len(r) != 0 {
				t.Errorf("rejections %v, want none", r)
			}
			if err := p.server.Stop(); err != nil {
				t.Fatalf("Stop: %v", err)
			}
		})
	})
}
