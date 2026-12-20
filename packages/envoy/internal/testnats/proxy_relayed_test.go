//go:build natslive

package testnats

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Relayed counts the client's first connection, none of the reconnects the cut proxy refused, and
// the reconnect it relays once restored. A count of every connection the proxy accepted would
// read the refused reconnects too.
func TestTheProxyCountsTheConnectionsItRelayedAndNotThoseItRefusedWhileCut(t *testing.T) {
	t.Parallel()
	proxy := StartProxy(t, URL(t))
	conn, disconnected, reconnected := proxiedClient(t, proxy)
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush through the proxy: %v", err)
	}
	if relayed := proxy.Relayed(); relayed != 1 {
		t.Fatalf("the proxy relayed %d connections once the client connected, want 1", relayed)
	}

	proxy.Cut()
	testwait.Receive(t, "the client's disconnect after the cut", disconnected)
	// A reconnect that comes first ends the wait and fails the test then, as
	// TestAProxyRelaysUntilCutAndAgainOnceRestored's wait does.
	var through bool
	testwait.Until(t, "the cut proxy to refuse two of the client's reconnects", func() (int, bool) {
		select {
		case <-reconnected:
			through = true
			return 0, true
		default:
		}
		refused := proxy.refusedDials()
		return refused, refused >= 2
	})
	if through {
		t.Fatal("the client reconnected through a cut proxy")
	}
	if relayed := proxy.Relayed(); relayed != 1 {
		t.Fatalf("the proxy relayed %d connections once it had refused %d of the client's reconnects, want 1", relayed, proxy.refusedDials())
	}

	proxy.Restore()
	testwait.Receive(t, "the client's reconnect after the restore", reconnected)
	if relayed := proxy.Relayed(); relayed != 2 {
		t.Fatalf("the proxy relayed %d connections once the client reconnected after the restore, want 2", relayed)
	}
}
