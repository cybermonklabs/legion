//go:build unix

package testnats

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync/atomic"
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

func TestPublicationControlsReadOnlyCompleteFramedHeaders(t *testing.T) {
	t.Parallel()
	wire := []byte("PUB private.DATA inbox 21\r\nKV-Operation: DEL\r\n\x00x\r\n" +
		"HPUB private.DELETE reply 42 45\r\nNATS/1.0\r\nKV-Operation: DEL\r\nX-Bin: \x00\xff\r\n\r\n\x00\r\n\r\n" +
		"PING\r\n")
	for _, width := range []int{1, 7, len(wire)} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			proxy := &Proxy{}
			var seen []Publication
			control := proxy.ControlPublications("private.", func(publication Publication) PublicationControl {
				publication.Headers = bytes.Clone(publication.Headers)
				publication.Data = bytes.Clone(publication.Data)
				seen = append(seen, publication)
				return PublicationControl{}
			})
			defer control.Release()
			queue := &relayQueue{chunks: make(chan proxyChunk, 32)}
			parser := &clientOperations{}
			var forwarded []byte
			for start := 0; start < len(wire); start += width {
				out := parser.split(wire[start:min(start+width, len(wire))], []*Withheld{control}, queue, time.Time{})
				for len(queue.chunks) > 0 {
					forwarded = append(forwarded, (<-queue.chunks).data...)
				}
				forwarded = append(forwarded, out...)
			}
			if !bytes.Equal(forwarded, wire) {
				t.Fatalf("forwarded %q, want %q", forwarded, wire)
			}
			if len(seen) != 2 {
				t.Fatalf("controlled publications = %v, want both complete publications", seen)
			}
			if seen[0].Subject != "private.DATA" || seen[0].Reply != "inbox" || len(seen[0].Headers) != 0 ||
				!bytes.Equal(seen[0].Data, []byte("KV-Operation: DEL\r\n\x00x")) || seen[0].Header("KV-Operation") != "" {
				t.Fatalf("PUB boundaries = %+v", seen[0])
			}
			if seen[1].Subject != "private.DELETE" || seen[1].Reply != "reply" ||
				!bytes.Equal(seen[1].Headers, []byte("NATS/1.0\r\nKV-Operation: DEL\r\nX-Bin: \x00\xff\r\n\r\n")) ||
				!bytes.Equal(seen[1].Data, []byte("\x00\r\n")) || seen[1].Header("KV-Operation") != "DEL" {
				t.Fatalf("HPUB boundaries = %+v", seen[1])
			}
		})
	}
}

func TestPublicationControlsHoldOneKeyWhileLaterOperationsCross(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	received := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.control.>", received); err != nil {
		t.Fatal(err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	control := proxy.ControlPublications("proxy.control.", func(publication Publication) PublicationControl {
		return PublicationControl{Hold: publication.Subject == "proxy.control.held" && publication.Header("KV-Operation") != "DEL"}
	})
	defer control.Release()
	held := &natsgo.Msg{Subject: "proxy.control.held", Header: natsgo.Header{"X-Bin": {"\x00\xff"}}, Data: []byte("KV-Operation: DEL\r\n\x00")}
	if err := client.PublishMsg(held); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the selected complete publication", control.Held())
	if err := client.PublishMsg(&natsgo.Msg{Subject: "proxy.control.held", Header: natsgo.Header{"KV-Operation": {"DEL"}}}); err != nil {
		t.Fatal(err)
	}
	if err := client.Publish("proxy.control.other", []byte("later")); err != nil {
		t.Fatal(err)
	}
	if err := client.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the actual delete header passing the hold", received); got.Header.Get("KV-Operation") != "DEL" {
		t.Fatalf("first publication = %v, want the delete", got)
	}
	if got := testwait.Receive(t, "the other key passing the hold", received); got.Subject != "proxy.control.other" {
		t.Fatalf("second publication = %v, want the other key", got)
	}
	control.Release()
	if got := testwait.Receive(t, "the released binary publication", received); got.Subject != held.Subject ||
		!bytes.Equal(got.Data, held.Data) || got.Header.Get("X-Bin") != "\x00\xff" {
		t.Fatalf("released publication = %v, want %v", got, held)
	}
}

