//go:build natslive

package nativeclient_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math"
	"math/bits"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/publish"
	"github.com/sjawhar/envoy/topology"
)

// The cases of the frame-identity, clock and id checks on the live rig (session_live_test.go): the
// real catch-up service on the three-server catch-up cluster, and the session's clock held until
// the test moves it. Where a case needs a message held or lost on its way, the proxy holds it
// (testnats.Proxy.Withhold for what the session sends, WithholdServerMessage for what the server
// delivers to it); where it needs what the session sent or was sent, the wire tap reads the
// session's own connection (wireTap). A wait for the service's work moves the session's clock to
// each retry the session arms meanwhile (moveRetries), as the service answers a request
// unavailable when one of its own reads fails.

// wireTap is a session's Dialer: it dials as a zero net.Dialer does and keeps every byte each
// connection it made carried, in each direction, so a test reads the bodies the session sent and
// was sent, where the proxy keeps only the subjects a client publishes.
type wireTap struct {
	carried *recorded[carried]
	conns   atomic.Int64
}

func newWireTap() *wireTap { return &wireTap{carried: &recorded[carried]{}} }

// carried is one read or write of a tapped connection: the connection, whether the session sent
// it, and its bytes.
type carried struct {
	conn  int64
	sent  bool
	data  []byte
	run   int
	order uint64
}

func (w *wireTap) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &tappedConn{Conn: conn, id: w.conns.Add(1), carried: w.carried}, nil
}

// on makes the tap the Dialer of a session's config.
func (w *wireTap) on(cfg *nativeclient.SessionConfig) { cfg.Dialer = w }

// tappedConn is one connection the tap dialled.
type tappedConn struct {
	net.Conn
	id      int64
	carried *recorded[carried]
}

func (c *tappedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.carried.add(carried{conn: c.id, data: slices.Clone(b[:n])})
	}
	return n, err
}

func (c *tappedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.carried.add(carried{conn: c.id, sent: true, data: slices.Clone(b[:n])})
	}
	return n, err
}

// wireMessage is one message a connection carried: its subject, its reply subject ("" for none),
// its headers as they crossed ("" for none), and its body, the payload after any headers.
type wireMessage struct {
	subject, reply string
	header         string
	body           []byte
}

// messagesOf is every message the tapped connections carried the way sent says (what the session
// sent when true, what the server delivered to it when false), connection by connection, each in
// the order it crossed.
func messagesOf(all []carried, sent bool) []wireMessage {
	streams := map[int64][]byte{}
	var conns []int64
	for _, c := range all {
		if c.sent != sent {
			continue
		}
		if _, ok := streams[c.conn]; !ok {
			conns = append(conns, c.conn)
		}
		streams[c.conn] = append(streams[c.conn], c.data...)
	}
	var messages []wireMessage
	for _, conn := range conns {
		messages = append(messages, readMessages(streams[conn])...)
	}
	return messages
}

// readMessages reads the messages of stream, one direction of a connection, as NATS frames them: a
// control line, and after a PUB, HPUB, MSG or HMSG line as many bytes as its last field says (an
// HPUB's or HMSG's headers first, as many as its field before the last says) and a CRLF. A message
// not yet carried whole ends the reading.
func readMessages(stream []byte) []wireMessage {
	var messages []wireMessage
	for {
		end := bytes.Index(stream, []byte("\r\n"))
		if end < 0 {
			return messages
		}
		fields := strings.Fields(string(stream[:end]))
		stream = stream[end+2:]
		verb := ""
		if len(fields) > 0 {
			verb = strings.ToUpper(fields[0])
		}
		// A PUB line names its subject, an optional reply and its size, and an HPUB line a header
		// size before the size; a MSG or HMSG line names a subscription id before its reply.
		var least, replyAt int
		switch verb {
		case "PUB":
			least, replyAt = 3, 2
		case "HPUB":
			least, replyAt = 4, 2
		case "MSG":
			least, replyAt = 4, 3
		case "HMSG":
			least, replyAt = 5, 3
		}
		if least == 0 || len(fields) < least {
			continue
		}
		total, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || len(stream) < total+2 {
			return messages
		}
		headers := 0
		if strings.HasPrefix(verb, "H") {
			headers, _ = strconv.Atoi(fields[len(fields)-2])
		}
		m := wireMessage{subject: fields[1], header: string(stream[:headers]), body: stream[headers:total]}
		if len(fields) > least {
			m.reply = fields[replyAt]
		}
		messages = append(messages, m)
		stream = stream[total+2:]
	}
}

// requestsSent is each catch-up request the session has sent on subject so far, decoded, in the
// order it sent them.
func (w *wireTap) requestsSent(t *testing.T, subject string) []listenerwire.CatchupCatchupRequest {
	t.Helper()
	return catchupRequestsIn(t, w.carried.all(), subject)
}

// catchupRequests waits until the session has sent n requests on subject, and returns each it has
// sent, decoded, in the order it sent them.
func (w *wireTap) catchupRequests(t *testing.T, subject string, n int) []listenerwire.CatchupCatchupRequest {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("%d catch-up requests on the session's wire", n), w.carried, func(all []carried) ([]listenerwire.CatchupCatchupRequest, bool) {
		requests := catchupRequestsIn(t, all, subject)
		return requests, len(requests) >= n
	})
}

// catchupRequestsIn is each catch-up request on subject that all, what the tap kept, holds the
// session sending, decoded, in the order it sent them.
func catchupRequestsIn(t *testing.T, all []carried, subject string) []listenerwire.CatchupCatchupRequest {
	t.Helper()
	var requests []listenerwire.CatchupCatchupRequest
	for _, m := range messagesOf(all, true) {
		if m.subject != subject {
			continue
		}
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](m.body)
		if err != nil {
			t.Fatalf("the session sent %q on %s, which is no catch-up request: %v", m.body, subject, err)
		}
		requests = append(requests, request)
	}
	return requests
}

// catchupAnswer waits until the server has delivered to the session, under its reply prefix, the
// answer of catch-up request id, and returns it.
func (w *wireTap) catchupAnswer(t *testing.T, prefix, id string) listenerwire.CatchupCatchupAnswer {
	t.Helper()
	return awaitRecorded(t, "the answer of catch-up request "+id+" on the session's wire", w.carried, func(all []carried) (listenerwire.CatchupCatchupAnswer, bool) {
		for _, m := range messagesOf(all, false) {
			if !strings.HasPrefix(m.subject, prefix+".") || !bytes.Contains(m.body, []byte(id)) {
				continue
			}
			if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](m.body); err == nil && answer.RequestID == id {
				return answer, true
			}
		}
		return listenerwire.CatchupCatchupAnswer{}, false
	})
}

// requestLines is each catch-up request as one line: its request id and its cursor.
func requestLines(requests []listenerwire.CatchupCatchupRequest) []string {
	lines := make([]string, 0, len(requests))
	for _, r := range requests {
		switch {
		case r.MailboxSeq != nil:
			lines = append(lines, fmt.Sprintf("%s from mailbox_seq %d", r.RequestID, *r.MailboxSeq))
		case r.ReadSeq != nil:
			lines = append(lines, fmt.Sprintf("%s from read_seq %d of %s", r.RequestID, *r.ReadSeq, r.MailboxStreamID))
		default:
			lines = append(lines, r.RequestID+" with no cursor")
		}
	}
	return lines
}

// answerLine is a catch-up answer as one line: its request id, and its result or its refusal.
func answerLine(a listenerwire.CatchupCatchupAnswer) string {
	switch {
	case a.Result != nil:
		return fmt.Sprintf("%s: result %+v", a.RequestID, *a.Result)
	case a.Refusal != nil:
		return fmt.Sprintf("%s: refusal %s", a.RequestID, a.Refusal.Code)
	}
	return a.RequestID + ": no result and no refusal"
}

// replaceMailboxes replaces ENVOY_MAILBOXES under the session's live connection, as an operator
// who deletes the stream and makes it again does: the stream starts again from its declaration,
// with fan-out's RePublish and under a new identity, and no stream_replaced marker is stored. It
// returns the new identity.
func (r *liveRig) replaceMailboxes() string {
	r.t.Helper()
	if err := r.operator.DeleteStream(testwait.Context(r.t), native.MailboxStream); err != nil {
		r.t.Fatalf("delete %s: %v", native.MailboxStream, err)
	}
	for _, store := range catchuptest.Stores() {
		if store.Stream != nil && store.Stream.Name == native.MailboxStream {
			catchuptest.Create(r.t, r.cluster, liveRepublish(store))
		}
	}
	return r.writer.MailboxIdentity()
}

// shown is each call the host had, as one line: "gap <kind> <identity>", or "copy <mailbox_seq>
// <event id>".
func shown(calls []hostCall) []string {
	lines := make([]string, 0, len(calls))
	for _, c := range calls {
		switch {
		case c.gap != nil:
			lines = append(lines, fmt.Sprintf("gap %s %s", c.gap.Kind, c.gap.MailboxStreamID))
		case c.copy != nil:
			lines = append(lines, fmt.Sprintf("copy %d %s", c.copy.MailboxSeq, c.copy.Envelope.EventID))
		case c.newer != nil:
			lines = append(lines, fmt.Sprintf("newer format %g copy %d", c.newer.Format, c.newer.MailboxSeq))
		default:
			lines = append(lines, "control")
		}
	}
	return lines
}

