//go:build unix

package testnats

import (
	"fmt"
	"os"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

// exitHold is the forcing of INFRA-8440's row 269 control, never merged: a server's logger whose
// Noticef for nats-server's "Server Exiting.." line, written before the server closes its
// shutdownComplete channel, sleeps hold before it returns, so each server's shutdown takes at least
// hold.
type exitHold struct {
	natsserver.Logger
	name string
	hold time.Duration
}

func (h exitHold) Noticef(format string, args ...any) {
	if format == "Server Exiting.." {
		_, _ = fmt.Fprintf(os.Stderr, "testnats forced exit hold: held %s's exit %s\n", h.name, h.hold)
		time.Sleep(h.hold)
	}
	h.Logger.Noticef(format, args...)
}

// HoldExit makes each of servers' shutdowns wait hold at its "Server Exiting.." line.
func HoldExit(t testing.TB, servers []*Server, hold time.Duration) {
	t.Helper()
	t.Logf("testnats forced exit hold: each server's exit waits %s; testwait.CleanupShare() is %s", hold, testwait.CleanupShare())
	for _, server := range servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		srv.SetLoggerV2(exitHold{Logger: server.log, name: server.name, hold: hold}, false, false, false)
	}
}
