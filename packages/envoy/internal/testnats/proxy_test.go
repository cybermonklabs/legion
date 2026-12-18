//go:build unix

package testnats

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

// A frozen proxy keeps the client connected and moves nothing: what the client publishes does not
// reach a subscriber, and a flush gets no answer. Restore delivers what was held, and the
// connection that stayed open answers again.
func TestAFrozenProxyKeepsTheConnectionAndMovesNothingUntilRestored(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	conn, _, _ := proxiedClient(t, proxy)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	received := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.frozen", received); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	proxy.Freeze()
	if err := conn.Publish("proxy.frozen", []byte("held")); err != nil {
		t.Fatalf("publish through the frozen proxy: %v", err)
	}
	// nats.go's own request timer is the span that proves the proxy answered nothing: a PONG the
	// server never sent leaves no state to read, and nothing the test does later orders against it.
	if err := conn.FlushTimeout(500 * time.Millisecond); err == nil {
		t.Fatal("a flush through the frozen proxy was answered")
	}
	// The marker reaches the server on the subscriber's own connection, which no freeze holds, and
	// is published after the held one, so a publish a leaking freeze let through is on the channel
	// before it.
	if err := direct.Publish("proxy.frozen", []byte("marker")); err != nil {
		t.Fatalf("publish the marker through the unfrozen connection: %v", err)
	}
	if msg := receive(t, boundOf(t), "the marker published after the frozen publish", received); string(msg.Data) != "marker" {
		t.Fatalf("the subscriber received %q before the marker: a frozen proxy moved it", msg.Data)
	}
	// A freeze that dropped the client would leave it RECONNECTING, which this reads.
	if !conn.IsConnected() {
		t.Fatalf("the client's status is %v behind a frozen proxy, want CONNECTED", conn.Status())
	}

	proxy.Restore()
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush after the restore: %v", err)
	}
	if msg := receive(t, boundOf(t), "the publish the freeze held, after the restore", received); string(msg.Data) != "held" {
		t.Fatalf("the subscriber received %q after the restore, want the held publish", msg.Data)
	}
}

// A publish Withhold holds back does not reach the server while the client's later operations on
// the same connection do: a publish the client sends after a held request reaches a subscriber on
// the server first, as the flush after it says. Held says the proxy holds the request, and Release
// sends it on, after what the connection sent meanwhile, so the server receives it and the request
// is answered.
func TestAWithheldRequestReachesTheServerOnlyOnceReleasedWhileALaterPublishCrosses(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	seen := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.withheld.>", seen); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	withheld := proxy.Withhold("proxy.withheld.request", "hold this")
	type answer struct {
		msg *natsgo.Msg
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		msg, err := client.RequestWithContext(testwait.Context(t), "proxy.withheld.request", []byte("hold this one"))
		answered <- answer{msg: msg, err: err}
	}()
	testwait.Receive(t, "the proxy to hold back the request", withheld.Held())
	if err := client.Publish("proxy.withheld.later", []byte("later")); err != nil {
		t.Fatalf("publish after the held request: %v", err)
	}
	// The server answers the flush once it has read everything the connection sent before it, so
	// the later publish has reached the subscriber by then, and the held request has not.
	if err := client.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush after the held request: %v", err)
	}
	if msg := testwait.Receive(t, "the publish sent after the held request", seen); msg.Subject != "proxy.withheld.later" {
		t.Fatalf("the subscriber received %s %q first, want the later publish: the proxy let the held request through", msg.Subject, msg.Data)
	}

	withheld.Release()
	request := testwait.Receive(t, "the held request after the release", seen)
	if request.Subject != "proxy.withheld.request" || string(request.Data) != "hold this one" {
		t.Fatalf("the subscriber received %s %q after the release, want the held request", request.Subject, request.Data)
	}
	if err := request.Respond([]byte("answered")); err != nil {
		t.Fatalf("answer the released request: %v", err)
	}
	if got := testwait.Receive(t, "the released request's answer", answered); got.err != nil || string(got.msg.Data) != "answered" {
		t.Fatalf("the released request ended with %v, %v; want its answer", got.msg, got.err)
	}
}