// copyLine is the line shown writes for the session's nth copy (liveRig.store) at seq.
func copyLine(seq uint64, n int) string {
	return fmt.Sprintf("copy %d live-event-%d", seq, n)
}

// moveRetries moves the session's clock to the earliest deadline it holds within a second of its
// present, when it holds one, firing it: the wait before a retry. The real service answers a
// request unavailable when one of its own reads fails, as a pull from a reader it has just made
// fails while the server has not yet taken the reader on, and the session asks again a second
// later on its clock, which nothing but the test moves. A move goes no further back than the
// clock's present.
func (r *liveRig) moveRetries() {
	r.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		switch {
		case len(armed) == 0 || armed[0].After(now.Add(time.Second)):
			return time.Time{}, false
		case armed[0].Before(now):
			return now, true
		}
		return armed[0], true
	})
}

// until waits until holds reports true, moving the session's clock to each retry it arms
// meanwhile (moveRetries).
func (r *liveRig) until(what string, holds func() bool) {
	r.t.Helper()
	testwait.Until(r.t, what, func() (struct{}, bool) {
		r.moveRetries()
		return struct{}{}, holds()
	})
}

// awaitView is liveRig.view, moving the session's clock to each retry it arms meanwhile
// (moveRetries).
func (r *liveRig) awaitView(s *nativeclient.Session, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.ContextView, bool) {
		r.moveRetries()
		v, err := s.View(testwait.Context(r.t))
		if err != nil {
			r.t.Fatalf("the session's view: %v", err)
		}
		return v, holds(v)
	})
}

// hostShown waits until the host has had the calls want, as shown writes them, after its first
// skip calls, moving the session's clock to each retry it arms meanwhile (moveRetries), and fails
// t at once when a call comes out of want's order.
func (r *liveRig) hostShown(skip int, want ...string) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the host to be shown %q", want), func() ([]string, bool) {
		r.moveRetries()
		got := shown(r.host.calls.all())
		got = got[min(skip, len(got)):]
		if n := min(len(got), len(want)); !slices.Equal(got[:n], want[:n]) {
			r.t.Fatalf("after its first %d calls the host was shown %q, want %q in that order", skip, got, want)
		}
		return got, len(got) >= len(want)
	})
}

// armedWithin is the one deadline pending on clock from from to to, both included, which what
// names. It fails t when none is pending there, or more than one.
func armedWithin(t *testing.T, clock *clocktest.Fake, what string, from, to time.Time) time.Time {
	t.Helper()
	armed := clock.Armed()
	var found []time.Time
	for _, at := range armed {
		if !at.Before(from) && !at.After(to) {
			found = append(found, at)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: the session's clock holds %d deadlines from %s to %s, want one; it holds %v at %s", what, len(found), from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), armed, clock.Now().Format(time.RFC3339Nano))
	}
	return found[0]
}

// frameOf is the header line of a frame of the copy at seq, which a server message holds whatever
// order its headers come in.
func frameOf(seq uint64) string {
	return "\r\n" + native.HeaderNatsSequence + ": " + native.FormatSequence(seq) + "\r\n"
}

// readsEnded waits until the service's queue holds no request of the context: the service has
// answered every read of it that it took, and stores the context's next request rather than answer
// it unavailable, as it answers one that comes while the context's one place in its queue is taken.
// A test calls it once the service has taken a read.
func (r *liveRig) readsEnded() {
	r.t.Helper()
	queue := topology.CatchupRequestsSubjectPrefix + liveSession + "." + r.ctx
	stream, err := r.operator.Stream(testwait.Context(r.t), topology.CatchupRequestsStream)
	if err != nil {
		r.t.Fatalf("open %s: %v", topology.CatchupRequestsStream, err)
	}
	testwait.Until(r.t, "the service to end the context's reads", func() (uint64, bool) {
		info, err := stream.Info(testwait.Context(r.t), jetstream.WithSubjectFilter(queue))
		if err != nil {
			r.t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
		}
		n := info.State.Subjects[queue]
		return n, n == 0
	})
}

// libs-v-frame-identity case 3 on real NATS: ENVOY_MAILBOXES is replaced under the session's live
// connection once the session has handled the copy after its marker, so its position is 2, and no
// stream_replaced marker is stored; the new stream then stores copy 1, at a reused sequence below
// that position, copy 2, and copy 3, whose Nats-Last-Sequence is the old position. The new
// identity's frame starts a tail read, which the proxy holds until the three are stored, so the
// read after its answer takes them in one; the real answer names the new identity, and the session
// shows the host the stream_replaced gap, then the retention gap its void watermark owes, then the
// new stream's copies 1, 2 and 3 once each, in stored order. Catches: a session that keeps the old
// identity until a marker or a reconnect, which drops the new copies 1 and 2 by the old sequences
// and gives the host copy 3 first.
func TestLibsVFrameIdentityCase3ANewIdentityTakesTheStreamReplacedPathAndKeepsStoredOrder(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	old := r.store(1)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	r.hostShown(0, copyLine(old, 1))
	handled := r.awaitView(s, "the old stream's copy handled", func(v nativeclient.ContextView) bool {
		return v.MailboxSeq == old && !v.Reading
	})
	r.readsEnded()
	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	identityRead := proxy.Withhold(tail, "")

	identity := r.replaceMailboxes()
	reused, middle, later := r.store(11), r.store(12), r.store(13)
	if reused >= handled.MailboxSeq || middle != handled.MailboxSeq || later != middle+1 {
		t.Fatalf("the new stream stored the copies at %d, %d and %d, want a reused sequence below the old position %d, the position, and the copy after it", reused, middle, later, handled.MailboxSeq)
	}
	testwait.Until(t, "the new identity's frame to start a tail read", func() ([]string, bool) {
		calls := shown(r.host.calls.all())
		if len(calls) > 1 {
			t.Fatalf("the host was shown %q before a tail answer named the new identity", calls)
		}
		select {
		case <-identityRead.Held():
			return calls, true
		default:
			return calls, false
		}
	})
	identityRead.Release()
	r.hostShown(1, "gap "+native.GapKindStreamReplaced+" "+identity, "gap "+native.GapKindRetention+" "+identity,
		copyLine(reused, 11), copyLine(middle, 12), copyLine(later, 13))
	if v := r.view(s, "the view under the new identity", func(v nativeclient.ContextView) bool { return v.MailboxStreamID == identity }); v.Held != identity {
		t.Fatalf("the session's view is %+v, want it holding the new identity %s", v, identity)
	}
	if calls := shown(r.host.calls.all()); len(calls) != 6 {
		t.Fatalf("the host was shown %q, want each copy once and the two gaps once each", calls)
	}
	if n := publishedOf(proxy.TakeSubjects(t), tail); n != 2 {
		t.Fatalf("the session sent %d tail requests, want the connect's and the one the new identity's frame started", n)
	}
}

// requiredCatchupHeaders are the headers of a catch-up frame of a session copy that the frame's
// decoder requires, each with the reason it refuses the frame without it: a frame with no
// Envoy-Frame reads as republished, which may not name a request.
var requiredCatchupHeaders = []struct{ name, refusal string }{
	{native.HeaderNatsStream, native.RefusalMissingHeader},
	{native.HeaderNatsSubject, native.RefusalMissingHeader},
	{native.HeaderNatsSequence, native.RefusalMissingHeader},
	{native.HeaderNatsTimeStamp, native.RefusalMissingHeader},
	{native.HeaderNatsLastSequence, native.RefusalMissingHeader},
	{native.HeaderMailboxStreamID, native.RefusalMissingHeader},
	{native.HeaderFrame, native.RefusalForbiddenHeader},
	{native.HeaderFrameRequest, native.RefusalMissingHeader},
	{native.HeaderPublicationDigest, native.RefusalMissingHeader},
	{native.HeaderOriginSubject, native.RefusalMissingHeader},
	{native.HeaderOriginProject, native.RefusalMissingHeader},
	{native.HeaderSourceStreamID, native.RefusalMissingHeader},
	{native.HeaderSourceSeq, native.RefusalMissingHeader},
	{native.HeaderSessionContexts, native.RefusalMissingHeader},
}

// libs-v-frame-identity case 4 on real NATS, a catch-up frame missing a header: while the
// session's catch-up read is in flight (the proxy holds its request back), a publisher of the live
// subjects sends the catch-up frame of copy 1 for that request, chained to its cursor and carrying
// a body no copy holds, once without each header the contract requires, in turn. The real service
// cannot send such a frame, since it builds each one with the contracts' frame builder, so the
// publisher stands in for it. The session drops and counts each frame for its reason and shows the
// host nothing; once the request goes on, the real service's frames bring copies 1 and 2 to the
// host, each once, with its stored body. Catches: a session that accepts a service frame without
// Envoy-Frame or Nats-Last-Sequence, which takes that frame into the read's chain and hands the
// host its forged body as copy 1.
func TestLibsVFrameIdentityCase4ACatchupFrameMissingARequiredHeaderIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2)}
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(read, "")
	tap := newWireTap()
	r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	testwait.Receive(t, "the session's catch-up request held back", held.Held())
	request := tap.catchupRequests(t, read, 1)[0]
	if request.MailboxSeq == nil {
		t.Fatalf("the session's catch-up request is %+v, want its own mailbox from its mailbox_seq", request)
	}
	identity := r.writer.MailboxIdentity()
	forged := serviceFrame(t, r.storedHeader(identity, 1), r.mailbox, seqs[0], identity, request.RequestID, *request.MailboxSeq, r.envelope(100))
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	sender := r.cluster.ConnectCatchup(t, 1, natscred.CatchupAnswerUser)
	send := func(header map[string][]string) {
		t.Helper()
		if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(header), Data: forged.data}); err != nil {
			t.Fatalf("publish a frame: %v", err)
		}
	}
	var want []string
	for _, h := range requiredCatchupHeaders {
		header := maps.Clone(forged.header)
		delete(header, h.name)
		send(header)
		want = append(want, h.refusal)
	}
	// The marker: the whole frame, naming the source stream, which the decoder refuses as an
	// invalid header. The session takes the publisher's messages in the order it sent them, so
	// once the marker is counted every frame before it has been judged.
	marker := maps.Clone(forged.header)
	marker[native.HeaderNatsStream] = []string{"ENVOY_NOTIFICATIONS"}
	send(marker)
	want = append(want, native.RefusalInvalidHeader)
	got := awaitRecorded(t, "the marker frame counted", r.counts, func(all []nativeclient.Count) ([]string, bool) {
		var reasons []string
		for _, c := range all {
			if c.Reason == nativeclient.CountFrameRefused {
				reasons = append(reasons, c.Detail)
			}
		}
		return reasons, slices.Contains(reasons, native.RefusalInvalidHeader)
	})
	if !slices.Equal(got, want) {
		t.Fatalf("the session refused the frames as %q, want %q: one for each missing header, in turn, then the marker", got, want)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %q before the read's request went on", shown(calls))
	}

	held.Release()
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
}