func TestPublicationControlsObtainRealStreamRejectionWithoutMutation(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	received := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.reject.>", received); err != nil {
		t.Fatal(err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	js, err := direct.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "PROXY_CONTROL", Subjects: []string{"proxy.reject.>"}, Storage: natsgo.MemoryStorage, AllowRollup: true}); err != nil {
		t.Fatal(err)
	}
	proxy := StartProxy(t, uri)
	client := Connect(t, proxy.URL())
	t.Cleanup(client.Close)
	proxiedJS, err := client.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	control := proxy.ControlPublications("proxy.reject.", func(Publication) PublicationControl {
		return PublicationControl{ExpectedStream: "NOT_PROXY_CONTROL"}
	})
	for _, headers := range []natsgo.Header{
		nil,
		{natsgo.ExpectedStreamHdr: {"PROXY_CONTROL"}, "KV-Operation": {"PURGE"}, natsgo.MsgRollup: {natsgo.MsgRollupSubject}, natsgo.ExpectedLastSubjSeqHdr: {"0"}, "X-Bin": {"\x00\xff"}},
	} {
		msg := &natsgo.Msg{Subject: "proxy.reject.DATA", Header: headers, Data: []byte("binary\x00\r\npayload")}
		_, err := proxiedJS.PublishMsg(msg, natsgo.Context(Context(t)))
		if !errors.Is(err, &natsgo.APIError{ErrorCode: 10060}) {
			t.Fatalf("actual server rejection = %v, want stream precondition error 10060", err)
		}
		state, err := js.StreamInfo("PROXY_CONTROL")
		if err != nil || state.State.Msgs != 0 || state.State.LastSeq != 0 {
			t.Fatalf("rejected publication changed the real stream: %v, %v", state, err)
		}
		got := testwait.Receive(t, "the actual rejected publication on its original subject", received)
		if got.Subject != msg.Subject || got.Reply == "" || !bytes.Equal(got.Data, msg.Data) || got.Header.Get(natsgo.ExpectedStreamHdr) != "NOT_PROXY_CONTROL" {
			t.Fatalf("the proxy changed the rejected request's subject, reply, payload or precondition: %v", got)
		}
		for name, values := range headers {
			if name != natsgo.ExpectedStreamHdr && !slices.Equal(got.Header.Values(name), values) {
				t.Fatalf("the proxy changed header %q: %q, want %q", name, got.Header.Values(name), values)
			}
		}
	}
	control.Release()
	if _, err := proxiedJS.Publish("proxy.reject.DATA", []byte("released"), natsgo.Context(Context(t))); err != nil {
		t.Fatal(err)
	}
	if got, err := js.GetLastMsg("PROXY_CONTROL", "proxy.reject.DATA"); err != nil || string(got.Data) != "released" {
		t.Fatalf("released publication = %v, %v", got, err)
	}
}

func TestPublicationControlsDiscardHeldWorkAcrossReconnectAndShutdown(t *testing.T) {
	t.Parallel()
	uri := URL(t)
	proxy := StartProxy(t, uri)
	client, down, up := proxiedClient(t, proxy)
	direct := Connect(t, uri)
	t.Cleanup(direct.Close)
	received := make(chan *natsgo.Msg, 4)
	if _, err := direct.ChanSubscribe("proxy.discard", received); err != nil {
		t.Fatal(err)
	}
	if err := direct.FlushWithContext(Context(t)); err != nil {
		t.Fatal(err)
	}
	hold := func() *Withheld {
		t.Helper()
		control := proxy.ControlPublications("proxy.discard", func(Publication) PublicationControl {
			return PublicationControl{Hold: true}
		})
		if err := client.Publish("proxy.discard", []byte("held")); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the held publication before disconnect", control.Held())
		return control
	}
	first := hold()
	proxy.Cut()
	testwait.Receive(t, "the held connection to disconnect", down)
	proxy.Restore()
	testwait.Receive(t, "the client to reconnect through the proxy", up)
	first.Release()
	second := hold()
	proxy.Close()
	second.Release()
	if err := direct.Publish("proxy.discard", []byte("marker")); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the marker after shutdown", received); string(got.Data) != "marker" {
		t.Fatalf("shutdown forwarded held socket work: %q", got.Data)
	}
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