// A client that subscribes, publishes with headers and receives the HMSG of its own publish through
// a proxy with an operation recorder gives the recorder each operation once, in order, with its
// direction: its CONNECT, SUB and HPUB as the client's, then the server's HMSG, each whole and on
// the client's one connection. The recorder is handed the HPUB before the proxy passes it on, so
// the server's HMSG, which answers it, is handed over after it.
func TestTheProxyRecordsEachOperationOfBothDirections(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var recorded []ProxyOperation
	proxy := StartProxy(t, URL(t), WithOperationRecorder(func(operation ProxyOperation) {
		mu.Lock()
		defer mu.Unlock()
		recorded = append(recorded, operation)
	}))
	// A dial of its own rather than Connect, whose JetStream wait would put a request and its
	// answer on the connection among the operations this row counts.
	dial := until(t, boundOf(t), fmt.Sprintf("a connection through the proxy at %s", proxy.URL()), func() (dialAttempt, bool) {
		conn, err := natsgo.Connect(proxy.URL(), natsgo.NoReconnect())
		return dialAttempt{conn: conn, err: err}, err == nil
	})
	client := dial.conn
	t.Cleanup(client.Close)
	subscription, err := client.SubscribeSync("proxy.recorded")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	publish := natsgo.NewMsg("proxy.recorded")
	publish.Reply = "proxy.recorded.reply"
	publish.Header.Set("Wire-Probe", "one")
	publish.Data = []byte("recorded payload")
	if err := client.PublishMsg(publish); err != nil {
		t.Fatalf("publish with a header: %v", err)
	}
	if _, err := subscription.NextMsgWithContext(Context(t)); err != nil {
		t.Fatalf("receive the published message: %v", err)
	}

	mu.Lock()
	all := slices.Clone(recorded)
	mu.Unlock()
	// A dial that failed before this one is a connection of its own, which this row does not read.
	subscribed := slices.IndexFunc(all, func(operation ProxyOperation) bool { return operation.Verb == "SUB" })
	if subscribed < 0 {
		t.Fatalf("the recorder was handed no SUB: %+v", all)
	}
	var got []ProxyOperation
	for _, operation := range all {
		if operation.Connection == all[subscribed].Connection {
			got = append(got, operation)
		}
	}
	if len(got) == 0 || got[0].Verb != "CONNECT" || got[0].Direction != FromClient || !strings.HasPrefix(string(got[0].Payload), "{") {
		t.Fatalf("the connection's first operation is %+v, want the client's CONNECT with its JSON", got)
	}
	header := []byte("NATS/1.0\r\nWire-Probe: one\r\n\r\n")
	payload := []byte("recorded payload")
	connection := got[0].Connection
	want := []ProxyOperation{
		got[0],
		{Connection: connection, Direction: FromClient, Verb: "SUB", Subject: "proxy.recorded", SID: "1"},
		{Connection: connection, Direction: FromClient, Verb: "HPUB", Subject: "proxy.recorded", Reply: "proxy.recorded.reply", Header: header, Payload: payload},
		{Connection: connection, Direction: FromServer, Verb: "HMSG", Subject: "proxy.recorded", SID: "1", Reply: "proxy.recorded.reply", Header: header, Payload: payload},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the recorder was handed\n%s\nwant\n%s", operationLines(got), operationLines(want))
	}
}