// libs-v-frame-identity case 4 on real NATS, a chain with a missing middle frame: the real service
// answers the session's read of copies 1, 2 and 3, and the proxy holds back each frame of copy 2 on
// its way to the session until the session has counted a break. Frame 3 names 2 as its
// predecessor, which breaks the chain: the session counts the break, hands the host copy 1 and,
// once that is durable, reads again from its durable cursor, mailbox_seq 1, under a new request
// id, whose frames bring copies 2 and 3 once the proxy lets them go; a held frame that comes late
// is a frame of an ended request. Catches: a session that takes frame 3 across the gap, which
// loses copy 2, one that reads again from anywhere but the durable cursor, and one that reads
// again under the broken request's id, which the service's queue answers as a duplicate.
func TestLibsVFrameIdentityCase4AChainWithAMissingMiddleFrameReadsAgainFromTheDurableCursor(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2), r.store(3)}
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	live, _, _ := r.subjects()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	middle := proxy.WithholdServerMessage(live, frameOf(seqs[1]))
	tap := newWireTap()
	r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	var broken nativeclient.Count
	r.until("the session to count a chain break", func() bool {
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountChainBreak {
				broken = c
				return true
			}
		}
		return false
	})
	middle.Release()
	brokenAt := func(requests []listenerwire.CatchupCatchupRequest) int {
		t.Helper()
		i := slices.IndexFunc(requests, func(q listenerwire.CatchupCatchupRequest) bool { return q.RequestID == broken.Detail })
		if i < 0 {
			t.Fatalf("the session counted the break of %q, which none of its requests %q names", broken.Detail, requestLines(requests))
		}
		return i
	}
	var retry listenerwire.CatchupCatchupRequest
	r.until("the session to read again after the break of "+broken.Detail, func() bool {
		requests := tap.requestsSent(t, read)
		i := brokenAt(requests)
		if i == len(requests)-1 {
			return false
		}
		retry = requests[i+1]
		return true
	})
	if retry.RequestID == broken.Detail {
		t.Fatalf("the session read again after the break of %q under that request's id, want a new request id", broken.Detail)
	}

	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2), copyLine(seqs[2], 3))
	requests := tap.requestsSent(t, read)
	i := brokenAt(requests)
	sent := map[string]bool{}
	for _, q := range requests[:i+1] {
		sent[q.RequestID] = true
	}
	for _, q := range requests[i+1:] {
		if q.MailboxSeq == nil || *q.MailboxSeq != seqs[0] || sent[q.RequestID] {
			t.Fatalf("after the break of %q the session sent %q, want each from the durable cursor, mailbox_seq %d, under a request id of its own", broken.Detail, requestLines(requests[i+1:]), seqs[0])
		}
		sent[q.RequestID] = true
	}
}

// libs-v-frame-identity case 4 on real NATS, a missing last frame: the real service answers the
// session's read of copies 1, 2 and 3, naming 3 as its last frame, and the proxy holds back each
// frame of copy 3 on its way to the session until the session reads again. The answer comes with
// the chain at 2: the session hands the host copies 1 and 2 and, once they are durable, reads
// again from its durable cursor, mailbox_seq 2, whose frame brings copy 3 once the proxy lets it
// go; no chain broke. Catches: a session that ends the read at the answer, which loses copy 3 until
// the next read, and one that reads again from anywhere but the durable cursor.
func TestLibsVFrameIdentityCase4AMissingLastFrameReadsAgainFromTheDurableCursor(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2), r.store(3)}
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	live, _, _ := r.subjects()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	last := proxy.WithholdServerMessage(live, frameOf(seqs[2]))
	tap := newWireTap()
	r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.until("the session to read again from mailbox_seq 2", func() bool {
		return slices.ContainsFunc(tap.requestsSent(t, read), func(q listenerwire.CatchupCatchupRequest) bool {
			return q.MailboxSeq != nil && *q.MailboxSeq == seqs[1]
		})
	})
	if calls := shown(r.host.calls.all()); !slices.Equal(calls, []string{copyLine(seqs[0], 1), copyLine(seqs[1], 2)}) {
		t.Fatalf("the session read again from mailbox_seq %d with the host shown %q, want copies 1 and 2 handled first", seqs[1], calls)
	}
	last.Release()

	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2), copyLine(seqs[2], 3))
	for _, q := range tap.requestsSent(t, read) {
		if q.MailboxSeq == nil || (*q.MailboxSeq != r.marker && *q.MailboxSeq != seqs[1]) {
			t.Fatalf("the session sent %q, want reads from the start cursor and then from the durable cursor, mailbox_seq %d", requestLines(tap.requestsSent(t, read)), seqs[1])
		}
	}
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountChainBreak {
			t.Fatalf("the session counted a chain break %+v, where only the last frame was lost", c)
		}
	}
}

// libs-v-clocks-go, the heartbeat on controlled clocks: the session's clock stands half a period
// ahead of the wall clock, moved on before the start, so no moment a wall-clock read gives is one
// the session's clock gives, and a deadline taken from one lands half a period off. The heartbeat
// is armed one Periods.Heartbeat after the subscription on the session's clock. A copy is stored
// and its republish lost on the way (the proxy holds every republish for good). Moved to a second
// short of the heartbeat, the clock fires nothing and no tail check goes out; moved to it, the
// clock fires it: one tail check goes to the real service, whose answer names the copy above the
// cursor, the read brings the copy to the host, and the next heartbeat is armed one period on.
// Catches: a heartbeat armed or fired from a wall-clock read, or armed on the wall clock, which no
// move of the session's clock fires, and a heartbeat that does not repair a lost last republish.
func TestLibsVClocksTheHeartbeatGoesOutOnlyWhenTheHeldClockReachesIt(t *testing.T) {
	t.Parallel()
	const beat = 20 * time.Minute
	r := newLiveRig(t, true)
	r.position()
	r.clock.Advance(beat / 2)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	live, _, _ := r.subjects()
	lost := proxy.WithholdServerMessage(live, "\r\n"+native.HeaderNatsTTL+": ")
	before := r.clock.Now()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Periods.Heartbeat = beat
	})
	r.awaitView(s, "the connect's tail answer and read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	beatAt := armedWithin(t, r.clock, "the heartbeat one period after the subscription", before.Add(beat), r.clock.Now().Add(beat))
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)
	testwait.Receive(t, "the copy's republish lost on its way to the session", lost.Held())
	r.readsEnded()

	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	r.clock.Set(beatAt.Add(-time.Second))
	if !slices.Contains(r.clock.Armed(), beatAt) {
		t.Fatalf("the heartbeat at %s fired a second short of it", beatAt)
	}
	if n := publishedOf(proxy.TakeSubjects(t), tail); n != 1 {
		t.Fatalf("the session sent %d tail requests before its heartbeat, want the connect's", n)
	}
	r.advanceTo(beatAt)
	r.hostShown(0, copyLine(seq, 1))
	if n := publishedOf(proxy.TakeSubjects(t), tail); n != 1 {
		t.Fatalf("the heartbeat sent %d tail requests, want one", n)
	}
	armedWithin(t, r.clock, "the next heartbeat one period after the first", beatAt.Add(beat), r.clock.Now().Add(beat))
}

