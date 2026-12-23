//go:build natslive

package testnats

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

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

// proxiedClient connects to the proxy's URL as a deployed client does, reconnecting for as long as
// the test runs, and reports each disconnect and reconnect on the returned channels. A dial that
// fails is made again until the end of a wait on a server's own fact (until, testDeadline), as
// Connect's own wait makes its dial again.
func proxiedClient(t *testing.T, proxy *Proxy) (conn *natsgo.Conn, disconnected, reconnected <-chan struct{}) {
	t.Helper()
	down, up := make(chan struct{}, 8), make(chan struct{}, 8)
	dial := until(t, boundOf(t), fmt.Sprintf("a connection through the proxy at %s", proxy.URL()), func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(proxy.URL(),
			natsgo.MaxReconnects(-1),
			// nats.go's own wait between reconnect attempts, shortened from its two seconds so a test
			// that waits for a reconnect is not held by it; no verdict here rests on an attempt not
			// being made within it.
			natsgo.ReconnectWait(50*time.Millisecond),
			natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { down <- struct{}{} }),
			natsgo.ReconnectHandler(func(*natsgo.Conn) { up <- struct{}{} }),
		)
		return dialAttempt{conn: conn, err: err}, err == nil
	})
	t.Cleanup(dial.conn.Close)
	return dial.conn, down, up
}