func TestTheRecorderAndKeptServerEndObserveTheSameTraffic(t *testing.T) {
	t.Parallel()
	t.Run("kept connection", func(t *testing.T) {
		uri := URL(t)
		direct := Connect(t, uri)
		t.Cleanup(direct.Close)
		js, err := jetstream.New(direct)
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		stream, err := js.CreateStream(Context(t), jetstream.StreamConfig{
			Name: "PROXY_KEPT", Subjects: []string{"proxy.kept.stored"}, Storage: jetstream.MemoryStorage,
		})
		if err != nil {
			t.Fatalf("create the stream: %v", err)
		}
		if _, err := stream.CreateConsumer(Context(t), jetstream.ConsumerConfig{Name: "KEPT", AckPolicy: jetstream.AckNonePolicy}); err != nil {
			t.Fatalf("create the pull consumer: %v", err)
		}
		var mu sync.Mutex
		var recorded []ProxyOperation
		delivered := make(chan struct{}, 2)
		fake := clocktest.New(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC))
		proxy := StartProxy(t, uri, ProxyClock(fake), ProxyRecordSubjects(), WithOperationRecorder(func(op ProxyOperation) {
			mu.Lock()
			defer mu.Unlock()
			recorded = append(recorded, op)
			if op.Direction == FromServer && (op.Verb == "MSG" || op.Verb == "HMSG") {
				delivered <- struct{}{}
			}
		}))
		client := connectThroughProxy(t, proxy)
		const inbox = "_INBOX.proxy.kept"
		sub, err := client.QueueSubscribeSync(inbox, "kept")
		if err != nil {
			t.Fatalf("subscribe to the pull inbox: %v", err)
		}
		if err := sub.AutoUnsubscribe(2); err != nil {
			t.Fatalf("limit the inbox subscription: %v", err)
		}
		payload := append(bytes.Repeat([]byte("x"), 3*proxyReadBuffer+1), []byte("\r\nSUB invented 9\r\nPUB invented 0\r\n\r\n")...)
		header := []byte("NATS/1.0\r\nWire-Probe: kept\r\n\r\n")
		outbound := proxy.Withhold("proxy.kept.outbound", "SUB invented")
		if err := client.PublishMsg(&natsgo.Msg{
			Subject: "proxy.kept.outbound", Header: natsgo.Header{"Wire-Probe": []string{"kept"}}, Data: payload,
		}); err != nil {
			t.Fatalf("publish the held message: %v", err)
		}
		testwait.Receive(t, "the outbound message to be held", outbound.Held())
		const pullSubject = "$JS.API.CONSUMER.MSG.NEXT.PROXY_KEPT.KEPT"
		pullPayload := []byte(`{"batch":2,"expires":30000000000}`)
		before := proxy.Traffic()
		if err := client.PublishRequest(pullSubject, inbox, pullPayload); err != nil {
			t.Fatalf("send the pull request: %v", err)
		}
		if err := client.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the pull past the held publish: %v", err)
		}
		traffic := proxy.Traffic()
		if len(traffic.PullRequests) != 1 {
			t.Fatalf("recorded pull requests %+v, want one", traffic.PullRequests)
		}
		connection := traffic.PullRequests[0].Conn
		wantPull := PullRequest{Conn: connection, Subject: pullSubject, Inbox: inbox, At: fake.Now()}
		if traffic.PullRequests[0] != wantPull {
			t.Fatalf("recorded pull %+v, want %+v", traffic.PullRequests[0], wantPull)
		}
		testwait.Receive(t, "the pull request to close Traffic.Changed", before.Changed)
		outbound.Release()
		outbound.Release()
		if err := client.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the released message: %v", err)
		}
		proxy.KeepServerEnds()
		client.Close()
		until(t, boundOf(t), "the proxy to observe the client's closed end", func() (int, bool) {
			proxy.mu.Lock()
			defer proxy.mu.Unlock()
			return len(proxy.conns), len(proxy.conns) == 1
		})
		second := connectThroughProxy(t, proxy)
		if err := second.Publish("proxy.kept.second", []byte("second")); err != nil {
			t.Fatalf("publish on the next connection: %v", err)
		}
		if err := second.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the next connection: %v", err)
		}
		before = proxy.Traffic()
		if _, err := js.PublishMsg(Context(t), &natsgo.Msg{
			Subject: "proxy.kept.stored", Header: natsgo.Header{"Wire-Probe": []string{"kept"}}, Data: payload,
		}); err != nil {
			t.Fatalf("store the message for the kept connection: %v", err)
		}
		if _, err := js.Publish(Context(t), "proxy.kept.stored", []byte("plain")); err != nil {
			t.Fatalf("store the plain message for the kept connection: %v", err)
		}
		testwait.Receive(t, "the server message to close Traffic.Changed", before.Changed)
		testwait.Receive(t, "the recorder to read the complete header message", delivered)
		testwait.Receive(t, "the recorder to read the complete plain message", delivered)
		traffic = proxy.Traffic()
		if len(traffic.KeptDeliveries) != 2 {
			t.Fatalf("recorded kept deliveries %+v, want two", traffic.KeptDeliveries)
		}
		kept, plain := traffic.KeptDeliveries[0], traffic.KeptDeliveries[1]
		if kept.Conn != connection || kept.Inbox != inbox || !strings.HasPrefix(kept.Reply, "$JS.ACK.PROXY_KEPT.KEPT.") {
			t.Fatalf("recorded kept delivery %+v, want the old connection and its pull inbox", kept)
		}
		if plain.Conn != connection || plain.Inbox != inbox || !strings.HasPrefix(plain.Reply, "$JS.ACK.PROXY_KEPT.KEPT.") {
			t.Fatalf("recorded plain delivery %+v, want the old connection and its pull inbox", plain)
		}
		mu.Lock()
		all := slices.Clone(recorded)
		mu.Unlock()
		secondPublish := slices.IndexFunc(all, func(op ProxyOperation) bool {
			return op.Direction == FromClient && op.Verb == "PUB" && op.Subject == "proxy.kept.second"
		})
		if secondPublish < 0 {
			t.Fatal("the recorder saw no publish from the next connection")
		}
		// A dial that failed its handshake is neither of the two clients this row exercises.
		next := all[secondPublish].Connection
		got := slices.DeleteFunc(all, func(op ProxyOperation) bool {
			return op.Connection != connection && op.Connection != next
		})
		if len(got) != 9 || got[0].Verb != "CONNECT" || got[5].Verb != "CONNECT" || got[5].Connection <= connection {
			t.Fatalf("recorded connections and operations:\n%s", operationLines(got))
		}
		want := []ProxyOperation{
			got[0],
			{Connection: connection, Direction: FromClient, Verb: "SUB", Subject: inbox, Queue: "kept", SID: "1"},
			{Connection: connection, Direction: FromClient, Verb: "UNSUB", SID: "1", Max: "2"},
			{Connection: connection, Direction: FromClient, Verb: "HPUB", Subject: "proxy.kept.outbound", Header: header, Payload: payload},
			{Connection: connection, Direction: FromClient, Verb: "PUB", Subject: pullSubject, Reply: inbox, Payload: pullPayload},
			got[5],
			{Connection: got[5].Connection, Direction: FromClient, Verb: "PUB", Subject: "proxy.kept.second", Payload: []byte("second")},
			{Connection: connection, Direction: FromServer, Verb: "HMSG", Subject: "proxy.kept.stored", SID: "1", Reply: kept.Reply, Header: header, Payload: payload},
			{Connection: connection, Direction: FromServer, Verb: "MSG", Subject: "proxy.kept.stored", SID: "1", Reply: plain.Reply, Payload: []byte("plain")},
		}
		if got[0].Connection != connection || !reflect.DeepEqual(got, want) {
			t.Fatalf("recorded operations differ: got %d operations, want %d with complete headers, payloads and stable connection numbers", len(got), len(want))
		}
		if subjects := proxy.TakeSubjects(t); !slices.Equal(subjects, []string{"proxy.kept.outbound", pullSubject, "proxy.kept.second"}) {
			t.Fatalf("recorded subjects %q, want each publish once and no payload text", subjects)
		}
		traffic.PullRequests[0].Inbox = "changed copy"
		traffic.KeptDeliveries[0].Inbox = "changed copy"
		if fresh := proxy.Traffic(); fresh.PullRequests[0] != wantPull || fresh.KeptDeliveries[0] != kept {
			t.Fatalf("a caller changed the proxy's traffic through its snapshot: %+v", fresh)
		}
		proxy.Cut()
		until(t, boundOf(t), "Cut to close the kept server end", func() (int, bool) {
			proxy.mu.Lock()
			defer proxy.mu.Unlock()
			return len(proxy.conns), len(proxy.conns) == 0
		})
	})
	t.Run("invalid protocol", func(t *testing.T) {
		var recorded atomic.Int64
		proxy := StartProxy(t, "nats://"+echoListener(t), WithOperationRecorder(func(ProxyOperation) { recorded.Add(1) }))
		conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL(), "nats://"))
		if err != nil {
			t.Fatalf("dial the proxy: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(boundOf(t).end); err != nil {
			t.Fatalf("bound the invalid stream: %v", err)
		}
		input := []byte("PUB invalid nope\r\nSUB invented 9\r\n")
		if _, err := conn.Write(input); err != nil {
			t.Fatalf("write the invalid stream: %v", err)
		}
		got := make([]byte, len(input))
		if _, err := io.ReadFull(conn, got); err != nil {
			t.Fatalf("read the invalid stream: %v", err)
		}
		if !bytes.Equal(got, input) || recorded.Load() != 0 {
			t.Fatalf("invalid protocol echoed %q and recorded %d operations, want unchanged bytes and none", got, recorded.Load())
		}
	})
}