// libs-v-clocks-go, the presence on controlled clocks: the session writes its presence as it
// connects and arms the next write one PresencePeriod on, on its clock. Moved to a second short of
// it, the clock fires nothing and the bucket holds the first write; moved to it, the clock fires
// it, the session writes its presence again, and arms the next write one period on. Catches: a
// presence period on the wall clock, which no move of the session's clock fires, and one that
// writes before its period or never again.
func TestLibsVClocksThePresenceIsWrittenAgainOnlyWhenTheHeldClockReachesItsPeriod(t *testing.T) {
	t.Parallel()
	const period = 25 * time.Minute
	r := newLiveRig(t, true)
	r.position()
	before := r.clock.Now()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.PresencePeriod = period
	})
	key, err := native.PresenceKey(liveSession, liveInstance)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := r.operator.KeyValue(testwait.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	presence := func(what string, holds func(jetstream.KeyValueEntry) bool) jetstream.KeyValueEntry {
		t.Helper()
		return testwait.Until(t, what, func() (jetstream.KeyValueEntry, bool) {
			entry, err := kv.Get(testwait.Context(t), key)
			return entry, err == nil && holds(entry)
		})
	}
	first := presence("the presence the session writes as it connects", func(jetstream.KeyValueEntry) bool { return true })
	awaitPresenceWritten(t, s)
	r.awaitView(s, "the session's start", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	due := armedWithin(t, r.clock, "the next presence write one period after the start", before.Add(period), r.clock.Now().Add(period))

	r.clock.Set(due.Add(-time.Second))
	if !slices.Contains(r.clock.Armed(), due) {
		t.Fatalf("the presence write at %s fired a second short of it", due)
	}
	if entry, err := kv.Get(testwait.Context(t), key); err != nil || entry.Revision() != first.Revision() {
		t.Fatalf("the presence key reads %v (%v) a second short of the period, want the first write at revision %d", entry, err, first.Revision())
	}
	r.clock.Set(due)
	presence("the presence written again at its period", func(e jetstream.KeyValueEntry) bool { return e.Revision() > first.Revision() })
	armedWithin(t, r.clock, "the presence write after it one period on", due.Add(period), r.clock.Now().Add(period))
}

// libs-v-clocks-go, the catch-up read on controlled clocks: the real service answers the session's
// first read, and every message it sends for that request, its frames and its answer, is lost on
// the way back (the proxy holds each). The session's clock stands half of R (Periods.CatchupAnswer)
// ahead of the wall clock, moved on before the start, so a deadline taken from a wall-clock read
// lands half of R off. The read's answer wait R is armed on the session's clock as the request
// goes. Once the service has ended that read (readsEnded), the clock moves: to a second short of R,
// it fires nothing and no second request goes; to R, it fires: the attempt is lost, and the next
// goes under a new request id from the same durable cursor. With that request held back on its
// way, libs-v-protocol-go's "an answer that names an ended attempt's request id and arrives after a
// new attempt": the proxy lets the ended attempt's frames and answer go on, and they change nothing,
// as "the late answer of the ended attempt changes nothing" says. Each frame is counted as one of an
// ended request, the answer as one on a reply token the new attempt's send ended, the host is shown
// nothing, the position stays and no third request goes. Once the new request goes on, the real
// service answers it, and the host gets each copy once, in order. Catches: an answer wait armed from
// a wall-clock read or on the wall clock, which no move of the session's clock ends on time, a read
// asked again before R, a retry under the lost attempt's request id, and a session that accepts the
// ended attempt's late answer as the pending attempt's, which ends the new attempt with the old
// one's result.
func TestLibsVClocksALostCatchupReadIsAskedAgainOnlyOnceTheHeldClockReachesR(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2)}
	r.clock.Advance(sessionPeriods.CatchupAnswer / 2)
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(read, "")
	tap := newWireTap()
	before := r.clock.Now()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	testwait.Receive(t, "the first read's request held back", held.Held())
	first := tap.catchupRequests(t, read, 1)[0]
	r.view(s, "the first read in flight", func(v nativeclient.ContextView) bool { return v.Reading })
	lostAt := armedWithin(t, r.clock, "the first read's answer wait", before.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
	lost := proxy.WithholdServerMessage("", first.RequestID)
	held.Release()
	testwait.Receive(t, "the first read's frames held back", lost.Held())
	r.readsEnded()

	r.clock.Set(lostAt.Add(-time.Second))
	if !slices.Contains(r.clock.Armed(), lostAt) {
		t.Fatalf("the answer wait at %s ended a second short of it", lostAt)
	}
	if n := len(tap.requestsSent(t, read)); n != 1 {
		t.Fatalf("the session sent %d catch-up requests before the answer wait ended, want one", n)
	}
	again := proxy.Withhold(read, "")
	r.clock.Set(lostAt)
	testwait.Receive(t, "the second read's request held back", again.Held())
	sent := tap.catchupRequests(t, read, 2)
	if sent[1].RequestID == first.RequestID || first.MailboxSeq == nil || sent[1].MailboxSeq == nil || *sent[1].MailboxSeq != *first.MailboxSeq {
		t.Fatalf("the session sent the catch-up requests %q, want a second under a new request id from the first's cursor", requestLines(sent))
	}

	lost.Release()
	_, _, prefix := r.subjects()
	unmatched := func() []string {
		var on []string
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountReplyUnmatched && strings.HasPrefix(c.Detail, prefix+".") {
				on = append(on, c.Detail)
			}
		}
		return on
	}
	r.until("the ended attempt's late answer taken or dropped", func() bool {
		return len(unmatched()) > 0 || len(tap.requestsSent(t, read)) > 2 || len(r.host.calls.all()) > 0
	})
	if n := len(tap.requestsSent(t, read)); n != 2 {
		t.Fatalf("after the ended attempt's late answer the session sent %d catch-up requests, want the two: the late answer ended the pending attempt", n)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the ended attempt's late frames and answer showed the host %q", shown(calls))
	}
	var stale []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountStaleFrame {
			stale = append(stale, c.Detail)
		}
	}
	if want := []string{first.RequestID, first.RequestID}; len(unmatched()) != 1 || !slices.Equal(stale, want) {
		t.Fatalf("the session counted the replies %q under its prefix as naming no request and the frames of requests %q as stale, want the late answer once and both frames of %s", unmatched(), stale, first.RequestID)
	}
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); !v.Reading || v.MailboxSeq != r.marker || v.ReadSeq != r.marker {
		t.Fatalf("after the ended attempt's late answer the session's view is %+v, want the second read in flight from mailbox_seq %d", v, r.marker)
	}
	again.Release()
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
}

// libs-v-clocks-go, a catch-up read answered unavailable on controlled clocks: the real service
// answers a read unavailable when one of its own reads fails, and the test makes the read of the
// session's first request fail by taking ENVOY_MAILBOXES' identity off the stream's metadata, which
// every read captures first, for as long as that request runs (the proxy holds the request until
// then), and puts it back once the answer is on the session's wire. No stand-in answers: the
// answer and its retry_after_ms are the service's. The session's clock stands half of R
// (Periods.CatchupAnswer) ahead of the wall clock, moved on before the start, so a deadline taken
// from a wall-clock read lands half of R off. The session arms the retry one retry_after_ms on, on
// its clock; moved short of it, the clock fires nothing and no second request goes; moved to it,
// the next request goes under a new request id from the same durable cursor, the service answers
// it, and the host gets each copy once, in order. Catches: an unavailable read asked again at
// once, a retry armed from a wall-clock read or on the wall clock, which no move of the session's
// clock fires at its interval, one asked again never, or under the refused request's id.
func TestLibsVClocksAnUnavailableCatchupReadIsAskedAgainOnlyOnceTheHeldClockReachesItsInterval(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seqs := []uint64{r.store(1), r.store(2)}
	r.clock.Advance(sessionPeriods.CatchupAnswer / 2)
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(read, "")
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	testwait.Receive(t, "the first read's request held back", held.Held())
	first := tap.catchupRequests(t, read, 1)[0]
	identity := r.writer.MailboxIdentity()
	r.writer.SetMailboxIdentity("")
	before := r.clock.Now()
	held.Release()
	_, _, prefix := r.subjects()
	answer := tap.catchupAnswer(t, prefix, first.RequestID)
	r.writer.SetMailboxIdentity(identity)
	if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil {
		t.Fatalf("the first read was answered %s, want unavailable with its retry_after_ms", answerLine(answer))
	}
	interval := time.Duration(*answer.Refusal.RetryAfterMs) * time.Millisecond
	r.view(s, "the unavailable answer taken", func(nativeclient.ContextView) bool { return true })
	retryAt := armedWithin(t, r.clock, "the retry one retry_after_ms after the answer", before.Add(interval), r.clock.Now().Add(interval))
	r.readsEnded()

	r.clock.Set(retryAt.Add(-interval / 2))
	if !slices.Contains(r.clock.Armed(), retryAt) {
		t.Fatalf("the retry at %s fired short of it", retryAt)
	}
	if n := len(tap.requestsSent(t, read)); n != 1 {
		t.Fatalf("the session sent %d catch-up requests before the retry's interval ended, want one", n)
	}
	r.clock.Set(retryAt)
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
	sent := tap.catchupRequests(t, read, 2)
	if sent[1].RequestID == first.RequestID || first.MailboxSeq == nil || sent[1].MailboxSeq == nil || *sent[1].MailboxSeq != *first.MailboxSeq {
		t.Fatalf("the session sent the catch-up requests %q, want a second under a new request id from the first's cursor", requestLines(sent))
	}
}

