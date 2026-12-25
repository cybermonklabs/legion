package envoyload

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A copy write that a server answers after a set delay is recorded at that delay, in the step whose
// steady window its publish fell in, by the replica whose proxy read it: a session mailbox publish
// answered after 150 ms counts in the first step alone, and one answered after 300 ms in the second
// alone, beside a mailbox publish the server never answers, which counts as unanswered; an API
// request answered later still counts in neither. Control: copy-ack-untimed, a trace that times no
// copy write, fails it.
func TestACopyWriteAnsweredAfterADelayIsTimedAtItInItsStep(t *testing.T) {
	t.Parallel()
	mailbox := native.SessionMailboxPrefix + "ses_ack.ctx_ack"
	target := delayProxyTestServer(t, func(conn net.Conn) {
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) != 4 || fields[0] != "PUB" {
				continue
			}
			payload, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			delay, err := strconv.Atoi(strings.TrimSpace(payload))
			if err != nil || delay < 0 {
				continue
			}
			go func(reply string, delay time.Duration) {
				testwait.Pause(delay)
				_, _ = fmt.Fprintf(conn, "MSG %s 1 2\r\n{}\r\n", reply)
			}(fields[2], time.Duration(delay)*time.Millisecond)
		}
	})
	proxy, err := StartDelayProxy("127.0.0.1:0", target, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	proxy.Record()
	client, err := net.Dial("tcp", proxy.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	answers := make(chan string, 4)
	go func() {
		replies := bufio.NewReader(client)
		for {
			line, err := replies.ReadString('\n')
			if err != nil {
				return
			}
			if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "MSG" {
				answers <- fields[1]
			}
		}
	}()
	publish := func(subject, reply string, delayMS int) {
		t.Helper()
		body := strconv.Itoa(delayMS)
		if _, err := fmt.Fprintf(client, "PUB %s %s %d\r\n%s\r\n", subject, reply, len(body), body); err != nil {
			t.Fatal(err)
		}
	}
	answered := func(reply string) {
		t.Helper()
		if got := testwait.Receive(t, "the answer to "+reply, answers); got != reply {
			t.Fatalf("the answer came to %s, want %s", got, reply)
		}
	}
	if _, err := io.WriteString(client, "CONNECT {\"verbose\":false}\r\n"); err != nil {
		t.Fatal(err)
	}
	trace, err := newRequestTrace(filepath.Join(t.TempDir(), fanoutTraceFile))
	if err != nil {
		t.Fatal(err)
	}
	first := trace.tally(time.Now().UTC())
	publish(mailbox, "_INBOX.ack.1", 150)
	answered("_INBOX.ack.1")
	cut := time.Now().UTC()
	trace.cutTally(first, cut)
	second := trace.tally(cut)
	publish(mailbox, "_INBOX.ack.2", 300)
	publish(mailbox, "_INBOX.ack.never", -1)
	publish("$JS.API.STREAM.INFO.ENVOY_MAILBOXES", "_INBOX.ack.3", 450)
	answered("_INBOX.ack.2")
	answered("_INBOX.ack.3")
	trace.cutTally(second, time.Now().UTC())
	if err := trace.add("fanoutproto-0", proxy.Take(true)); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		name                  string
		tally                 *traceTally
		publishes, unanswered int
		delay                 float64
	}{{"the first step", first, 1, 0, 150}, {"the second step", second, 2, 1, 300}} {
		acks := trace.copyAcks(row.tally)
		replica, ok := acks.ByReplica["fanoutproto-0"]
		if !ok || len(acks.ByReplica) != 1 || !reflect.DeepEqual(replica, acks.CopyAckSummary) {
			t.Errorf("%s's copy acknowledgements by replica are %+v, want fanoutproto-0's alone, the same as in all %+v", row.name, acks.ByReplica, acks.CopyAckSummary)
		}
		if acks.Publishes != row.publishes || acks.Unanswered != row.unanswered {
			t.Errorf("%s times %d copy writes with %d unanswered, want %d with %d", row.name, acks.Publishes, acks.Unanswered, row.publishes, row.unanswered)
		}
		for name, ms := range map[string]*float64{"p50": acks.P50MS, "p99": acks.P99MS, "p99.9": acks.P999MS, "most": acks.MaxMS} {
			if ms == nil || *ms < row.delay || *ms >= row.delay+100 {
				t.Errorf("%s's copy acknowledgement %s is %v ms, want at least the server's delay of %.0f ms and less than 100 ms above it", row.name, name, ms, row.delay)
			}
		}
		if !acks.From.Equal(row.tally.from) || !acks.To.Equal(row.tally.to) {
			t.Errorf("%s's copy acknowledgements cover %s to %s, want its window %s to %s", row.name, acks.From, acks.To, row.tally.from, row.tally.to)
		}
	}
}

// What a delay proxy set to no round trip adds is measured over n requests straight to a server
// and n through a proxy in front of it, each answered by a responder on the server: every request
// is timed both ways by its client, every proxied one by the proxy too, and the proxy's own record
// of each lies inside its client's time through it, so neither of its percentiles is above the
// client's.
func TestTheProxysAddedTimeIsMeasuredStraightAndThroughIt(t *testing.T) {
	t.Parallel()
	srv, err := natsserver.NewServer(&natsserver.Options{ServerName: "proxy-added", Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(srv.Shutdown)
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("the server did not start")
	}
	const n = 200
	added, err := measureProxyAdded(testwait.Context(t), srv.Addr().String(), n)
	if err != nil {
		t.Fatal(err)
	}
	if added.Requests != n || added.Straight.Count != n || added.Through.Count != n || added.Recorded.Count != n {
		t.Fatalf("the measure times %d requests: %d straight, %d through the proxy and %d in its record, want %d each", added.Requests, added.Straight.Count, added.Through.Count, added.Recorded.Count, n)
	}
	if *added.Recorded.P50MS > *added.Through.P50MS || *added.Recorded.P99MS > *added.Through.P99MS {
		t.Errorf("the proxy records p50 %.3f and p99 %.3f ms, above its clients' %.3f and %.3f", *added.Recorded.P50MS, *added.Recorded.P99MS, *added.Through.P50MS, *added.Through.P99MS)
	}
	if added.AddedP50MS == nil || added.AddedP99MS == nil || *added.AddedP50MS != *added.Recorded.P50MS-*added.Straight.P50MS ||
		*added.AddedP99MS != *added.Recorded.P99MS-*added.Straight.P99MS {
		t.Errorf("the proxy adds %v and %v ms, want its record less the straight time at p50 and p99", added.AddedP50MS, added.AddedP99MS)
	}
}
