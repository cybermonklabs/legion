package natscred

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// TransportObserveProbe has every probe the process makes hand observe its connection right after
// the probe connects and before it closes it (probeConnected), until t ends. Every probe of the
// process runs observe, whichever keeper made it, so observe picks out its own, by the probe's
// name.
func TransportObserveProbe(t testing.TB, observe func(*nats.Conn)) {
	t.Helper()
	probeConnected.Store(&observe)
	t.Cleanup(func() { probeConnected.Store(nil) })
}