// libs-v-clocks-go, the reconnect on controlled clocks: the session's clock stands half a
// ReconnectPeriod ahead of the wall clock, moved on before the start, so a deadline taken from a
// wall-clock read lands half a period off. Once the session's connect read has ended, the proxy
// cuts its connection, and the session arms its next dial one ReconnectPeriod after the loss, on
// its clock; a copy stored meanwhile is republished to no subscription of the session's. Moved to
// a second short of the period, the clock fires nothing: the session dials no connection, holds no
// subscription, sends no tail request and shows the host nothing. Moved to it, the clock fires it:
// the session dials a second connection, subscribes its three subjects on it and reads its tail
// again, whose real answer names the copy above the cursor, and the read brings the copy to the
// host. Catches: a reconnect armed from a wall-clock read or on the wall clock, which no move of
// the session's clock fires at its period, one that dials before its period, and a reconnect that
// does not subscribe again or read the tail again.
func TestLibsVClocksALostConnectionIsDialledAgainOnlyWhenTheHeldClockReachesTheReconnectPeriod(t *testing.T) {
	t.Parallel()
	const period = 20 * time.Minute
	r := newLiveRig(t, true)
	r.position()
	r.clock.Advance(period / 2)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	name := "nativeclient-" + t.Name()
	s := r.startWith([]string{proxy.URL()}, name, func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.ReconnectPeriod = period
	})
	r.awaitView(s, "the connect's tail answer and read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	r.readsEnded()

	before := r.clock.Now()
	proxy.Cut()
	r.view(s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	reconnectAt := armedWithin(t, r.clock, "the reconnect one period after the loss", before.Add(period), r.clock.Now().Add(period))
	proxy.Restore()
	seq := r.store(1)

	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	r.clock.Set(reconnectAt.Add(-time.Second))
	if !slices.Contains(r.clock.Armed(), reconnectAt) {
		t.Fatalf("the reconnect at %s fired a second short of it", reconnectAt)
	}
	if n := tap.conns.Load(); n != 1 {
		t.Fatalf("the session dialled %d connections a second short of its reconnect period, want the first alone", n)
	}
	if n := len(sentOn(tap.carried.all(), tail)); n != 1 {
		t.Fatalf("the session sent %d tail requests a second short of its reconnect period, want the connect's", n)
	}
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.Subscribed {
		t.Fatalf("the session holds a subscription a second short of its reconnect period: %+v", v)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %q before the reconnect", shown(calls))
	}

	r.clock.Set(reconnectAt)
	r.hostShown(0, copyLine(seq, 1))
	if n := tap.conns.Load(); n != 2 {
		t.Fatalf("the session dialled %d connections in all, want one more at its reconnect period", n)
	}
	if n := len(sentOn(tap.carried.all(), tail)); n != 2 {
		t.Fatalf("the session sent %d tail requests, want one on each connection", n)
	}
	live, control, prefix := r.subjects()
	subs := r.subscriptions(name)
	for _, want := range []string{live, control, prefix + ".*"} {
		if !slices.Contains(subs, want) {
			t.Fatalf("the new connection holds %q, which lacks %s", subs, want)
		}
	}
}

// libraryTestDirs are the directories of the library's packages, seen from nativeclient's own:
// nativeclient_test's data holds the test files of each (their test_files).
var libraryTestDirs = []string{".", "../natsdial", "../positions", "../presence", "../publish"}

// wallWaits are the functions of package time that wait on the wall clock, wallBounds those of
// package context that bound a wait on it, and testwaitWaits those of testwait that wait on it, each
// with the positions of its durations (testwait.Idle's span is on the clock of synctest's bubble).
var (
	wallWaits     = []string{"Sleep", "After", "AfterFunc", "NewTimer", "NewTicker", "Tick"}
	wallBounds    = []string{"WithTimeout", "WithDeadline", "WithTimeoutCause", "WithDeadlineCause"}
	testwaitWaits = map[string][]int{"Quiet": {3}, "Span": {1}, "Within": {1}, "Pause": {0}, "WithinPolling": {1, 2}, "UntilPolling": {1}, "Holds": {0, 1}, "HoldsOnChange": {0, 1}}
)

// natsTimeouts are the methods of nats.go that wait on the wall clock for a timeout they take, each
// with the count of its arguments: a subscription's NextMsg, and a connection's FlushTimeout,
// Request and RequestMsg.
var natsTimeouts = map[string]int{"NextMsg": 1, "FlushTimeout": 1, "Request": 3, "RequestMsg": 2}

// serverTimerWait is a wait on the wall clock that a natslive test of the library may hold, since
// what it waits for is the real answer of a NATS server that comes only once a timer of the
// server's own has run, and no server option sets that timer: in the test file file of the package
// directory dir, within the function fn, a bound of package context whose duration is the
// constant bound. why names the timer.
type serverTimerWait struct {
	dir, file, fn, bound, why string
}

// serverTimerWaits are the library's tests' waits on a NATS server's own timers.
var serverTimerWaits = []serverTimerWait{{
	dir: "publish", file: "leaderless_live_test.go", fn: "holdWithoutLeader", bound: "leaderlessReadWait",
	why: "a copy of a stream that does not lead answers a read naming no leader only once nats-server's election timeout and lost-quorum threshold have run",
}}

// realPeriodWait is a place where a test waits on a real period, and why it does.
type realPeriodWait struct {
	at   token.Position
	what string
}

func (w realPeriodWait) String() string { return fmt.Sprintf("%s: %s", w.at, w.what) }

// realPeriodWaits is each place in the _test.go files of dir, of every build, where a test waits on
// a real period, and each of serverTimerWaits those files hold:
//   - a use of one of wallWaits, of clock.Real, the wall clock, or of nats.go's MaxWait;
//   - a call of one of wallBounds, a bound on the wall clock, unless it is one of serverTimerWaits;
//   - a call of one of natsTimeouts with its timeout;
//   - a call of one of testwaitWaits whose duration is a period of the library, wherever in the
//     files it sits: it names one of fields, the struct fields of type time.Duration in the
//     library's sources (libraryPeriods), such as natsdial.Plan's DialBound, or one of values, their
//     package's constants and variables of that type, or a variable of its function, or of its
//     file, that holds one or is given to the library as one;
//   - context.Background() or context.TODO() handed to a call: a context with no deadline, which
//     the call ends only at a bound of its own, on the wall clock unless the call is of package
//     context, which waits for nothing, or a function named ...On, which takes the clock that
//     bound runs on (presence.WriteOn), so that clock.Real's rule holds it to a test's own clock;
//   - a SessionConfig with no Clock in a function that starts its session with Start, whose nil
//     Clock is the wall clock. StartWith takes its clock as an argument, which clock.Real's rule
//     holds to a test's own clock.
func realPeriodWaits(t *testing.T, dir string, fields, values map[string]bool) (found []realPeriodWait, held []serverTimerWait) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("read the test files of %s: %v (%d files)", dir, err, len(paths))
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("the path of %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		timeName := importName(file, "time")
		contextName := importName(file, "context")
		clockName := importName(file, "github.com/sjawhar/envoy/clock")
		natsName := importName(file, "github.com/nats-io/nats.go")
		packages := map[string]bool{}
		for _, spec := range file.Imports {
			packages[importName(file, strings.Trim(spec.Path.Value, `"`))] = true
		}
		library := func(n ast.Node, name string) bool {
			if file.Name.Name == "nativeclient" {
				ident, ok := n.(*ast.Ident)
				return ok && ident.Name == name
			}
			return selects(n, importName(file, "github.com/sjawhar/envoy/nativeclient"), name)
		}
		report := func(n ast.Node, what string) {
			found = append(found, realPeriodWait{at: fset.Position(n.Pos()), what: what})
		}
		serverTimer := func(fn string, call *ast.CallExpr) (serverTimerWait, bool) {
			for _, w := range serverTimerWaits {
				if w.dir == filepath.Base(abs) && w.file == filepath.Base(path) && w.fn == fn && len(call.Args) == 2 && isIdent(call.Args[1], w.bound) {
					return w, true
				}
			}
			return serverTimerWait{}, false
		}
		testwaitName := importName(file, "github.com/sjawhar/envoy/internal/testwait")
		var locals func(e ast.Node, each func(*ast.Ident) bool) bool
		locals = func(e ast.Node, each func(*ast.Ident) bool) bool {
			hit := false
			ast.Inspect(e, func(n ast.Node) bool {
				if hit {
					return false
				}
				switch n := n.(type) {
				case *ast.SelectorExpr:
					x, isIdent := n.X.(*ast.Ident)
					hit = (!isIdent || !packages[x.Name]) && locals(n.X, each)
					return false
				case *ast.KeyValueExpr:
					hit = locals(n.Value, each)
					return false
				case *ast.Ident:
					hit = each(n)
				}
				return true
			})
			return hit
		}
		period := func(e ast.Node, periodic map[string]bool) bool {
			for n := range ast.Preorder(e) {
				if sel, ok := n.(*ast.SelectorExpr); ok && (fields[sel.Sel.Name] || values[sel.Sel.Name]) {
					return true
				}
			}
			return locals(e, func(id *ast.Ident) bool { return values[id.Name] || periodic[id.Name] })
		}
		holding := func(root ast.Node, periodic map[string]bool) map[string]bool {
			periodic = maps.Clone(periodic)
			for grew := true; grew; {
				grew = false
				hold := func(id *ast.Ident) bool {
					if !periodic[id.Name] {
						periodic[id.Name], grew = true, true
					}
					return false
				}
				ast.Inspect(root, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.KeyValueExpr:
						if key, ok := n.Key.(*ast.Ident); ok && fields[key.Name] {
							locals(n.Value, hold)
						}
					case *ast.AssignStmt:
						if len(n.Lhs) != len(n.Rhs) {
							return true
						}
						for i, lhs := range n.Lhs {
							switch lhs := lhs.(type) {
							case *ast.SelectorExpr:
								if fields[lhs.Sel.Name] {
									locals(n.Rhs[i], hold)
								}
							case *ast.Ident:
								if period(n.Rhs[i], periodic) {
									hold(lhs)
								}
							}
						}
					case *ast.ValueSpec:
						for i, name := range n.Names {
							if i < len(n.Values) && period(n.Values[i], periodic) {
								hold(name)
							}
						}
					}
					return true
				})
			}
			return periodic
		}
		filePeriodic := map[string]bool{}
		for _, decl := range file.Decls {
			if _, ok := decl.(*ast.FuncDecl); !ok {
				filePeriodic = holding(decl, filePeriodic)
			}
		}
		inspect := func(fn string, root ast.Node) {
			periodic := holding(root, filePeriodic)
			ast.Inspect(root, func(n ast.Node) bool {
				switch {
				case selects(n, timeName, wallWaits...):
					report(n, "time."+n.(*ast.SelectorExpr).Sel.Name+" waits on the wall clock")
				case selects(n, clockName, "Real"):
					report(n, "clock.Real is the wall clock")
				case selects(n, natsName, "MaxWait"):
					report(n, "nats.go's MaxWait waits on the wall clock")
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := calledName(call)
				if selects(call.Fun, contextName, wallBounds...) {
					if w, ok := serverTimer(fn, call); ok {
						held = append(held, w)
					} else {
						report(call, "context."+name+" bounds a wait on the wall clock")
					}
				}
				if args, ok := natsTimeouts[name]; ok && args == len(call.Args) && isMethod(call, packages) {
					report(call, name+" waits for its timeout on the wall clock")
				}
				fun := call.Fun
				switch generic := fun.(type) {
				case *ast.IndexExpr:
					fun = generic.X
				case *ast.IndexListExpr:
					fun = generic.X
				}
				if sel, ok := fun.(*ast.SelectorExpr); ok && inPackage(sel, testwaitName) {
					for _, at := range testwaitWaits[sel.Sel.Name] {
						if at < len(call.Args) && period(call.Args[at], periodic) {
							report(call, "testwait."+sel.Sel.Name+" waits on the wall clock for a period of the library")
							break
						}
					}
				}
				if inPackage(call.Fun, contextName) || strings.HasSuffix(name, "On") {
					return true
				}
				for _, arg := range call.Args {
					if inner, ok := arg.(*ast.CallExpr); ok && selects(inner.Fun, contextName, "Background", "TODO") {
						report(arg, "a context with no deadline, which the call ends only at a bound of its own, on the wall clock")
					}
				}
				return true
			})
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				inspect("", decl)
				continue
			}
			inspect(fn.Name.Name, fn)
			if fn.Body == nil {
				continue
			}
			starts := false
			var unclocked []*ast.CompositeLit
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					starts = starts || library(n.Fun, "Start")
				case *ast.CompositeLit:
					if library(n.Type, "SessionConfig") && !slices.ContainsFunc(n.Elts, isKey("Clock")) {
						unclocked = append(unclocked, n)
					}
				}
				return true
			})
			if starts {
				for _, config := range unclocked {
					report(config, "a SessionConfig with no Clock, which Start runs on the wall clock")
				}
			}
		}
	}
	return found, held
}

