// SPDX-License-Identifier: MIT

package modbus

import (
	"testing"
	"testing/synctest"
)

// UnlimitedPendingPerHost restores the behaviour up to v1.27.0: one source
// runs AllowClient for every slot at once, and a connection from another
// source is refused for MaxClients instead of replacing one.
func TestServerSourceShare_Unlimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const maxClients = 16
		rm := &rejectMetrics{}
		filter := newSourceFilter()
		ms, ln := startShareServer(t, maxClients, rm, filter, func(c *ServerConfig) {
			c.MaxPendingPerHost = UnlimitedPendingPerHost
		})
		for range maxClients {
			ln.dialFrom(t, "192.0.2.1")
		}
		ln.dialFrom(t, "192.0.2.1")
		ln.dialFrom(t, "192.0.2.2")
		synctest.Wait()
		if got := filter.runningFor("192.0.2.1"); got != maxClients {
			t.Errorf("AllowClient runs for %d connections of one source, want %d", got, maxClients)
		}
		if n := countReasons(rm, RejectMaxClients); n != 2 || len(rm.snapshot()) != 2 {
			t.Errorf("rejections %v, want two for MaxClients", rm.snapshot())
		}
		close(filter.gate)
		if err := ms.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
	})
}
