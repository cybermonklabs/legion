//go:build unix

package testnats

import (
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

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

// A proxy relays a client's connection, credentials and all, until Cut: the connection drops at
// once and every dial is refused while it stays cut. Restore lets the client reconnect, and a new
// client connect, through the same URL.
func TestAProxyRelaysUntilCutAndAgainOnceRestored(t *testing.T) {
	t.Parallel()
	proxy := StartProxy(t, URL(t))
	conn, disconnected, reconnected := proxiedClient(t, proxy)
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush through the proxy: %v", err)
	}

	proxy.Cut()
	testwait.Receive(t, "the client's disconnect after the cut", disconnected)
	// The dial's own timer is what is left until testDeadline (left), so only the cut proxy's
	// refusal, which comes at once, ends it with an error: a dial that would get through, however
	// slowly, does.
	if refused, err := natsgo.Connect(proxy.URL(), natsgo.NoReconnect(), natsgo.Timeout(left(t))); err == nil {
		refused.Close()
		t.Fatal("a client connected through a cut proxy")
	}
	// The client tried to reconnect and the cut proxy refused it, which the proxy's own count of
	// refused dials says with no span: the row's own dial through the cut proxy, just above, is one,
	// and any later one is the client's reconnect. A window of 300 ms (before) could pass before the
	// client's first reconnect, whose wait is 50 ms plus up to 100 ms of jitter and a handshake, came
	// at all on a loaded machine. A reconnect that comes first ends the wait and fails the row then,
	// so a cut proxy that relays the client's reconnect fails it at once, not at the test's deadline.
	var through bool
	testwait.Until(t, "the cut proxy to refuse the client's reconnect", func() (int, bool) {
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

	proxy.Restore()
	testwait.Receive(t, "the client's reconnect after the restore", reconnected)
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush after the restore: %v", err)
	}
	Connect(t, proxy.URL()).Close()
}

// echoListener copies back everything it is sent, the far end of a round trip through a proxy: the
// proxy relays bytes whatever protocol they belong to, so this needs no NATS.
func echoListener(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the echo: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}