func libraryPeriods(t *testing.T) (fields, values map[string]bool) {
	t.Helper()
	fields, values = map[string]bool{}, map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range libraryTestDirs {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("read the sources of %s: %v (%d files)", dir, err, len(paths))
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			timeName := importName(file, "time")
			for n := range ast.Preorder(file) {
				if structType, ok := n.(*ast.StructType); ok {
					for _, field := range structType.Fields.List {
						if selects(field.Type, timeName, "Duration") {
							for _, name := range field.Names {
								fields[name.Name] = true
							}
						}
					}
				}
			}
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range gen.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					duration := selects(value.Type, timeName, "Duration")
					for _, e := range value.Values {
						for n := range ast.Preorder(e) {
							duration = duration || selects(n, timeName, "Nanosecond", "Microsecond", "Millisecond", "Second", "Minute", "Hour", "Duration")
						}
					}
					if duration {
						for _, name := range value.Names {
							values[name.Name] = true
						}
					}
				}
			}
		}
	}
	if !fields["DialBound"] || !values["DefaultHeartbeat"] {
		t.Fatalf("the library's periods hold no natsdial.Plan.DialBound or nativeclient.DefaultHeartbeat: fields %v, values %v", slices.Sorted(maps.Keys(fields)), slices.Sorted(maps.Keys(values)))
	}
	return fields, values
}

// importName is the name file gives the package at path, "" where it imports none.
func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		if strings.Trim(spec.Path.Value, `"`) != path {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// selects reports whether n is the selector of one of names of the package a file imports as pkg.
func selects(n ast.Node, pkg string, names ...string) bool {
	sel, ok := n.(*ast.SelectorExpr)
	return ok && inPackage(sel, pkg) && slices.Contains(names, sel.Sel.Name)
}

// inPackage reports whether e is a selector of the package a file imports as pkg.
func inPackage(e ast.Expr, pkg string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || pkg == "" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg
}

// calledName is the name of the function or method call calls, "" for one it calls by no name.
func calledName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// isMethod reports whether call calls a method: a selector of a value, not of one of packages, the
// names the file gives the packages it imports.
func isMethod(call *ast.CallExpr, packages map[string]bool) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return !ok || !packages[x.Name]
}

// isIdent reports whether e is the identifier name.
func isIdent(e ast.Expr, name string) bool {
	ident, ok := e.(*ast.Ident)
	return ok && ident.Name == name
}

// isKey is whether a composite literal's element sets the field name.
func isKey(name string) func(ast.Expr) bool {
	return func(e ast.Expr) bool {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return false
		}
		key, ok := kv.Key.(*ast.Ident)
		return ok && key.Name == name
	}
}

// libs-v-clocks-go, "no test waits for a real period": every period and bound of the library (the
// heartbeat, the presence write, the catch-up answer waits and their retries, the reconnect, each
// wait on the connection, the dial's bounds, Stored's acknowledgement wait, and a key-value
// write's bound of a context with no deadline) runs on a clock the caller passes, so a test of the
// library waits for a real one only by handing it the wall clock, by leaving a bound of its own to
// the wall clock, or by waiting on the wall clock itself. This reads every _test.go file of each
// of the library's packages (libraryTestDirs), natslive or not, and fails naming each place that
// does any of these (realPeriodWaits). The one wait on the wall clock it lets stand is a natslive
// test's wait for a NATS server's real answer that comes only once a timer of the server's own has
// run (serverTimerWaits), and it fails when that wait is gone, so the allowance cannot outlive
// it. A span a test holds through testwait bounds a proof of absence under the shared wait's rule,
// and its why says so, unless its duration is a period of the library, which the test then waits
// out on the wall clock. Catches: a test that runs a session on the wall clock and lets one of its
// periods pass, one that waits out a library bound such as kvpublish's default timeout of a write
// under a context with no deadline, one that holds a testwait span of a library period such as
// four of a natsdial plan's DialBound, or one that sleeps, each of which makes the suite as slow
// as the period and its verdict the machine's load.
func TestLibsVClocksNoTestOfTheLibraryWaitsForARealPeriod(t *testing.T) {
	t.Parallel()
	fields, values := libraryPeriods(t)
	var found []string
	var held []serverTimerWait
	for _, dir := range libraryTestDirs {
		waits, timers := realPeriodWaits(t, dir, fields, values)
		for _, w := range waits {
			found = append(found, w.String())
		}
		held = append(held, timers...)
	}
	if len(found) > 0 {
		t.Fatalf("tests of the library wait on a real period:\n%s", strings.Join(found, "\n"))
	}
	for _, w := range serverTimerWaits {
		if !slices.Contains(held, w) {
			t.Fatalf("no test of %s holds the wait on a NATS server's timer that serverTimerWaits lets stand in %s's %s, bound by %s: take it out", w.dir, w.file, w.fn, w.bound)
		}
	}
}

