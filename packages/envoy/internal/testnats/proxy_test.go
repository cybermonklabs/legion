//go:build unix

package testnats

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

// dialProxy opens a connection to the proxy that reads nothing yet, closed when the test ends.
func dialProxy(t *testing.T, proxy *Proxy) net.Conn {
	t.Helper()
	address, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatalf("read the proxy's URL %q: %v", proxy.URL(), err)
	}
	conn, err := (&net.Dialer{}).DialContext(Context(t), "tcp", address.Host)
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := Context(t).Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
	}
	return conn
}

// firstINFO is the first line conn reads, its server's INFO, as its fields, each still as JSON.
func firstINFO(t *testing.T, conn net.Conn) map[string]json.RawMessage {
	t.Helper()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read the first line through the proxy: %v", err)
	}
	body, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "INFO ")
	if !ok {
		t.Fatalf("the first line through the proxy is %q, want an INFO", line)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatalf("decode the INFO %q: %v", body, err)
	}
	return fields
}

// A connection that opens after AnnounceBuild reads the version and git_commit it was given in its
// server's first INFO, and neither of them where it was given empty, and nats.go connects through
// it. A connection opened before the call reads the server's own.
func TestAProxyAnnouncesTheBuildItIsGiven(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	proxy := StartProxy(t, server.URL())
	ownVersion := Connect(t, server.URL()).ConnectedServerVersion()
	if got := string(firstINFO(t, dialProxy(t, proxy))["version"]); got != `"`+ownVersion+`"` {
		t.Errorf("a connection through the proxy before AnnounceBuild reads version %s, want the server's own %q", got, ownVersion)
	}

	proxy.AnnounceBuild("2.15.4-envoy.1", "abc1234")
	info := firstINFO(t, dialProxy(t, proxy))
	if got := string(info["version"]); got != `"2.15.4-envoy.1"` {
		t.Errorf("the INFO after AnnounceBuild names version %s, want \"2.15.4-envoy.1\"", got)
	}
	if got := string(info["git_commit"]); got != `"abc1234"` {
		t.Errorf("the INFO after AnnounceBuild names git_commit %s, want \"abc1234\"", got)
	}
	if err := Connect(t, proxy.URL()).FlushWithContext(Context(t)); err != nil {
		t.Errorf("flush a client through the proxy: %v", err)
	}

	proxy.AnnounceBuild("", "")
	info = firstINFO(t, dialProxy(t, proxy))
	for _, field := range []string{"version", "git_commit"} {
		if got, ok := info[field]; ok {
			t.Errorf("the INFO after an empty AnnounceBuild names %s %s, want none", field, got)
		}
	}
	if err := Connect(t, proxy.URL()).FlushWithContext(Context(t)); err != nil {
		t.Errorf("flush a client through the proxy: %v", err)
	}
}

// A connection that opens after AnnounceUnreadableBuild reads, in its server's first INFO, a
// git_commit that is a number, which no reader of the build as two strings decodes, and nats.go,
// which reads no git_commit, connects through it.
func TestAProxyAnnouncesABuildNoReaderOfItsStringsCanRead(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	proxy := StartProxy(t, server.URL())
	proxy.AnnounceUnreadableBuild()
	info := firstINFO(t, dialProxy(t, proxy))
	var build struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	whole, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("encode the INFO again: %v", err)
	}
	if err := json.Unmarshal(whole, &build); err == nil {
		t.Errorf("the INFO after AnnounceUnreadableBuild decodes as version %q and git_commit %q, want no decode", build.Version, build.GitCommit)
	}
	if err := Connect(t, proxy.URL()).FlushWithContext(Context(t)); err != nil {
		t.Errorf("flush a client through the proxy: %v", err)
	}
}

// A publish a Withhold holds back and then drops never reaches the server, and a later publish on
// the same subject crosses: a subscriber on the server receives only the later one.
func TestADroppedWithholdNeverReachesTheServer(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	proxy := StartProxy(t, server.URL())
	direct := Connect(t, server.URL())
	received := make(chan string, 4)
	if _, err := direct.Subscribe("drop.subject", func(msg *natsgo.Msg) { received <- string(msg.Data) }); err != nil {
		t.Fatalf("subscribe on the server: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	client := Connect(t, proxy.URL())
	withheld := proxy.Withhold("drop.subject", "")
	if err := client.Publish("drop.subject", []byte("dropped")); err != nil {
		t.Fatalf("publish the message the proxy drops: %v", err)
	}
	testwait.Receive(t, "the proxy to hold the publish back", withheld.Held())
	withheld.Drop()
	if err := client.Publish("drop.subject", []byte("after")); err != nil {
		t.Fatalf("publish after the drop: %v", err)
	}
	if got := testwait.Receive(t, "a publish on the subject to reach the subscriber", received); got != "after" {
		t.Errorf("the subscriber received %q first, want only the publish made after the drop", got)
	}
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
				// The peer ended the echo; closing its socket sends no result the test reads.
				defer func() { _ = conn.Close() }()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}
