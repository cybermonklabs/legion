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

// Request names the reply subject and the message of the request a Withhold holds back, the
// client's own, and an answer another client publishes on that reply subject ends the client's
// request while the request itself never reaches the server: a later publish on the same subject,
// which the Withhold does not match, is the first message a subscriber on the server receives. A
// test has a held request answered in the server's place so. Before anything is held, Request
// names nothing. Catches: a Request that names another subject than the held publish's reply-to,
// whose answer the client never takes, or another message than the publish's payload.
func TestAWithheldRequestIsAnsweredOnTheReplySubjectItsRequestNames(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	seen := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.answered", seen); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	withheld := proxy.Withhold("proxy.answered", "ask")
	if reply, message := withheld.Request(); reply != "" || message != nil {
		t.Fatalf("Request named %q and %q before the proxy held anything", reply, message)
	}
	type answer struct {
		msg *natsgo.Msg
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		msg, err := client.RequestWithContext(testwait.Context(t), "proxy.answered", []byte("ask this"))
		answered <- answer{msg: msg, err: err}
	}()
	testwait.Receive(t, "the proxy to hold back the request", withheld.Held())
	reply, message := withheld.Request()
	if string(message) != "ask this" || !strings.HasPrefix(reply, natsgo.InboxPrefix) {
		t.Fatalf("Request named reply subject %q and message %q, want the client's inbox and its request %q", reply, message, "ask this")
	}
	if err := direct.Publish(reply, []byte("answered")); err != nil {
		t.Fatalf("answer on the held request's reply subject: %v", err)
	}
	if got := testwait.Receive(t, "the held request's answer", answered); got.err != nil || string(got.msg.Data) != "answered" {
		t.Fatalf("the held request ended with %v, %v; want the answer published on its reply subject", got.msg, got.err)
	}
	if err := client.Publish("proxy.answered", []byte("later")); err != nil {
		t.Fatalf("publish after the answer: %v", err)
	}
	if msg := testwait.Receive(t, "the publish sent after the answer", seen); string(msg.Data) != "later" {
		t.Fatalf("the subscriber received %q first, want the later publish: the proxy let the held request through", msg.Data)
	}
}

// A message WithholdServerMessage holds back does not reach the client while the server's later
// messages to it do: of what the server delivers, the message on the held subject that contains the
// held text stays back, and a later message on that subject that does not contain it, and one on
// another subject that does, reach the client in the order the server sent them. Release sends the
// held message on, after them.
func TestAWithheldServerMessageReachesTheClientOnlyOnceReleasedWhileOthersCross(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	seen := make(chan *natsgo.Msg, 4)
	if _, err := client.ChanSubscribe("proxy.server.>", seen); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := client.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	withheld := proxy.WithholdServerMessage("proxy.server.held", "hold this")
	for _, m := range []*natsgo.Msg{
		{Subject: "proxy.server.held", Data: []byte("hold this one")},
		{Subject: "proxy.server.held", Data: []byte("let this pass")},
		{Subject: "proxy.server.other", Data: []byte("hold this too, on another subject")},
	} {
		if err := direct.PublishMsg(m); err != nil {
			t.Fatalf("publish %s: %v", m.Subject, err)
		}
	}
	testwait.Receive(t, "the proxy to hold back the server's message", withheld.Held())
	for _, want := range []string{"let this pass", "hold this too, on another subject"} {
		if msg := testwait.Receive(t, "a message the withhold does not match", seen); string(msg.Data) != want {
			t.Fatalf("the client received %s %q, want %q: the proxy let the held message through or reordered the others", msg.Subject, msg.Data, want)
		}
	}

	withheld.Release()
	if msg := testwait.Receive(t, "the held message after the release", seen); msg.Subject != "proxy.server.held" || string(msg.Data) != "hold this one" {
		t.Fatalf("the client received %s %q after the release, want the held message", msg.Subject, msg.Data)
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
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}