// plantedWaits are test files, by package directory and name, each holding waits on a real
// period, every one on a line that ends "// want", beside a wait that is none: a write under a
// context with no deadline that waits out kvpublish's default timeout on the wall clock and one
// that names clock.Real, beside the same write on a test's own clock; serverTimerWaits' wait,
// beside the same bound outside its function and another bound in it; a sleep and nats.go's
// timeouts; testwait's waits for a library period, named by its field, by its constant, through a
// variable that holds one or through one given to the library as one, beside the same span of a
// test's own and testwait.Idle's span on the bubble's clock; and a session started on the wall
// clock.
var plantedWaits = map[string]string{
	"presence/session_account_test.go": `package presence_test

import (
	"context"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/presence"
)

func refused() {
	_, _ = presence.Write(context.Background(), conn, "ses_b", record) // want
	_, _ = presence.WriteOn(context.Background(), clock.Real(), conn, "ses_b", record) // want
	_, _ = presence.WriteOn(context.Background(), fake, conn, "ses_b", record)
	ctx, cancel := context.WithCancel(context.Background())
}
`,
	"publish/leaderless_live_test.go": `package publish_test

import (
	"context"
	"time"
)

func (r *rig) holdWithoutLeader() {
	read, cancel := context.WithTimeout(r.ctx, leaderlessReadWait)
	other, cancelOther := context.WithTimeout(r.ctx, 5*time.Second) // want
}

func (r *rig) elsewhere() {
	read, cancel := context.WithTimeout(r.ctx, leaderlessReadWait) // want
	time.Sleep(time.Second) // want
}
`,
	"natsdial/natsdial_test.go": `package natsdial_test

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsdial"
)

func waits(nc *natsgo.Conn, sub *natsgo.Subscription) {
	_, _ = nc.Request("subject", nil, time.Second) // want
	_, _ = sub.NextMsg(time.Second) // want
	ctx, cancel := context.WithDeadline(context.Background(), deadline) // want
	_ = natsgo.MaxWait(time.Second) // want
}

func spans(t *testing.T, answers <-chan error) {
	plan := natsdial.Plan{DialBound: 50 * time.Millisecond}
	testwait.Quiet(t, "Connect", answers, 4*plan.DialBound, // want
		"nats.go's deadline")
	testwait.Quiet(t, "Connect", answers, 50*time.Millisecond, "a span of the test's own")
	bound := time.Minute
	given := natsdial.Plan{RedialWait: bound}
	testwait.Span(t, 2*bound, "the plan's wait") // want
	half := given.PassBudget / 2
	_, _ = testwait.Within[error](answers, half) // want
	testwait.Idle(t, plan.DialBound, "the bubble's clock")
}
`,
	"nativeclient/session_test.go": `package nativeclient_test

import (
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/nativeclient"
)

func started() {
	cfg := nativeclient.SessionConfig{Session: "ses_a"} // want
	_, _ = nativeclient.Start(ctx, cfg)
	testwait.Pause(nativeclient.DefaultHeartbeat) // want
	testwait.Pause(cfg.Periods.Retry / 2) // want
}
`,
}

// libs-v-clocks-go, the scan's own case: realPeriodWaits run over plantedWaits finds each planted
// wait on the line it is on, and nothing else, and holds serverTimerWaits' wait in publish's
// holdWithoutLeader alone. It catches a scan that misses a kind of wait, such as a library bound
// waited out under a context with no deadline, a bound of package context or a testwait span of a
// library period, and an allowance that lets a bound stand outside its one function or with
// another duration.
func TestLibsVClocksTheRealPeriodScanFindsEachPlantedWait(t *testing.T) {
	t.Parallel()
	fields, values := libraryPeriods(t)
	root := t.TempDir()
	var want, got []string
	var held []serverTimerWait
	for name, source := range plantedWaits {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(source, "\n") {
			if strings.HasSuffix(line, "// want") {
				want = append(want, fmt.Sprintf("%s line %d", name, i+1))
			}
		}
		waits, timers := realPeriodWaits(t, filepath.Dir(path), fields, values)
		for _, w := range waits {
			rel, err := filepath.Rel(root, w.at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%s line %d", rel, w.at.Line))
		}
		held = append(held, timers...)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the scan found the planted waits at %q, want %q", got, want)
	}
	if !slices.Equal(held, serverTimerWaits) {
		t.Fatalf("the scan let stand %+v, want serverTimerWaits' wait %+v alone", held, serverTimerWaits)
	}
}

// derivedIDs are the publication ids a library that derives them, rather than drawing them, would
// give the first send of session sid's context ctx: built from the session id, the context and a
// counter that starts at 0 or at 1, the three in each order, joined by nothing or by one of . : -
// _ / |, and taken as they are or as the first 128 bits, in lowercase hex, of their SHA-256,
// SHA-512, SHA-1 or MD5.
func derivedIDs(sid, ctx string) []string {
	digests := []func(string) string{
		func(s string) string { return s },
		func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:16]) },
		func(s string) string { sum := sha512.Sum512([]byte(s)); return hex.EncodeToString(sum[:16]) },
		func(s string) string { sum := sha1.Sum([]byte(s)); return hex.EncodeToString(sum[:16]) },
		func(s string) string { sum := md5.Sum([]byte(s)); return hex.EncodeToString(sum[:]) },
	}
	var ids []string
	for _, n := range []string{"0", "1"} {
		for _, parts := range [][3]string{{sid, ctx, n}, {sid, n, ctx}, {ctx, sid, n}, {ctx, n, sid}, {n, sid, ctx}, {n, ctx, sid}} {
			for _, sep := range []string{"", ".", ":", "-", "_", "/", "|"} {
				for _, digest := range digests {
					ids = append(ids, digest(strings.Join(parts[:], sep)))
				}
			}
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// libs-v-ids-go, a send under a drawn id: a test session, the cluster's other session, first
// stores into ENVOY_NOTIFICATIONS, on its own connection through the library's sender
// (publish.SessionSender), one message under each publication id a derived-id library would give
// session A's first send (derivedIDs). The stream's duplicate window spans every subject it
// carries, so the test session's own subject serves. A's send then draws its id and stores under
// it, answered stored at a sequence of its own, beside those messages. Catches: a library that
// derives the publication id from the session id, the context and a counter by any of those
// formulas, whose send the stream answers as a duplicate of the test session's message and so
// never stores.
func TestLibsVIdsASendStoresUnderItsOwnIDWhereADerivedIDIsTaken(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true, sendRate...)
	r.position()
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	// The fake never moves, so only the stream's answer ends a store.
	writer, err := publish.NewSessionSender(peer, publish.Options{Clock: clocktest.New(time.Now())})
	if err != nil {
		t.Fatal(err)
	}
	derived := derivedIDs(liveSession, r.ctx)
	taken := map[uint64]string{}
	for _, id := range derived {
		stored, err := writer.Send(testwait.Context(t), contracts.AgentSubject("INFRA", peerSession), id, []byte(`{"from":"the test session"}`))
		if err != nil || stored.Result != publish.ResultStored {
			t.Fatalf("the test session's message under %q answered %+v, %v, want stored", id, stored, err)
		}
		taken[stored.Sequence] = id
	}
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	drawn := newSendID(t, s)
	sent, err := s.Send(testwait.Context(t), liveSendSubject, drawn, liveSendEnvelope(liveSendSubject, "agent", 1))
	if err != nil || sent.Result != publish.ResultStored || taken[sent.Sequence] != "" {
		t.Fatalf("the send answered %+v, %v, want stored apart from the test session's %d messages under derived ids", sent, err, len(taken))
	}
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := stream.GetLastMsgForSubject(testwait.Context(t), liveSendSubject)
	if err != nil {
		t.Fatalf("read the send: %v", err)
	}
	if got := msg.Header.Get(jetstream.MsgIDHeader); got != drawn.Text || slices.Contains(derived, got) || msg.Sequence != sent.Sequence {
		t.Fatalf("the stream holds the send at %d under id %q, want it at %d under its drawn id %q, which no derived id is", msg.Sequence, got, sent.Sequence, drawn.Text)
	}
}

// queuedStore is a store of a catch-up request in the service's queue, as a subscriber of the
// queue's subjects reads it: its subject and its Nats-Msg-Id, the key the queue holds it under.
type queuedStore struct {
	subject, msgID string
}

// libs-v-ids-go, request ids under each session's own endpoint: while session A's catch-up request
// is in flight (the proxy holds it back), the test session, the cluster's other session, sends
// first through its own catch-up endpoint, under its own session id and context, a catch-up
// request with the request id A's request carries, read off A's wire. The test session's context
// holds a registration the test commits as the service does, since the service decides a copy's
// scope from the registration in force and refuses unknown a read of a context with none. The real
// service stores the request, one more in its queue, under the test session's own session and
// context, and serves it: its answer reads the test session's copy. Once A's request goes on, the
// service stores it too, one more again, under A's session and context, and serves it: its answer
// reads A's copy, which reaches A's host. The stored keys are read too: a subscriber of the
// queue's subjects sees each store of that request id, one on each session's own subject naming
// that session and context, under a Nats-Msg-Id of its own, and the queue answers a store again
// under each of the two ids as a duplicate at a sequence of its own, so it holds each. Catches:
// request ids the service would key without the session and context, which answers A's request
// as a duplicate of the test session's and stores nothing of it, so A's request is lost.
func TestLibsVIdsTwoSessionsRequestsOfOneRequestIDAreBothServed(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	r.writer.Register(catchuptest.Registration{
		SessionID: peerSession, ContextID: peerCtx, Scope: liveToken.Scope, ReadOnly: liveToken.ReadOnly, Projects: liveToken.Projects,
		Topics:    []string{contracts.AgentSubject("INFRA", peerSession)},
		Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}},
	})
	own := r.store(1)
	theirs := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: peerSession, ContextID: peerCtx, Data: r.envelope(2)})
	queue, err := r.operator.Stream(testwait.Context(t), topology.CatchupRequestsStream)
	if err != nil {
		t.Fatalf("open %s: %v", topology.CatchupRequestsStream, err)
	}
	stored := func() uint64 {
		t.Helper()
		info, err := queue.Info(testwait.Context(t))
		if err != nil {
			t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
		}
		return info.State.LastSeq
	}
	served := func(whose string, answer listenerwire.CatchupCatchupAnswer, id string, last uint64) {
		t.Helper()
		if answer.RequestID != id || answer.Result == nil || answer.Result.LastFrameSeq != last {
			t.Fatalf("%s request was answered %s, want it served: its answer reads its copy at %d", whose, answerLine(answer), last)
		}
	}
	contexts := map[string]string{peerSession: peerCtx, liveSession: r.ctx}
	queueSubject := func(sid string) string { return topology.CatchupRequestsSubjectPrefix + sid + "." + contexts[sid] }
	stores := make(chan *nats.Msg, 64)
	sub, err := r.operator.Conn().ChanSubscribe(topology.CatchupRequestsSubjects, stores)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", topology.CatchupRequestsSubjects, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	for sid := range contexts {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, queueSubject(sid))
	}
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(read, "")
	tap := newWireTap()
	r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	testwait.Receive(t, "session A's catch-up request held back", held.Held())
	requestID := tap.catchupRequests(t, read, 1)[0].RequestID
	before := stored()

	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	peerRead, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCatchup), peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	from := uint64(0)
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxSeq: &from})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := peer.RequestWithContext(testnats.Context(t), peerRead, body)
	if err != nil {
		t.Fatalf("the test session's catch-up request: %v", err)
	}
	theirAnswer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](reply.Data)
	if err != nil {
		t.Fatalf("the test session's catch-up answer: %v", err)
	}
	served("the test session's", theirAnswer, requestID, theirs)
	if n := stored() - before; n != 1 {
		t.Fatalf("the service's queue took %d requests for the test session's one", n)
	}

	held.Release()
	_, _, prefix := r.subjects()
	answer := tap.catchupAnswer(t, prefix, requestID)
	if n := stored() - before; n != 2 {
		t.Fatalf("the service's queue took %d requests in all once session A's request of the same request id was answered %s, want A's taken too, under its own session and context", n, answerLine(answer))
	}
	served("session A's", answer, requestID, own)
	r.hostShown(0, copyLine(own, 1))

	keys := map[string]queuedStore{}
	for len(keys) < len(contexts) {
		m := testwait.Receive(t, "the service's store of each session's request of request id "+requestID, stores)
		queued, err := listenerwire.DecodeCatchup[listenerwire.CatchupQueuedRequest](m.Data)
		if err != nil {
			t.Fatalf("the service stored %q on %s, which is no queued request: %v", m.Data, m.Subject, err)
		}
		if queued.Request == nil || queued.Request.RequestID != requestID {
			continue
		}
		if ctx, ok := contexts[queued.SessionID]; !ok || queued.ContextID != ctx || m.Subject != queueSubject(queued.SessionID) {
			t.Fatalf("the service stored request %s of session %s and context %s on %s, want each session's request on its own context's subject: %q", requestID, queued.SessionID, queued.ContextID, m.Subject, contexts)
		}
		keys[queued.SessionID] = queuedStore{subject: m.Subject, msgID: m.Header.Get(jetstream.MsgIDHeader)}
	}
	if keys[peerSession].msgID == "" || keys[peerSession].msgID == keys[liveSession].msgID {
		t.Fatalf("the service stored the two sessions' requests under the Nats-Msg-Ids %q and %q, want one of each session's own", keys[peerSession].msgID, keys[liveSession].msgID)
	}
	sequences := map[uint64]string{}
	for sid, key := range keys {
		// A store under an id the queue holds is a duplicate whatever the subject's last sequence
		// is, and one under an id it does not hold is refused for the sequence, so this stores
		// nothing either way.
		ack, err := r.operator.PublishMsg(testwait.Context(t), &nats.Msg{Subject: key.subject},
			jetstream.WithMsgID(key.msgID), jetstream.WithExpectLastSequencePerSubject(math.MaxUint64))
		if err != nil || !ack.Duplicate || sequences[ack.Sequence] != "" {
			t.Fatalf("a store again under %s's key %q answered %+v, %v, want a duplicate of a request the queue holds apart from the other session's", sid, key.msgID, ack, err)
		}
		sequences[ack.Sequence] = sid
	}
}

