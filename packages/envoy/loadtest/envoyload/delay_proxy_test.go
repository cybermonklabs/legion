package envoyload

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// delayProxyTestServer accepts one connection on a loopback port and hands it to serve.
func delayProxyTestServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		serve(conn)
	}()
	return listener.Addr().String()
}

// A request and its answer through the delay proxy take at least the round trip it adds, half
// of it in each direction, and the bytes of each direction arrive in the order they were sent,
// however the writes split them.
func TestTheDelayProxyAddsItsRoundTripAndKeepsOrder(t *testing.T) {
	t.Parallel()
	const roundTrip = 120 * time.Millisecond
	received := make(chan string, 1)
	target := delayProxyTestServer(t, func(conn net.Conn) {
		lines := bufio.NewScanner(conn)
		var got []string
		for lines.Scan() {
			got = append(got, lines.Text())
			if lines.Text() == "ping" {
				_, _ = io.WriteString(conn, "pong\n")
			}
			if lines.Text() == "end" {
				break
			}
		}
		received <- strings.Join(got, ",")
	})
	proxy, err := StartDelayProxy("127.0.0.1:0", target, roundTrip)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	client, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	started := time.Now()
	if _, err := io.WriteString(client, "ping\n"); err != nil {
		t.Fatal(err)
	}
	answer, err := bufio.NewReader(client).ReadString('\n')
	if err != nil || answer != "pong\n" {
		t.Fatalf("the answer through the proxy is %q, %v", answer, err)
	}
	if took := time.Since(started); took < roundTrip {
		t.Errorf("a request and its answer took %s through the proxy, want at least its round trip %s", took, roundTrip)
	}
	// Many small writes in a row, each a chunk of its own: none overtakes another, and a held one
	// does not hold the reads behind it.
	var want []string
	for i := range 50 {
		line := "line-" + strings.Repeat("x", i%7) + string(rune('a'+i%26))
		want = append(want, line)
		if _, err := io.WriteString(client, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	burst := time.Now()
	if _, err := io.WriteString(client, "end\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if want := strings.Join(slices.Concat([]string{"ping"}, want, []string{"end"}), ","); got != want {
			t.Errorf("the server read %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server read no end")
	}
	if took := time.Since(burst); took > 50*roundTrip {
		t.Errorf("the burst of 51 writes took %s to cross, want each held about half of %s in parallel", took, roundTrip)
	}
}

// A route through the delay proxy runs at the round trip the proxy is set to, as nats-server
// measures it with its route pings. Two servers whose routes cross a proxy set to production's
// lowest link reading, 0.505 ms, read every round trip at least that; and the median of the least
// each of their routes read is at most 0.15 ms above a twin pair's, whose routes cross a proxy
// set to nothing, plus 0.505 ms. The twin carries what the pod's own loopback and the relay cost,
// which under gVisor is above 0.15 ms by itself; a quarter millisecond held on Go's timer, which
// wakes on whole milliseconds, put the median a millisecond or more above it.
func TestARouteThroughTheDelayProxyRunsAtItsSetRoundTrip(t *testing.T) {
	t.Parallel()
	const roundTrip, above = 505 * time.Microsecond, 150 * time.Microsecond
	twin, delayed := delayProxyRouteLeast(t, "twin", 0), delayProxyRouteLeast(t, "delayed", roundTrip)
	twinMedian, delayedMedian := medianDuration(twin), medianDuration(delayed)
	if delayedMedian > twinMedian+roundTrip+above {
		t.Errorf("the routes through the proxy at %s read %v at the least, median %s; want at most %s above the twin's %s (%v) plus %s",
			roundTrip, delayed, delayedMedian, above, twinMedian, twin, roundTrip)
	}
}

// delayProxyRouteLeast starts two in-process servers named for pair, the second routing to the
// first through a route delay proxy of roundTrip, and answers the least round trip each route of
// either server read in its first ten distinct readings, a route pinging every 20 ms. A reading
// below roundTrip fails t.
func delayProxyRouteLeast(t *testing.T, pair string, roundTrip time.Duration) []time.Duration {
	t.Helper()
	const readings = 10
	start := func(name string, routes []*url.URL) *natsserver.Server {
		t.Helper()
		srv, err := natsserver.NewServer(&natsserver.Options{ServerName: name, Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true,
			Cluster: natsserver.ClusterOpts{Name: pair, Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoAdvertise: true, PingInterval: 20 * time.Millisecond},
			Routes:  routes})
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(srv.Shutdown)
		if !srv.ReadyForConnections(10 * time.Second) {
			t.Fatalf("server %s did not start", name)
		}
		return srv
	}
	b := start(pair+"-b", nil)
	proxy, err := startRouteDelayProxy("127.0.0.1:0", b.ClusterAddr().String(), roundTrip)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	a := start(pair+"-a", []*url.URL{{Scheme: "nats", Host: proxy.Addr()}})

	type route struct {
		server string
		rid    uint64
	}
	last, read, least := map[route]string{}, map[route]int{}, map[route]time.Duration{}
	testwait.Eventually(t, fmt.Sprintf("each route of %s to read %d round trips", pair, readings), func() bool {
		enough := true
		for _, srv := range []*natsserver.Server{a, b} {
			routez, err := srv.Routez(&natsserver.RoutezOptions{})
			if err != nil || len(routez.Routes) == 0 {
				return false
			}
			for _, r := range routez.Routes {
				key := route{srv.Name(), r.Rid}
				if rtt, err := time.ParseDuration(r.RTT); err == nil && rtt > 0 && r.RTT != last[key] && read[key] < readings {
					last[key], read[key] = r.RTT, read[key]+1
					if rtt < roundTrip {
						t.Errorf("%s's route %d read a round trip of %s, below the proxy's %s", key.server, key.rid, rtt, roundTrip)
					}
					if l, ok := least[key]; !ok || rtt < l {
						least[key] = rtt
					}
				}
				enough = enough && read[key] >= readings
			}
		}
		return enough
	})
	return slices.Collect(maps.Values(least))
}

// medianDuration is the median of ds, the lower middle one of an even count.
func medianDuration(ds []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(ds))
	return sorted[(len(sorted)-1)/2]
}

// Once it records, the delay proxy keeps each publish fan-out sends through it, PUB or HPUB, with
// its subject and the time it read it, and the time it read the server's message to the publish's
// reply subject where one came, with that message's header status where it has one, as a direct
// get of a missing key answers 404; and of a message delete, PUB or HPUB, the sequence its body
// names; however the protocol's lines, headers and payloads split across reads; a publish with no
// reply keeps no reply time, and nothing before Record is kept. Take hands the requests over and
// the proxy goes on recording; it holds back a request still awaiting its answer, and every later
// one, until the answer comes or the wait passes, unless asked for all.
func TestTheDelayProxyRecordsEachRequestAndItsReply(t *testing.T) {
	t.Parallel()
	answered := make(chan struct{})
	target := delayProxyTestServer(t, func(conn net.Conn) {
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES "):
				_, _ = lines.ReadString('\n')
				_, _ = io.WriteString(conn, "MSG _INBOX.fan.1 9 2\r\n{}\r\n")
			case strings.HasPrefix(line, "HPUB $JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES "):
				_, _ = lines.ReadString('\n')
				_, _ = lines.ReadString('\n')
				_, _ = lines.ReadString('\n')
				// A reply split across two writes, its control line too.
				_, _ = io.WriteString(conn, "MSG _INBOX.fan")
				time.Sleep(10 * time.Millisecond)
				_, _ = io.WriteString(conn, ".2 9 8\r\n{\"ok\":1}\r\n")
			case strings.HasPrefix(line, "PUB $JS.API.DIRECT.GET.KV_envoy_fanout_liveness.$KV.envoy_fanout_liveness.0 "):
				_, _ = lines.ReadString('\n')
				// A missing key's answer, its header split mid-status.
				_, _ = io.WriteString(conn, "HMSG _INBOX.fan.3 9 34 34\r\nNATS/1.0 4")
				time.Sleep(10 * time.Millisecond)
				_, _ = io.WriteString(conn, "04 Message Not Found\r\n\r\n\r\n")
			case strings.HasPrefix(line, "PUB done"):
				_, _ = lines.ReadString('\n')
				close(answered)
				return
			case strings.HasPrefix(line, "PUB "):
				_, _ = lines.ReadString('\n')
			}
		}
	})
	proxy, err := StartDelayProxy("127.0.0.1:0", target, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	client, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	replies := bufio.NewReader(client)
	write := func(parts ...string) {
		t.Helper()
		for _, part := range parts {
			if _, err := io.WriteString(client, part); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	write("CONNECT {\"verbose\":false}\r\nPUB before.record 2\r\nab\r\n")
	time.Sleep(100 * time.Millisecond)
	proxy.Record()
	start := time.Now()
	write("PUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.fan.1 0\r\n\r\n")
	if line, err := replies.ReadString('\n'); err != nil || line != "MSG _INBOX.fan.1 9 2\r\n" {
		t.Fatalf("the first answer is %q, %v", line, err)
	}
	_, _ = replies.ReadString('\n')
	// A publish whose payload holds the text of a publish, split mid-line: one request.
	write("PUB notifications.mailbox.s1 _INB", "OX.none.9 10\r\nPUB x 1\r\n", "x\r\n")
	write("HPUB $JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES _INBOX.fan.2 12 21\r\nNATS/1.0\r\n\r\n", "{\"seq\":7}\r\n")
	if line, err := replies.ReadString('\n'); err != nil || line != "MSG _INBOX.fan.2 9 8\r\n" {
		t.Fatalf("the second answer is %q, %v", line, err)
	}
	_, _ = replies.ReadString('\n')
	deleteBody := `{"seq":42,"no_erase":true}`
	write(fmt.Sprintf("PUB $JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES %d\r\n%s", len(deleteBody), deleteBody[:9]), deleteBody[9:]+"\r\n")
	write("PUB $JS.API.DIRECT.GET.KV_envoy_fanout_liveness.$KV.envoy_fanout_liveness.0 _INBOX.fan.3 0\r\n\r\n")
	if line, err := replies.ReadString('\n'); err != nil || line != "HMSG _INBOX.fan.3 9 34 34\r\n" {
		t.Fatalf("the third answer is %q, %v", line, err)
	}
	for range 3 {
		_, _ = replies.ReadString('\n')
	}
	write("PUB $JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.unanswered _INBOX.fan.4 0\r\n\r\n")
	time.Sleep(50 * time.Millisecond)
	held := proxy.Take(false)
	write("PUB done 0\r\n\r\n")
	<-answered
	time.Sleep(50 * time.Millisecond)
	rest := proxy.Take(true)
	subjectsOf := func(requests []ProxyRequest) []string {
		var subjects []string
		for _, r := range requests {
			subjects = append(subjects, r.Subject)
		}
		return subjects
	}
	if got, want := subjectsOf(held), []string{"$JS.API.STREAM.INFO.ENVOY_MAILBOXES"}; !slices.Equal(got, want) {
		t.Errorf("a Take while notifications.mailbox.s1 awaits its answer handed over %v, want what precedes it %v", got, want)
	}
	requests := append(held, rest...)
	for _, r := range requests {
		if r.ReadAt.Before(start) {
			t.Errorf("%s was read at %s, before the recording began at %s", r.Subject, r.ReadAt, start)
		}
	}
	deletes := "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES"
	if got, want := subjectsOf(requests), []string{"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "notifications.mailbox.s1", deletes, deletes,
		"$JS.API.DIRECT.GET.KV_envoy_fanout_liveness.$KV.envoy_fanout_liveness.0", "$JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.unanswered", "done"}; !slices.Equal(got, want) {
		t.Fatalf("the proxy recorded %v across its two Takes, want %v", got, want)
	}
	for i, want := range []struct {
		reply  bool
		status string
		seq    uint64
	}{{true, "", 0}, {false, "", 0}, {true, "", 7}, {false, "", 42}, {true, "404", 0}} {
		r := requests[i]
		if (r.ReplyAt != nil) != want.reply || (r.ReplyAt != nil && r.ReplyAt.Before(r.ReadAt)) || r.ReplyStatus != want.status || r.Seq != want.seq {
			t.Errorf("%s: reply at %v after read at %s with status %q, sequence %d; want a reply %t with status %q, sequence %d", r.Subject, r.ReplyAt, r.ReadAt, r.ReplyStatus, r.Seq, want.reply, want.status, want.seq)
		}
	}
	if !requests[0].ReadAt.Before(requests[2].ReadAt) {
		t.Errorf("the requests are not in the order they were read: %+v", requests)
	}
}

// The delay proxy keeps the subjects filter a stream info names and the first multi_last subject a
// direct get of a stream names, whose partition a takeover's state read reads, however the body
// splits across reads and however long its multi_last list runs past what the proxy keeps; a direct
// get of one subject, which names it in its own subject, keeps neither.
func TestTheDelayProxyKeepsAStateReadsFilterAndFirstMultiLastSubject(t *testing.T) {
	t.Parallel()
	answered := make(chan struct{})
	target := delayProxyTestServer(t, func(conn net.Conn) {
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "PUB ") {
				_, _ = lines.ReadString('\n')
			}
			if strings.HasPrefix(line, "PUB done") {
				close(answered)
				return
			}
		}
	})
	proxy, err := StartDelayProxy("127.0.0.1:0", target, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	client, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	write := func(parts ...string) {
		t.Helper()
		for _, part := range parts {
			if _, err := io.WriteString(client, part); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	proxy.Record()
	info := `{"offset":0,"subjects_filter":"$KV.envoy_fanout.context.3.>"}`
	keys := []string{`"$KV.envoy_fanout.checkpoint.3"`}
	for i := range 40 {
		keys = append(keys, fmt.Sprintf(`"$KV.envoy_fanout.context.3.ses_%02d.ctx"`, i))
	}
	multi := `{"multi_last":[` + strings.Join(keys, ",") + `],"up_to_seq":99,"max_bytes":67108864}`
	write("CONNECT {\"verbose\":false}\r\n")
	write(fmt.Sprintf("PUB $JS.API.STREAM.INFO.KV_envoy_fanout _INBOX.fan.1 %d\r\n%s", len(info), info[:20]), info[20:]+"\r\n")
	write(fmt.Sprintf("PUB $JS.API.DIRECT.GET.KV_envoy_fanout _INBOX.fan.2 %d\r\n%s", len(multi), multi[:30]), multi[30:]+"\r\n")
	write(fmt.Sprintf("PUB $JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.3 _INBOX.fan.3 %d\r\n%s\r\n", len(multi), multi))
	write("PUB done 0\r\n\r\n")
	<-answered
	time.Sleep(50 * time.Millisecond)
	requests := proxy.Take(true)
	want := []ProxyRequest{
		{Subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", SubjectsFilter: "$KV.envoy_fanout.context.3.>"},
		{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout", MultiLast: "$KV.envoy_fanout.checkpoint.3"},
		{Subject: "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.3"},
		{Subject: "done"},
	}
	if len(requests) != len(want) {
		t.Fatalf("the proxy recorded %+v, want %d requests", requests, len(want))
	}
	for i, r := range requests {
		if r.Subject != want[i].Subject || r.SubjectsFilter != want[i].SubjectsFilter || r.MultiLast != want[i].MultiLast {
			t.Errorf("request %d is %s with filter %q and multi_last %q, want %s with %q and %q", i, r.Subject, r.SubjectsFilter, r.MultiLast,
				want[i].Subject, want[i].SubjectsFilter, want[i].MultiLast)
		}
	}
}

// The delay proxy names the stream whose answer refused a publish for room, a stream at its byte
// limit ("maximum bytes exceeded") or a server whose store is full ("insufficient resources"), each
// answer as nats-server encodes it, however the server's messages split across reads; a stored
// message's acknowledgement, another store failure, a header's status and an answer longer than the
// proxy keeps name none. Through the proxy, the publish a stream refused keeps its answer's time and
// the stream.
func TestTheDelayProxyNamesTheStreamThatRefusedAPublishForRoom(t *testing.T) {
	t.Parallel()
	answer := func(stream string, apiErr *natsserver.ApiError) string {
		body, err := json.Marshal(natsserver.JSPubAckResponse{Error: apiErr, PubAck: &natsserver.PubAck{Stream: stream}})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	full := answer(native.MailboxStream, natsserver.NewJSStreamStoreFailedError(natsserver.ErrMaxBytes))
	type emitted struct{ subject, status, refused string }
	answers := []struct {
		body string
		want emitted
	}{
		{full, emitted{"_INBOX.r.1", "", native.MailboxStream}},
		{answer(topology.ControlStream, natsserver.NewJSInsufficientResourcesError()), emitted{"_INBOX.r.2", "", topology.ControlStream}},
		{`{"stream":"ENVOY_NOTIFICATIONS","seq":9}`, emitted{"_INBOX.r.3", "", ""}},
		{answer(native.MailboxStream, natsserver.NewJSStreamStoreFailedError(natsserver.ErrMaxMsgs)), emitted{"_INBOX.r.4", "", ""}},
		{strings.TrimSuffix(full, "}") + `,"pad":"` + strings.Repeat("x", natsAnswerBody) + `"}`, emitted{"_INBOX.r.5", "", ""}},
	}
	var wire strings.Builder
	var want []emitted
	for _, a := range answers {
		fmt.Fprintf(&wire, "MSG %s 9 %d\r\n%s\r\n", a.want.subject, len(a.body), a.body)
		want = append(want, a.want)
	}
	wire.WriteString("HMSG _INBOX.r.6 9 34 34\r\nNATS/1.0 404 Message Not Found\r\n\r\n\r\n")
	want = append(want, emitted{"_INBOX.r.6", "404", ""})
	data := wire.String()
	for split := range len(data) + 1 {
		var got []emitted
		s := &natsLines{server: true}
		for _, part := range []string{data[:split], data[split:]} {
			s.read([]byte(part), time.Time{}, func(subject, _ []byte, status string, body proxyBody, _ time.Time) {
				got = append(got, emitted{string(subject), status, body.RefusedForRoom})
			})
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the server's messages split at byte %d read as %+v, want %+v", split, got, want)
		}
	}

	target := delayProxyTestServer(t, func(conn net.Conn) {
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "PUB ") {
				_, _ = lines.ReadString('\n')
				_, _ = fmt.Fprintf(conn, "MSG _INBOX.fan.1 9 %d\r\n%s\r\n", len(full), full)
			}
		}
	})
	proxy, err := StartDelayProxy("127.0.0.1:0", target, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	client, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	proxy.Record()
	if _, err := io.WriteString(client, "CONNECT {\"verbose\":false}\r\nPUB "+native.SessionMailboxPrefix+"ses_full.ctx _INBOX.fan.1 2\r\nab\r\n"); err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewReader(client)
	for range 2 {
		if _, err := replies.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	requests := proxy.Take(true)
	if len(requests) != 1 || requests[0].ReplyAt == nil || requests[0].RefusedForRoom != native.MailboxStream {
		t.Errorf("the proxy recorded %+v, want the copy with its answer, refused for room by %s", requests, native.MailboxStream)
	}
}
