//go:build unix

package testnats

import (
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func proxiedClient(t *testing.T, proxy *Proxy) (conn *natsgo.Conn, disconnected, reconnected <-chan struct{}) {
	t.Helper()
	down, up := make(chan struct{}, 8), make(chan struct{}, 8)
	dial := until(t, boundOf(t), fmt.Sprintf("a connection through the proxy at %s", proxy.URL()), func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(proxy.URL(),
			natsgo.MaxReconnects(-1),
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
	if refused, err := natsgo.Connect(proxy.URL(), natsgo.NoReconnect(), natsgo.Timeout(left(t))); err == nil {
		refused.Close()
		t.Fatal("a client connected through a cut proxy")
	}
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

// SetLatency slows a proxy that is running: bytes read before it cross at once, and each leg read
// after it is held half the new round trip, as ProxyLatency holds it from the start. A row that
// measures a client over a slow link connects first and slows the link after
// (TestAReadBackOverALinkSlowerThanTheFirstReadWaitFindsTheUpdate). The fake clock never moves
// before SetLatency, so a proxy that held those first bytes would never echo them.
func TestSetLatencyHoldsOnlyWhatTheProxyReadsAfterIt(t *testing.T) {
	t.Parallel()
	const rtt = 200 * time.Millisecond
	start := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	proxy := StartProxy(t, "nats://"+echoListener(t), ProxyClock(fake))
	client, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL(), "nats://"))
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	echo := func(sent string) <-chan string {
		echoed := make(chan string, 1)
		go func() {
			answer := make([]byte, len(sent))
			if _, err := io.ReadFull(client, answer); err != nil {
				echoed <- "the read of the echo failed: " + err.Error()
				return
			}
			echoed <- string(answer)
		}()
		if _, err := client.Write([]byte(sent)); err != nil {
			t.Fatalf("write through the proxy: %v", err)
		}
		return echoed
	}

	if answer := receive(t, boundOf(t), "the bytes written before SetLatency echoed back at once", echo("fast")); answer != "fast" {
		t.Fatalf("the client read %q through the proxy, want the bytes it wrote", answer)
	}
	proxy.SetLatency(rtt)
	echoed := echo("slow")
	armed := fake.AwaitArmed(t, "the proxy holding the leg to the server", 1)
	if want := start.Add(rtt / 2); !armed[0].Equal(want) {
		t.Fatalf("the proxy holds the leg to the server until %s, want %s, half the %s round trip after it read the bytes", armed[0], want, rtt)
	}
	fake.Advance(rtt / 2)
	armed = fake.AwaitArmed(t, "the proxy holding the leg back to the client", 1)
	if want := start.Add(rtt); !armed[0].Equal(want) {
		t.Fatalf("the proxy holds the leg back until %s, want %s, half the %s round trip after the echo answered", armed[0], want, rtt)
	}
	fake.Advance(rtt / 2)
	if answer := receive(t, boundOf(t), "the bytes written after SetLatency echoed back through the proxy", echoed); answer != "slow" {
		t.Fatalf("the client read %q through the proxy, want the bytes it wrote", answer)
	}
}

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
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}
