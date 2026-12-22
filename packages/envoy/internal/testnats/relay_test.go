//go:build unix

package testnats

import (
	"net"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// clientStream is a client's stream to the server with the operations the relay must see in it:
// its CONNECT, two PINGs, and payloads that hold a whole PUB line, a PING line and a CRLF, which
// are bytes of a message and none of those operations. It ends at the end of an operation.
const clientStream = "CONNECT {\"verbose\":false,\"headers\":true}\r\nPING\r\n" +
	"SUB _INBOX.reply 1\r\n" +
	"PUB $JS.API.INFO _INBOX.reply.1 0\r\n\r\n" +
	"PUB notes.one 21\r\nPUB notes.two 2\r\nab\r\n\r\n" +
	"HPUB notes.headed _INBOX.reply.2 22 27\r\nNATS/1.0\r\nKey: one\r\n\r\nhello\r\n" +
	"hpub notes.lower 12 12\r\nNATS/1.0\r\n\r\n\r\n" +
	"pub notes.ping 6\r\nPING\r\n\r\n" +
	"ping\r\nUNSUB 1\r\nPONG\r\n"

// The relay's record of a client's stream finds its CONNECT and its PINGs, and where each operation
// ends, however the stream is cut: a hold stops a client only between two operations, and the
// relay's own PING goes in there, so a boundary inside a payload would put the PING inside a
// message, and a PING counted from a payload would leave the relay waiting for a PONG the server
// never sends.
func TestTheRelaysRecordOfAClientsStreamFindsItsOperationsWhereverTheStreamIsCut(t *testing.T) {
	t.Parallel()
	for _, cut := range []int{1, 2, 3, 7, 64, len(clientStream)} {
		var stream protocolStream
		for start := 0; start < len(clientStream); start += cut {
			stream.wrote([]byte(clientStream[start:min(start+cut, len(clientStream))]))
		}
		if stream.broken != nil || !stream.connected || stream.pings != 2 || !stream.atBoundary() {
			t.Errorf("pieces of %d bytes: broken %v, connected %v, pings %d, at a boundary %v; want nil, true, 2, true",
				cut, stream.broken, stream.connected, stream.pings, stream.atBoundary())
		}
	}
	// A message is whole at the LF after its payload, so neither the payload's last byte nor the CR
	// after it ends the operation; toBoundary says how far the next bytes take it.
	var stream protocolStream
	stream.wrote([]byte("PUB notes.cut 10\r\n01234"))
	for _, step := range []struct {
		piece      string
		toBoundary int
		at         bool
	}{{"56789", 5, false}, {"\r", 1, false}, {"\nPING\r\n", 1, true}} {
		if got := stream.toBoundary([]byte(step.piece)); got != step.toBoundary {
			t.Errorf("toBoundary(%q) = %d, want %d", step.piece, got, step.toBoundary)
		}
		stream.wrote([]byte(step.piece[:stream.toBoundary([]byte(step.piece))]))
		if stream.atBoundary() != step.at {
			t.Errorf("after %q at a boundary %v, want %v", step.piece, stream.atBoundary(), step.at)
		}
	}
	// From a boundary, the next operation runs to the end of its payload.
	if got := stream.toBoundary([]byte("PUB notes.next 3\r\nabc\r\nPING\r\n")); got != len("PUB notes.next 3\r\nabc\r\n") {
		t.Errorf("toBoundary from a boundary = %d, want the PUB and its payload, %d", got, len("PUB notes.next 3\r\nabc\r\n"))
	}
}

// What the server sends the client reaches it whole but for the PONGs the relay drops, each one
// asked about in order however the stream is cut, and a PONG in a message's payload is the
// message's, not a PONG.
func TestTheRelayDropsOnlyThePongsItIsToldToWhereverTheServersStreamIsCut(t *testing.T) {
	t.Parallel()
	const info = "INFO {\"server_id\":\"a\",\"headers\":true}\r\n"
	const served = info +
		"PONG\r\n" +
		"MSG notes.one 1 _INBOX.reply 6\r\nPONG\r\n\r\n" +
		"HMSG notes.two 2 12 18\r\nNATS/1.0\r\n\r\nPONG\r\n\r\n" +
		"PONG\r\n" +
		"PING\r\n+OK\r\n-ERR 'Permissions Violation'\r\n" +
		"pong\r\n"
	// The second and the third of the three PONGs are the relay's.
	const want = info +
		"PONG\r\n" +
		"MSG notes.one 1 _INBOX.reply 6\r\nPONG\r\n\r\n" +
		"HMSG notes.two 2 12 18\r\nNATS/1.0\r\n\r\nPONG\r\n\r\n" +
		"PING\r\n+OK\r\n-ERR 'Permissions Violation'\r\n"
	for _, cut := range []int{1, 2, 3, 7, 64, len(served)} {
		stream := protocolStream{fromServer: true}
		pongs := 0
		var got strings.Builder
		for start := 0; start < len(served); start += cut {
			got.Write(stream.filter([]byte(served[start:min(start+cut, len(served))]), func() bool {
				pongs++
				return pongs > 1
			}))
		}
		if got.String() != want || pongs != 3 || stream.broken != nil {
			t.Errorf("pieces of %d bytes passed on %q with %d PONGs asked about (broken %v), want %q and 3", cut, got.String(), pongs, stream.broken, want)
		}
	}
}

// A stream that stops reading as NATS protocol says so, and nothing after it is read as
// operations: a client's stays off every boundary, so a hold fails on it rather than put a PING
// inside it, and the server's is passed on as it comes.
func TestTheRelayRefusesAStreamItCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream, says string
		fromServer         bool
	}{
		{"a PUB with no size", "PUB notes.one\r\n", "a PUB line has 1 arguments", false},
		{"a PUB with a CR before its size", "PUB notes.one\r3\r\nabc\r\n", "a PUB line has 1 arguments", false},
		{"a PUB with too many arguments", "PUB a b c 3\r\nabc\r\n", "a PUB line has 4 arguments", false},
		{"an HPUB with one size", "HPUB notes.one 3\r\nabc\r\n", "an HPUB line has 2 arguments", false},
		{"a size that is not a number", "PUB notes.one three\r\nabc\r\n", "is not a count of bytes", false},
		{"a negative size", "PUB notes.one -1\r\n", "is not a count of bytes", false},
		{"an endless control line", "PUB " + strings.Repeat("a", maxControlLine), "runs past", false},
		{"a MSG with no sid", "MSG notes.one 3\r\nabc\r\n", "a MSG line has 2 arguments", true},
		{"an HMSG with one size", "HMSG notes.one 1 3\r\nabc\r\n", "an HMSG line has 3 arguments", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream := protocolStream{fromServer: row.fromServer}
			if row.fromServer {
				passed := stream.filter([]byte(row.stream), func() bool { return true })
				after := stream.filter([]byte("PONG\r\n"), func() bool { return true })
				if string(passed) != row.stream || string(after) != "PONG\r\n" {
					t.Errorf("passed on %q then %q, want everything as it came", passed, after)
				}
			} else {
				stream.wrote([]byte(row.stream))
				stream.wrote([]byte("PING\r\n"))
				if stream.atBoundary() || stream.pings != 0 {
					t.Errorf("at a boundary %v with %d PINGs after the refusal, want neither", stream.atBoundary(), stream.pings)
				}
			}
			if stream.broken == nil || !strings.Contains(stream.broken.Error(), row.says) {
				t.Fatalf("broken is %v, want an error saying %q", stream.broken, row.says)
			}
		})
	}
}

