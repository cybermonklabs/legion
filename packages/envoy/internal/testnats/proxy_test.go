//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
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

// The proxy records each JetStream API request a client sends through it, as the client sent it:
// one the server's grant refuses among them, since the proxy reads it before the server judges
// it, and for each stored-message get the seq, next_by_subj and last_by_subj its body names. A
// publish on any other subject is no API request.
func TestTheProxyRecordsEachAPIRequestAClientSendsARefusedOneAndEachGetsFields(t *testing.T) {
	t.Parallel()
	const refused, get = "$JS.API.STREAM.INFO.REFUSED", "$JS.API.STREAM.MSG.GET.GETS"
	seed, user := User(t)
	uri := StartNkeyDenied(t, user, refused)
	admin := Connect(t, uri)
	defer admin.Close()
	CreateStreamOn(t, admin, natsgo.StreamConfig{Name: "GETS", Subjects: []string{"gets.>"}})
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, subject := range []string{"gets.a", "gets.b"} {
		if _, err := js.Publish(subject, []byte(subject)); err != nil {
			t.Fatalf("store a message on %s: %v", subject, err)
		}
	}
	proxy := StartProxy(t, uri)
	client, err := ConnectSeed(t, proxy.URL(), seed)
	if err != nil {
		t.Fatalf("connect through the proxy as the denied user: %v", err)
	}
	defer client.Close()

	if err := client.Publish(refused, nil); err != nil {
		t.Fatalf("publish %s: %v", refused, err)
	}
	testwait.Until(t, "the server's refusal of "+refused, func() (error, bool) {
		last := client.LastError()
		return last, errors.Is(last, natsgo.ErrPermissionViolation) && strings.Contains(last.Error(), refused)
	})
	bodies := []string{`{"seq":1}`, `{"seq":1,"next_by_subj":"gets.b"}`, `{"last_by_subj":"gets.a"}`}
	for _, body := range bodies {
		if _, err := client.Request(get, []byte(body), left(t)); err != nil {
			t.Fatalf("get %s: %v", body, err)
		}
	}
	if err := client.Publish("gets.c", nil); err != nil {
		t.Fatalf("publish gets.c: %v", err)
	}
	// The proxy reads a connection's operations in order, so once it has recorded this last
	// request it has read the publish before it.
	const last = "$JS.API.STREAM.INFO.GETS"
	if _, err := client.Request(last, nil, left(t)); err != nil {
		t.Fatalf("request %s: %v", last, err)
	}
	recorded := testwait.Until(t, "the proxy's record of "+last, func() ([]APIRequest, bool) {
		requests := proxy.Traffic().APIRequests
		return requests, slices.ContainsFunc(requests, func(r APIRequest) bool { return r.Subject == last })
	})

	var asked []APIRequest
	for _, request := range recorded {
		if !strings.HasPrefix(request.Subject, "$JS.API.") {
			t.Errorf("the proxy recorded %s, which is no JetStream API request", request.Subject)
		}
		if request.Subject == refused || request.Subject == get {
			asked = append(asked, request)
		}
	}
	want := []APIRequest{
		{Subject: refused},
		{Subject: get, Get: &StoredMessageGet{Seq: 1}},
		{Subject: get, Get: &StoredMessageGet{Seq: 1, NextBySubject: "gets.b"}},
		{Subject: get, Get: &StoredMessageGet{LastBySubject: "gets.a"}},
	}
	if !slices.EqualFunc(asked, want, func(a, b APIRequest) bool {
		return a.Subject == b.Subject && (a.Get == nil) == (b.Get == nil) && (a.Get == nil || *a.Get == *b.Get)
	}) {
		t.Fatalf("the proxy recorded %s, want %s", describeRequests(asked), describeRequests(want))
	}
}

// describeRequests is requests as a failure prints them, each get with its fields.
func describeRequests(requests []APIRequest) string {
	described := make([]string, len(requests))
	for i, request := range requests {
		described[i] = request.Subject
		if request.Get != nil {
			described[i] += fmt.Sprintf(" %+v", *request.Get)
		}
	}
	return "[" + strings.Join(described, ", ") + "]"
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