// operationLines writes each of operations on a line of its own, its header and payload quoted,
// for a failure to show.
func operationLines(operations []ProxyOperation) string {
	lines := make([]string, len(operations))
	for i, operation := range operations {
		lines[i] = fmt.Sprintf("%d %s %s subject=%q reply=%q queue=%q sid=%q max=%q header=%q payload=%q",
			operation.Connection, operation.Direction, operation.Verb, operation.Subject, operation.Reply,
			operation.Queue, operation.SID, operation.Max, operation.Header, operation.Payload)
	}
	return strings.Join(lines, "\n")
}

// echoListener copies back everything it is sent, the far end of the round trip a latency proxy's
// holding is measured over: the proxy relays bytes whatever protocol they belong to, so this needs
// no NATS, and the test then drives the clock with no handshake of its own to carry.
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

// ProxyLatency holds each chunk it relays for half the round trip, on the proxy's own clock, so a
// round trip through the proxy costs rtt: the test's fake clock arms one deadline for each leg,
// half the round trip away from the moment that leg's bytes were read, and nothing moves until the
// test moves the clock to it.
func TestAProxyWithLatencyHoldsEachLegHalfTheRoundTrip(t *testing.T) {
	t.Parallel()
	const rtt = 200 * time.Millisecond
	start := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	proxy := StartProxy(t, "nats://"+echoListener(t), ProxyLatency(rtt), ProxyClock(fake))
	client, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL(), "nats://"))
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	echoed := make(chan string, 1)
	go func() {
		answer := make([]byte, len("ping"))
		if _, err := io.ReadFull(client, answer); err != nil {
			echoed <- "the read of the echo failed: " + err.Error()
			return
		}
		echoed <- string(answer)
	}()

	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatalf("write through the proxy: %v", err)
	}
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
	if answer := receive(t, boundOf(t), "the bytes echoed back through the proxy", echoed); answer != "ping" {
		t.Fatalf("the client read %q through the proxy, want the bytes it wrote", answer)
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

// sinkListener takes every connection's bytes and counts them, the far end a rate proxy's
// throughput is read at: the proxy relays bytes whatever protocol they belong to, so this needs no
// NATS, and the test drives the proxy's clock with no handshake of its own to carry.
func sinkListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the sink: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var received atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buffer := make([]byte, 32<<10)
				for {
					read, err := conn.Read(buffer)
					received.Add(int64(read))
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return listener.Addr().String(), &received
}

// ProxyRate moves no faster than its rate, on the proxy's own clock: after each read it relays it
// waits the read's length at the rate before it reads again, so a payload of twice the rate
// crosses only once the test has moved the clock through at least that payload's time at the
// rate. The proxy forwards each read before it waits for it, so the last read of the payload, up
// to proxyReadBuffer bytes, crosses uncharged; the bound allows exactly that and nothing more.
// The test moves the fake to each wait the proxy arms and sums the waits, so what it reads is the
// proxy's own charge for the bytes and no machine's speed.
func TestAProxyWithARateMovesNoFasterThanIt(t *testing.T) {
	t.Parallel()
	const rate = 200_000
	fake := clocktest.New(time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC))
	sink, received := sinkListener(t)
	proxy := StartProxy(t, "nats://"+sink, ProxyRate(rate), ProxyClock(fake))
	client, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL(), "nats://"))
	if err != nil {
		t.Fatalf("dial the proxy: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	total := int64(2 * rate)
	// The write backs up behind the proxy's rate, so it runs beside the test, which moves the
	// clock; a write that failed leaves the sink short, which the wait below names.
	go func() { _, _ = client.Write(make([]byte, total)) }()

	var charged time.Duration
	end := boundOf(t)
	for {
		crossed := until(t, end, "the proxy's next wait on its rate, or the whole payload across it", func() (string, bool) {
			if got := received.Load(); got >= total {
				return "all", true
			} else if len(fake.Armed()) == 0 {
				return fmt.Sprintf("%d of %d bytes across, and no wait armed", got, total), false
			}
			return "a wait armed", true
		})
		if crossed == "all" {
			break
		}
		at := fake.Armed()[0]
		charged += at.Sub(fake.Now())
		fake.Set(at)
	}
	if least := time.Duration(total-proxyReadBuffer) * time.Second / rate; charged < least {
		t.Fatalf("the proxy charged %v on its clock for %d bytes at %d B/s, want at least %v", charged, total, rate, least)
	}
}