// drawnIDs is how many ids each half of the drawn-ids case draws, and drawnIDsQuiet a period no
// clock of that case reaches, given to the heartbeat and the presence write so that the only
// deadline the session's clock holds within reach is its lost tail check's.
const (
	drawnIDs      = 10000
	drawnIDsQuiet = 100 * 365 * 24 * time.Hour
)

// sameBits is how many of the 128 bits every one of ids, each 32 lowercase hex characters, holds
// alike: none for ids drawn from 128 random bits, where 10,000 draws leave one bit alike once in
// 2^9999, and most for ids a counter, a clock or a small source gives, whose high bits stay put.
func sameBits(t *testing.T, kind string, ids []string) int {
	t.Helper()
	var ones, everyOne [16]byte
	for i := range everyOne {
		everyOne[i] = 0xff
	}
	for _, drawn := range ids {
		b, err := hex.DecodeString(drawn)
		if err != nil || len(b) != 16 || strings.ToLower(drawn) != drawn {
			t.Fatalf("the %s id %q is not 32 lowercase hex characters", kind, drawn)
		}
		for i := range b {
			ones[i] |= b[i]
			everyOne[i] &= b[i]
		}
	}
	same := 0
	for i := range ones {
		same += bits.OnesCount8(^ones[i]) + bits.OnesCount8(everyOne[i])
	}
	return same
}

// libs-v-ids-go, drawn ids: a live session draws 10,000 publication ids (NewPublicationID, from
// its random source) and 10,000 request ids, the latter read off its wire: with no catch-up
// service and every tail check it sends held at the proxy, each tail check goes unanswered, and
// each move of the session's clock to its lost-answer deadline sends the next under the request
// id the session draws for it. Each id is 128 bits as 32 lowercase hex characters, none comes
// twice, and each of the 128 bits takes both values among each kind. Catches: request or
// publication ids from a counter or a clock, whose high bits stay put, and from a small source,
// which repeat, and which a stream's duplicate window and the catch-up queue then answer as
// duplicates.
func TestLibsVIdsTenThousandDrawnIDsHoldNoRepeat(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	proxy.Withhold(tail, "")
	tap := newWireTap()
	last := r.clock.Now()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Periods.Heartbeat = drawnIDsQuiet
		cfg.PresencePeriod = drawnIDsQuiet
	})
	lost := sessionPeriods.CatchupAnswer
	lostAfter := func(armed []time.Time) int {
		return slices.IndexFunc(armed, func(at time.Time) bool { return !at.Before(last.Add(lost)) && at.Before(last.Add(2*lost)) })
	}
	for range drawnIDs - 1 {
		armed := r.clock.AwaitArmedWhere(t, "the session's tail check lost unanswered", func(armed []time.Time) bool { return lostAfter(armed) >= 0 })
		last = armed[lostAfter(armed)]
		r.advanceTo(last)
	}
	requests := awaitRecorded(t, fmt.Sprintf("%d tail checks on the session's wire", drawnIDs), tap.carried, func(all []carried) ([]string, bool) {
		var ids []string
		for _, m := range sentOn(all, tail) {
			request, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](m.body)
			if err != nil {
				t.Fatalf("the session sent %q on %s, which is no tail request: %v", m.body, tail, err)
			}
			ids = append(ids, request.RequestID)
		}
		return ids, len(ids) >= drawnIDs
	})
	publications := make([]string, drawnIDs)
	for i := range publications {
		publications[i] = newSendID(t, s).Text
	}
	for kind, ids := range map[string][]string{"publication": publications, "request": requests[:drawnIDs]} {
		if same := sameBits(t, kind, ids); same != 0 {
			t.Fatalf("%d of the 128 bits of every one of %d %s ids are alike, want each bit to take both values", same, len(ids), kind)
		}
		seen := make(map[string]bool, len(ids))
		for _, drawn := range ids {
			if seen[drawn] {
				t.Fatalf("the %s id %q came twice in %d", kind, drawn, len(ids))
			}
			seen[drawn] = true
		}
	}
}

// advanceTo moves the session's clock forward to at, firing every timer due by then, and never
// back. A Set ends by putting the held clock back at its target after the real time the move took,
// and a session that reads the clock for a deadline before that step back and arms the timer after
// it gets a deadline short of the target plus its period, which a test that waits for one at or
// after that sum never finds. A clock the wall has already carried past at fires what is due by its
// present and stays there.
func (r *liveRig) advanceTo(at time.Time) {
	r.clock.Advance(max(0, at.Sub(r.clock.Now())))
}
