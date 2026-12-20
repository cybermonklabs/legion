package envoyload

import (
	"bufio"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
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

// Once it records, the delay proxy keeps each publish fan-out sends through it, PUB or HPUB, with
// its subject and the time it read it, and the time it read the server's message to the publish's
// reply subject where one came, with that message's header status where it has one, as a direct
// get of a missing key answers 404; however the protocol's lines, headers and payloads split across
// reads; a publish with no reply keeps no reply time, and nothing before Record is kept. Take hands
// the requests over and the proxy goes on recording; it holds back a request still awaiting its
// answer, and every later one, until the answer comes or the wait passes, unless asked for all.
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
	if got, want := subjectsOf(requests), []string{"$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "notifications.mailbox.s1", "$JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES",
		"$JS.API.DIRECT.GET.KV_envoy_fanout_liveness.$KV.envoy_fanout_liveness.0", "$JS.API.CONSUMER.INFO.ENVOY_MAILBOXES.unanswered", "done"}; !slices.Equal(got, want) {
		t.Fatalf("the proxy recorded %v across its two Takes, want %v", got, want)
	}
	for i, want := range []struct {
		reply  bool
		status string
	}{{true, ""}, {false, ""}, {true, ""}, {true, "404"}} {
		r := requests[i]
		if (r.ReplyAt != nil) != want.reply || (r.ReplyAt != nil && r.ReplyAt.Before(r.ReadAt)) || r.ReplyStatus != want.status {
			t.Errorf("%s: reply at %v after read at %s with status %q, want a reply %t with status %q", r.Subject, r.ReplyAt, r.ReadAt, r.ReplyStatus, want.reply, want.status)
		}
	}
	if !requests[0].ReadAt.Before(requests[2].ReadAt) {
		t.Errorf("the requests are not in the order they were read: %+v", requests)
	}
}