// A hold whose wait for a connection part-way through an operation gives up fails its test and
// leaves no hold in force. The give-up fails t inside hold (await, which ends the goroutine as
// t.Fatalf does), so hold never hands its caller the func that releases it; a hold left in force
// would stop every client of the server at the end of its next operation until the relay closed,
// the connects of the failed test's own cleanups among them. The row builds a client port's relay
// whose one connection is part-way through a PUB, and runs hold on a goroutine of its own, under a
// recorder whose Fatalf ends that goroutine (fatalRecorder) and an end that has already come (the
// zero moment). It requires hold to have failed at its wait's end without returning, and then the
// relay to hold nothing: no hold in force, the rest of the PUB and the PING after it let through
// whole by enter, not cut at the end of the PUB, and a write at the end of an operation let
// through at once.
//
// The negative control is a hold that releases itself only once it returns: the relay is left
// with one hold in force, and the row fails naming it.
func TestAHoldWhoseWaitGivesUpReleasesItself(t *testing.T) {
	t.Parallel()
	r, j := relayWithConn(addressedConn{}, "CONNECT {\"verbose\":false}\r\nPUB partway 2\r\na")

	failed := &fatalRecorder{TB: t}
	returned := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.hold(failed, waitEnd{bounded: true})
		returned = true
	}()
	receive(t, boundOf(t), "the hold whose wait's end has already come to end", done)
	if want := "gave up waiting for every client's bytes to the server to stop at the end of an operation"; returned || !strings.Contains(failed.message, want) {
		t.Fatalf("control: the hold returned (%t) and failed its test with %q, want no return and a failure saying %q", returned, failed.message, want)
	}

	r.mu.Lock()
	holds := r.holds
	r.mu.Unlock()
	if holds != 0 {
		t.Errorf("the relay has %d hold(s) in force once a hold whose wait gave up failed its test, want none", holds)
	}
	rest := []byte("b\r\nPING\r\n")
	passed := r.enter(j, rest)
	r.leave(j, rest[:passed])
	if passed != len(rest) {
		t.Errorf("enter let %d of the %d bytes that end the PUB and send a PING through, want all of them: a hold in force stops the write at the end of the PUB", passed, len(rest))
	}
	if t.Failed() {
		// A hold in force would keep the write below, at the end of an operation, waiting until the
		// shared wait gives up.
		return
	}
	ping := []byte("PING\r\n")
	testwait.Returns(t, "enter to let a write at the end of an operation through", func() { passed = r.enter(j, ping) })
	r.leave(j, ping[:passed])
	if passed != len(ping) {
		t.Errorf("enter let %d of the %d bytes of a PING through at the end of an operation, want all of them", passed, len(ping))
	}
}

// relayWithConn is a client port's relay with no server behind it, for a row that runs none, and
// its one connection, to upstream, whose client has sent sent.
func relayWithConn(upstream net.Conn, sent string) (*relay, *joined) {
	r := &relay{clientPort: true, joins: map[*joined]struct{}{}}
	r.moved = sync.NewCond(&r.mu)
	j := &joined{upstream: upstream, drop: map[int64]bool{}}
	j.sent.wrote([]byte(sent))
	r.joins[j] = struct{}{}
	return r, j
}

// addressedConn stands in for the relay's connection to the server in a row that runs no server:
// it names a TCP address, the one thing a hold reads of a connection it waits for (joined.port).
type addressedConn struct{ net.Conn }

func (addressedConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4222}
}

func TestPublishRewriteRelayKeepsHeadersReplyAndOtherPayloads(t *testing.T) {
	t.Parallel()
	url := URL(t)
	const subject = "notes.to-rewrite"
	relay := StartPublishRewriteRelayOn(t, url, subject, func(data []byte) ([]byte, error) {
		if string(data) != "original" {
			t.Errorf("rewrite saw %q, want original", data)
		}
		return []byte("a replacement of a different length"), nil
	})
	observer := Connect(t, url)
	messages := make(chan *natsgo.Msg, 3)
	if _, err := observer.ChanSubscribe("notes.>", messages); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	writer := Connect(t, relay.URL())
	for _, header := range []string{"", "kept"} {
		msg := &natsgo.Msg{Subject: subject, Reply: "reply.fixture", Data: []byte("original")}
		if header != "" {
			msg.Header = natsgo.Header{"Fixture": {header}}
		}
		if err := writer.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
		got := testwait.Receive(t, "the rewritten publish", messages)
		if got.Subject != subject || got.Reply != "reply.fixture" || got.Header.Get("Fixture") != header || string(got.Data) != "a replacement of a different length" {
			t.Errorf("rewritten publish = %+v with data %q, want its subject, reply and header %q unchanged and replacement data", got, got.Data, header)
		}
	}
	if err := writer.Publish("notes.untouched", []byte("untouched")); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the untouched publish", messages)
	if got.Subject != "notes.untouched" || string(got.Data) != "untouched" {
		t.Errorf("other publish = %+v with data %q, want notes.untouched and untouched", got, got.Data)
	}
}
