//go:build natslive

package nativeclient_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// The position-record cases of libs-v-merged-view-go, which takes libs-v-merged-view-ts's cases,
// libs-v-protocol-go's frame from another session's mailbox, and libs-v-send-dial's key-value
// writes with no publication id, on the live rig (session_live_test.go): the real catch-up service
// on the three-server catch-up cluster, and the session's clock held until the test moves it. What
// the session wrote and was answered is read off its own connection (wireTap, under liveWire). A
// wait for the service's work moves the session's clock to each retry the session arms meanwhile
// (moveRetries), as the service answers a request unavailable when one of its own reads fails.
//
// Two cases need a stand-in, which liveWire is. The rig cannot make one copy of
// envoy_session_positions lag on demand: every member holds a copy and a write commits once two of
// them hold it, and testnats holds a stream's replication only by freezing every route
// (Cluster.HoldReplicatingWrite), on which the session's own requests through its member would
// wait as well. So the direct get answer of a copy that has not applied the newest writes is
// liveWire's: the record the key held at an earlier revision, with the headers a direct get
// answers it with, in place of the server's answer. And a write lost on its way is one liveWire
// never passes on to the server, which the proxy cannot do for a write the session sends again
// byte for byte, as it holds every publish a Withhold matches until its Release. A third case, a
// retried registration whose answer names the pair already in force while read_seq stands above 0,
// runs on the scripted stand-in of the catch-up service: the real service stores the registration
// that follows a challenge under a registration_seq of its own, so its answer names a new pair
// (TestLibsVMergedViewARegistrationAgainKeepsMailboxSeqAndTheSourcePair).

// positionsStream is the stream behind envoy_session_positions, and positionsDirectGet the direct
// get of a key subject of it.
const (
	positionsStream    = "KV_" + native.PositionsBucket
	positionsDirectGet = "$JS.API.DIRECT.GET." + positionsStream + "."
)

// recordsBeat is the heartbeat of the sessions the tests below move to a tail check, and
// recordsPresence their presence period, past which no test moves, so the heartbeat is the one
// deadline the clock holds a period after the start.
const (
	recordsBeat     = 2 * time.Hour
	recordsPresence = 5 * time.Hour
)

// liveWire is a session's Dialer: it taps each connection the session makes (wireTap), and at the
// test's word loses the next publish on a subject on its way to the server (loseNext) or answers
// the next direct get of the positions stream with an earlier record (answerNextRead). It passes on
// whole operations only, in each direction, so it loses or replaces one whole.
type liveWire struct {
	tap *wireTap

	mu sync.Mutex
	// lose names the next publish the wire loses, by its subject, and stale the answer the next
	// direct get of the positions stream takes in place of the server's; each is nil for none.
	lose, stale *wireRule
}

// wireRule is one thing a liveWire does once: lose a publish on subject, or answer a direct get
// with header and value; done closes once it has.
type wireRule struct {
	subject       string
	header, value []byte
	done          chan struct{}
}

func newLiveWire() *liveWire { return &liveWire{tap: newWireTap()} }

// on makes the wire the Dialer of a session's config.
func (w *liveWire) on(cfg *nativeclient.SessionConfig) { cfg.Dialer = w }

func (w *liveWire) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &tappedConn{Conn: &wiredConn{Conn: conn, wire: w}, id: w.tap.conns.Add(1), carried: w.tap.carried}, nil
}

// loseNext makes the wire lose the next message the session publishes on subject, as a network
// that drops it on its way: the server never has it, so no answer comes. The channel closes once
// the wire has lost it.
func (w *liveWire) loseNext(subject string) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lose = &wireRule{subject: subject, done: make(chan struct{})}
	return w.lose.done
}

// answerNextRead makes the wire answer the session's next direct get of the positions stream with
// record, the value key held at revision, in place of the server's answer: what a copy of the
// stream that has not applied the writes after revision answers, with the headers a direct get
// answers with (nats-server's direct get). The channel closes once the session has been sent it.
func (w *liveWire) answerNextRead(key string, record []byte, revision uint64) <-chan struct{} {
	header := "NATS/1.0\r\n" +
		native.HeaderNatsStream + ": " + positionsStream + "\r\n" +
		native.HeaderNatsSubject + ": " + key + "\r\n" +
		native.HeaderNatsSequence + ": " + strconv.FormatUint(revision, 10) + "\r\n" +
		native.HeaderNatsTimeStamp + ": " + time.Now().UTC().Format(time.RFC3339Nano) + "\r\n\r\n"
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stale = &wireRule{header: []byte(header), value: slices.Clone(record), done: make(chan struct{})}
	return w.stale.done
}

// loses reports whether the wire loses op, a whole operation the session sent.
func (w *liveWire) loses(op wireOp) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lose == nil || !op.message || op.fields[1] != w.lose.subject {
		return false
	}
	close(w.lose.done)
	w.lose = nil
	return true
}

// answer is what the session takes for op, a whole operation the server sent, whose bytes are raw:
// raw itself, or the stale answer in place of a direct get answer of the positions stream.
func (w *liveWire) answer(op wireOp, raw []byte) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stale == nil || !op.message || len(op.fields) < 5 || headerValue(string(op.header), native.HeaderNatsStream) != positionsStream {
		return raw
	}
	stale := w.stale
	close(stale.done)
	w.stale = nil
	line := fmt.Sprintf("HMSG %s %s %d %d\r\n", op.fields[1], op.fields[2], len(stale.header), len(stale.header)+len(stale.value))
	return slices.Concat([]byte(line), stale.header, stale.value, []byte("\r\n"))
}

// wiredConn is one connection a liveWire dialled.
type wiredConn struct {
	net.Conn
	wire *liveWire

	// sent is what the session wrote that is not yet a whole operation.
	sendMu sync.Mutex
	sent   []byte
	// read is what the server sent that is not yet a whole operation, ready what the wire passed
	// on that the session has not read yet, and readErr the read's end.
	read, ready []byte
	readErr     error
}

func (c *wiredConn) Write(b []byte) (int, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.sent = append(c.sent, b...)
	var out []byte
	for {
		op, ok := wholeOperation(c.sent)
		if !ok {
			break
		}
		if !c.wire.loses(op) {
			out = append(out, c.sent[:op.size]...)
		}
		c.sent = c.sent[op.size:]
	}
	if len(out) > 0 {
		if _, err := c.Conn.Write(out); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func (c *wiredConn) Read(b []byte) (int, error) {
	for len(c.ready) == 0 {
		if c.readErr != nil {
			return 0, c.readErr
		}
		buffer := make([]byte, 64<<10)
		n, err := c.Conn.Read(buffer)
		c.read = append(c.read, buffer[:n]...)
		for {
			op, ok := wholeOperation(c.read)
			if !ok {
				break
			}
			c.ready = append(c.ready, c.wire.answer(op, c.read[:op.size])...)
			c.read = c.read[op.size:]
		}
		c.readErr = err
	}
	n := copy(b, c.ready)
	c.ready = c.ready[n:]
	return n, nil
}

// wireOp is one whole NATS operation at the start of a stream: its size in bytes, the fields of
// its control line, and for a message (PUB, HPUB, MSG or HMSG) its headers.
type wireOp struct {
	size    int
	fields  []string
	message bool
	header  []byte
}

// wholeOperation is the operation stream starts with, and false while stream does not hold it
// whole: a control line, and after a message's line as many bytes as its last field says and a
// CRLF, as readMessages reads them.
func wholeOperation(stream []byte) (wireOp, bool) {
	end := bytes.Index(stream, []byte("\r\n"))
	if end < 0 {
		return wireOp{}, false
	}
	op := wireOp{size: end + 2, fields: strings.Fields(string(stream[:end]))}
	if len(op.fields) < 3 {
		return op, true
	}
	verb := strings.ToUpper(op.fields[0])
	if verb != "PUB" && verb != "HPUB" && verb != "MSG" && verb != "HMSG" {
		return op, true
	}
	total, err := strconv.Atoi(op.fields[len(op.fields)-1])
	if err != nil {
		return op, true
	}
	if len(stream) < op.size+total+2 {
		return wireOp{}, false
	}
	headers := 0
	if strings.HasPrefix(verb, "H") {
		headers, _ = strconv.Atoi(op.fields[len(op.fields)-2])
	}
	op.message = true
	op.header = stream[op.size : op.size+min(headers, total)]
	op.size += total + 2
	return op, true
}

// headerValue is the first value of the header named name in header, a message's header block as
// it crossed the wire (its version line, then a line for each value), "" for none.
func headerValue(header, name string) string {
	lines := strings.Split(header, "\r\n")
	for _, line := range lines[min(1, len(lines)):] {
		if key, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// keySubject is the subject of context ctx's position key.
func keySubject(t *testing.T, ctx string) string {
	t.Helper()
	key, err := native.NativePositionKeySubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// writeOnLine is a position write as positionTraffic writes it: its mailbox_seq, its outcome and
// the revision its condition names.
func writeOnLine(mailboxSeq uint64, outcome native.PositionOutcome, revision uint64) string {
	return fmt.Sprintf("write mailbox_seq %d %s on %d", mailboxSeq, outcome, revision)
}

// positionTraffic is each write and direct get of context ctx's position key the session sent, in
// the order it sent them, one line each: "read", or the write as writeOnLine writes it ("on no
// revision" for a write with no condition).
func positionTraffic(t *testing.T, all []carried, ctx string) []string {
	t.Helper()
	key := keySubject(t, ctx)
	var lines []string
	for _, m := range messagesOf(all, true) {
		switch m.subject {
		case positionsDirectGet + key:
			lines = append(lines, "read")
		case key:
			p, err := native.DecodeNativePosition(m.body)
			if err != nil {
				t.Fatalf("the session wrote %q to its position key, which is no position: %v", m.body, err)
			}
			revision := cmp.Or(headerValue(m.header, jetstream.ExpectedLastSubjSeqHeader), "no revision")
			lines = append(lines, fmt.Sprintf("write mailbox_seq %d %s on %s", p.MailboxSeq, p.Outcome, revision))
		}
	}
	return lines
}

// readsAnswered is the revision each answer the session took to a direct get of context ctx's
// position key names, in the order it took them.
func readsAnswered(t *testing.T, all []carried, ctx string) []uint64 {
	t.Helper()
	key := keySubject(t, ctx)
	var revisions []uint64
	for _, m := range messagesOf(all, false) {
		if headerValue(m.header, native.HeaderNatsStream) != positionsStream || headerValue(m.header, native.HeaderNatsSubject) != key {
			continue
		}
		revision, err := strconv.ParseUint(headerValue(m.header, native.HeaderNatsSequence), 10, 64)
		if err != nil {
			t.Fatalf("a direct get answer of %s names no revision: %q", key, m.header)
		}
		revisions = append(revisions, revision)
	}
	return revisions
}

// positionsLast is the positions stream's last sequence, read at its leader: the tests below run
// one context each, so every revision of the stream after the rig's own writes is a write of the
// session's, and two reads say how many revisions the writes between them took.
func (r *liveRig) positionsLast() uint64 {
	r.t.Helper()
	stream, err := r.operator.Stream(testwait.Context(r.t), positionsStream)
	if err != nil {
		r.t.Fatalf("open %s: %v", positionsStream, err)
	}
	info, err := stream.Info(testwait.Context(r.t))
	if err != nil {
		r.t.Fatalf("read %s: %v", positionsStream, err)
	}
	return info.State.LastSeq
}

// storedPosition is the last message context ctx's position key holds at the positions stream's
// leader, decoded, and false when it holds none.
func (r *liveRig) storedPosition(ctx string) (native.NativePosition, *jetstream.RawStreamMsg, bool) {
	r.t.Helper()
	stream, err := r.operator.Stream(testwait.Context(r.t), positionsStream)
	if err != nil {
		r.t.Fatalf("open %s: %v", positionsStream, err)
	}
	msg, err := stream.GetLastMsgForSubject(testwait.Context(r.t), keySubject(r.t, ctx))
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return native.NativePosition{}, nil, false
	}
	if err != nil {
		r.t.Fatalf("read context %s's position at the leader: %v", ctx, err)
	}
	p, err := native.DecodeNativePosition(msg.Data)
	if err != nil {
		r.t.Fatalf("context %s's position key holds %q, which is no position: %v", ctx, msg.Data, err)
	}
	return p, msg, true
}

// startHandled starts a session of the rig's context on servers, with configure's changes when it
// is not nil, its heartbeat every recordsBeat and its presence every recordsPresence, and returns
// once the host has handled each copy of seqs, the session's nth copies from 1 in stored order,
// the last one's write is durable and the service has ended the context's reads: the session, its
// view then, and the heartbeat's moment on its clock.
func (r *liveRig) startHandled(servers []string, configure func(*nativeclient.SessionConfig), seqs ...uint64) (*nativeclient.Session, nativeclient.ContextView, time.Time) {
	r.t.Helper()
	before := r.clock.Now()
	s := r.startWith(servers, "nativeclient-"+r.t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Periods.Heartbeat = recordsBeat
		cfg.PresencePeriod = recordsPresence
		if configure != nil {
			configure(cfg)
		}
	})
	lines := make([]string, len(seqs))
	for i, seq := range seqs {
		lines[i] = copyLine(seq, i+1)
	}
	r.hostShown(0, lines...)
	last := seqs[len(seqs)-1]
	v := r.awaitView(s, "the copies handled", func(v nativeclient.ContextView) bool { return v.MailboxSeq == last && !v.Reading })
	r.positionOf(r.ctx, "the last copy's write", func(p native.NativePosition) bool { return p.MailboxSeq == last })
	r.readsEnded()
	beatAt := armedWithin(r.t, r.clock, "the heartbeat one period after the start", before.Add(recordsBeat), r.clock.Now().Add(recordsBeat))
	return s, v, beatAt
}

// endRegistration ends the context's registration in force at the real service: for retired a
// retirement committed on its head, as the service commits one (catchuptest.Writer.ContextRecord),
// whose record's position it returns, and for unknown its head key deleted (forgetHead), returning
// 0.
func (r *liveRig) endRegistration(code listenerwire.CatchupRefusalCode) uint64 {
	r.t.Helper()
	if code == listenerwire.CatchupRefusalRetired {
		return r.writer.ContextRecord(listenerwire.CatchupContextRecord{
			SessionID: liveSession, ContextID: r.ctx, Kind: listenerwire.CatchupContextRetirement, Change: id.New(),
		})
	}
	r.forgetHead(r.ctx)
	return 0
}

// forgetHead deletes the head key of the session's context ctx as collection deletes it
// (forgetChangeKey), so the real service holds no head of the context and answers it unknown. A
// purge of the head subject's records would not: the service decides from the head key.
func (r *liveRig) forgetHead(ctx string) {
	r.t.Helper()
	forgetChangeKey(r.t, r, catchuptest.HeadKey(r.t, liveSession, ctx))
}

// purgeRecords purges the records of the session's context ctx's head subject of
// ENVOY_NOTIFICATIONS that opts select, every one of them with none. The head key stays, so the
// real service still decides from it.
func (r *liveRig) purgeRecords(ctx string, opts ...jetstream.StreamPurgeOpt) {
	r.t.Helper()
	subject, err := native.ContextSubject(liveSession, ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	stream, err := r.operator.Stream(testwait.Context(r.t), bus.Stream)
	if err != nil {
		r.t.Fatalf("open %s: %v", bus.Stream, err)
	}
	if err := stream.Purge(testwait.Context(r.t), append([]jetstream.StreamPurgeOpt{jetstream.WithPurgeSubject(subject)}, opts...)...); err != nil {
		r.t.Fatalf("purge the records of %s: %v", subject, err)
	}
}

// registrationCommits is how many registration commits the context's head subject of
// ENVOY_NOTIFICATIONS holds: head records of a registration change that name no position yet, so
// neither the creation record nor a commit's confirmation counts.
func (r *liveRig) registrationCommits() int {
	r.t.Helper()
	commits := 0
	for _, record := range r.writer.Records(liveSession, r.ctx) {
		if head := record.Value; head != nil && head.Change.Kind == listenerwire.CatchupChangeRegistration && head.Registration.ContextRetirementPair == nil {
			commits++
		}
	}
	return commits
}

// mailboxHeader is the header fan-out stores on the copy of source src in mailbox, context ctx's
// mailbox of its session, under the mailbox stream identity identity.
func (r *liveRig) mailboxHeader(mailbox, ctx, identity string, src uint64) map[string][]string {
	r.t.Helper()
	h, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   liveSendSubject,
		SourceStreamID:  "source-stream",
		SourceSeq:       src,
		Sender:          liveSession,
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("records-publication-%d", src)),
		OriginProject:   "INFRA",
		MailboxSubject:  mailbox,
		MailboxStreamID: identity,
		SessionContexts: []string{ctx},
		ContextCap:      catchuptest.ContextCap,
		FenceSeq:        1,
	})
	if err != nil {
		r.t.Fatalf("the header of a copy in %s: %v", mailbox, err)
	}
	return h.Map()
}

// libs-v-protocol-go, "send to the context's live subject an otherwise valid frame from another
// session's mailbox" / "The frame from another session's mailbox is dropped and counted, reaches no
// host, is not dead-lettered and moves no position; a mutant that accepts it fails". The context
// is before its activation point, so its read is a merged read, which takes the frames of its
// session's other mailboxes, and that read's request is in flight (the proxy holds it back). A
// publisher of the live subjects sends two frames of a copy in the mailbox of the cluster's other
// session, each valid but for its mailbox: the catch-up frame of the pending read, chained to its
// cursor, and the copy's republish. The session drops and counts each as a frame of a mailbox it
// may not read, the host is shown nothing, no dead letter goes and no position is written; once
// the read goes on, the real service's frame brings the context's own copy, and the host is shown
// it alone. Catches: a session that takes a frame of another session's mailbox, which hands the
// host that session's mail or dead-letters it and writes it into the context's position.
func TestLibsVProtocolAFrameOfAnotherSessionsMailboxIsDroppedAndCountedAndMovesNoPosition(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.registeredPosition()
	own := r.store(1)
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(read, "")
	tap := newWireTap()
	r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
	})
	testwait.Receive(t, "the session's catch-up request held back", held.Held())
	request := tap.catchupRequests(t, read, 1)[0]
	if request.ReadSeq == nil {
		t.Fatalf("the session's catch-up request is %+v, want its merged view from its read_seq", request)
	}
	written := r.positionsLast()
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := native.SessionMailboxSubject(peerSession, peerCtx)
	if err != nil {
		t.Fatal(err)
	}
	identity := r.writer.MailboxIdentity()
	header := r.mailboxHeader(theirs, peerCtx, identity, 100)
	seq := r.writer.MailboxTail() + 1
	frames := []message{
		serviceFrame(t, header, theirs, seq, identity, request.RequestID, *request.ReadSeq, r.envelope(100)),
		republished(t, header, theirs, seq, *request.ReadSeq, r.envelope(100)),
	}
	frames[0].header[native.HeaderGapKind] = []string{native.GapKindRetention}
	frames[0].header[native.HeaderGapFirstSeq] = []string{native.FormatSequence(seq)}
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	sender := r.cluster.ConnectCatchup(t, 1, natscred.CatchupAnswerUser)
	for _, f := range frames {
		if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(f.header), Data: f.data}); err != nil {
			t.Fatalf("publish a frame of another session's mailbox: %v", err)
		}
	}
	deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	var dropped []string
	r.until("both frames dropped, or one taken", func() bool {
		dropped = nil
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountWrongMailbox || c.Reason == nativeclient.CountFrameRefused || c.Reason == nativeclient.CountStaleFrame {
				dropped = append(dropped, c.Reason+" "+c.Detail)
			}
		}
		return len(dropped) >= len(frames) || len(r.host.calls.all()) > 0 || len(sentOn(tap.carried.all(), deadLetter)) > 0
	})
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the frames of another session's mailbox showed the host %q", shown(calls))
	}
	if sent := sentOn(tap.carried.all(), deadLetter); len(sent) != 0 {
		t.Fatalf("the session dead-lettered %d frames of another session's mailbox", len(sent))
	}
	if want := []string{nativeclient.CountWrongMailbox + " " + theirs, nativeclient.CountWrongMailbox + " " + theirs}; !slices.Equal(dropped, want) {
		t.Fatalf("the session judged the frames of %s as %q, want each dropped and counted as %q", theirs, dropped, want)
	}
	if last := r.positionsLast(); last != written {
		t.Fatalf("the positions stream moved from %d to %d on the frames of another session's mailbox", written, last)
	}

	held.Release()
	r.hostShown(0, copyLine(own, 1))
	if calls := shown(r.host.calls.all()); len(calls) != 1 {
		t.Fatalf("the host was shown %q, want the context's own copy alone", calls)
	}
	if sent := sentOn(tap.carried.all(), deadLetter); len(sent) != 0 {
		t.Fatalf("the session dead-lettered %d frames", len(sent))
	}
}

// libs-v-merged-view-go, position-record case "a context that registers and has handled no copy" /
// "the first write, at registration, ... with outcome registered, an empty source_stream_id and
// source_seq 0, the registration's watermark, registration_seq and registration_stream", with the
// mutants "writes no position before the first copy" and "builds the key by joining sid and ctx in
// place of the key builder's digest". The context holds no position, so the session registers it
// with the real service as it connects, and its mailbox holds a copy, which the host holds. While
// the host holds it, the positions stream's leader holds, under the key subject
// native.NativePositionKeySubject builds, n.<pkey>, the registration's write, the first and only
// one the session has sent: outcome registered under the answer's mailbox stream identity,
// mailbox_seq and read_seq 0, no source, the answer's first watermark, and the registration_seq and
// registration_stream of the service's commit answer. Once the host answers, the copy's write
// follows under the same registration. The context's grant names that key subject alone, so a write
// to a key the library joins itself is refused. Catches: a session that writes no position before
// its first copy, so a context registered and then broken off holds no record of its registration,
// one that writes a source, a watermark or a registration_stream of its own, and one that writes
// under a key of its own making.
func TestLibsVMergedViewARegistrationIsWrittenBeforeTheFirstCopy(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	seq := r.store(1)
	handling := make(chan struct{})
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-1": handling}}
	})
	r.until("copy 1 with the host", func() bool { return slices.Contains(shown(r.host.calls.all()), copyLine(seq, 1)) })
	stored, _, ok := r.storedPosition(r.ctx)
	if !ok {
		t.Fatalf("with copy %d with the host the positions stream holds no position of the context, want its registration's", seq)
	}
	all := tap.carried.all()
	registrations := sentOn(all, serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx))
	if len(registrations) == 0 {
		t.Fatal("the session sent no registration")
	}
	// A first registration meets a challenge, so the one admitted is the last, which acknowledges it.
	registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](registrations[len(registrations)-1].body)
	if err != nil {
		t.Fatalf("the session's registration %q: %v", registrations[len(registrations)-1].body, err)
	}
	_, _, prefix := r.subjects()
	answers := registrationAnswers(all, prefix, registration.RequestID)
	if len(answers) == 0 || answers[len(answers)-1].Result == nil {
		t.Fatalf("the registration was answered %+v, want its admission", answers)
	}
	admitted := answers[len(answers)-1].Result
	want := native.NativePosition{
		MailboxStreamID: admitted.MailboxStreamID, MailboxSubject: r.mailbox, RegistrationSeq: admitted.Commit.RegistrationSeq,
		RegistrationStream: admitted.Commit.RegistrationStream, AccountedSeq: admitted.AccountedSeq, AccountedAt: admitted.AccountedAt,
		Outcome: native.OutcomeRegistered,
	}
	if admitted.Commit.Change != registration.Change || admitted.Commit.RegistrationStream != r.writer.RegistrationStream() {
		t.Fatalf("the registration was answered %+v, want the commit answer of change %s under registration_stream %s", admitted.Commit, registration.Change, r.writer.RegistrationStream())
	}
	same := func(p native.NativePosition) bool {
		return writeLine(p) == writeLine(want) && p.MailboxSubject == want.MailboxSubject && p.RegistrationSeq == want.RegistrationSeq &&
			p.RegistrationStream == want.RegistrationStream && p.AccountedSeq == want.AccountedSeq && p.AccountedAt.Equal(want.AccountedAt) && p.Repeats == 0
	}
	if !same(stored) {
		t.Fatalf("with copy %d with the host the position is %+v, want the registration's %+v", seq, stored, want)
	}
	if written := positionsWritten(t, all, r.ctx); len(written) != 1 || !same(written[0]) {
		t.Fatalf("before copy %d's write the session wrote %d positions, the first %+v, want only the registration's %+v", seq, len(written), written, want)
	}
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.RegistrationSeq != want.RegistrationSeq || v.RegistrationStream != want.RegistrationStream || v.ReadSeq != 0 {
		t.Fatalf("the session's view is %+v, want registration %d of %s at read_seq 0", v, want.RegistrationSeq, want.RegistrationStream)
	}
	close(handling)
	r.positionOf(r.ctx, "copy 1's write", func(p native.NativePosition) bool {
		return p.MailboxSeq == seq && p.Outcome == native.OutcomeHandled && p.RegistrationSeq == want.RegistrationSeq && p.RegistrationStream == want.RegistrationStream
	})
}

// libs-v-merged-view-go, position-record case "two registrations whose registration_seq is equal
// under different registration_stream values, with the watermark of the first in the record" /
// "the second registration takes no watermark of the first", with the mutant "binds the watermark
// without registration_stream". The context's position names copy 1 as handled and a watermark of
// its own under a registration at the sequence the service's commit of the context's registration
// lands at in ENVOY_NOTIFICATIONS, but under the registration_stream of another identity of the
// stream, as a registration whose record a restore lost and replaced at the same sequence would; the
// service holds no head of the context. So the tail check answers unknown, and the session
// registers the context again; the real service commits that registration at the same sequence
// under the stream's own registration_stream and answers its first watermark. The session takes the
// answer as a new registration: its view and its one registered write name the answer's
// registration_stream and watermark, and read_seq 0, and its merged read passes copy 1, which the
// position's mailbox_seq already covers, without a second Handle call, and shows the host copy 2.
// The case checks the answer's sequence, so a record another writer stored
// first fails it as a setup fault. Catches: a library that binds the watermark to mailbox_stream_id
// and registration_seq alone, which takes the answer for a retry of the position's registration and
// keeps the position's watermark, registration_stream and read_seq.
func TestLibsVMergedViewARegistrationUnderAnotherStreamTakesNoWatermarkOfThePosition(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	seqs := []uint64{r.store(1), r.store(2)}
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	// The bucket's source stores in ENVOY_NOTIFICATIONS the records of the head keys and of the
	// sync key alone: the copies are in ENVOY_MAILBOXES and the positions and presence in their
	// buckets. The context has no head, so its first registration meets a challenge and the
	// registration that acknowledges it commits. The stream then takes, in order: the sync key's
	// record (notifications.envoy.context.sync), the head's creation record, and the registration's
	// commit, whose sequence the registration takes; the confirmation of the resolved pair follows
	// it. The answer's sequence is checked below.
	registration := info.State.LastSeq + 3
	identity := r.writer.MailboxIdentity()
	if r.writer.RegistrationStream() == restoredStream {
		t.Fatalf("the planted registration_stream %s is the stream's own", restoredStream)
	}
	revision := r.writer.Position(liveSession, r.ctx, native.NativePosition{
		MailboxStreamID: identity, RegistrationSeq: registration, RegistrationStream: restoredStream,
		MailboxSeq: seqs[0], ReadSeq: seqs[0], SourceStreamID: "source-stream", SourceSeq: 1,
		AccountedSeq: seqs[0], AccountedAt: time.Now().Add(-time.Minute).UTC(), Outcome: native.OutcomeHandled,
	})
	r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
	// The host's record holds the registration this position was written under, so over the missing
	// head it answers known and reports context_unknown.
	r.host.begin(r.ctx)
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	register := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
	var admitted *listenerwire.CatchupRegisterResult
	r.until("the registration's commit answer", func() bool {
		all := tap.carried.all()
		for _, sent := range sentOn(all, register) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](sent.body)
			if err != nil {
				t.Fatal(err)
			}
			for _, answer := range registrationAnswers(all, prefixOf(t, r.ctx), req.RequestID) {
				if answer.Result != nil {
					admitted = answer.Result
					return true
				}
			}
		}
		return false
	})
	if admitted.Commit.RegistrationSeq != registration || admitted.Commit.RegistrationStream != r.writer.RegistrationStream() {
		t.Fatalf("registration answered %+v, want sequence %d under the current registration_stream %s",
			admitted.Commit, registration, r.writer.RegistrationStream())
	}
	v := r.awaitView(s, "the registration in force", func(v nativeclient.ContextView) bool { return v.Registered })
	if v.RegistrationStream != admitted.Commit.RegistrationStream || v.AccountedSeq != admitted.AccountedSeq || !v.AccountedAt.Equal(admitted.AccountedAt) {
		t.Fatalf("the registration kept %+v, want registration_stream %s and the answer's watermark %d at %s, none of the planted position's",
			v, admitted.Commit.RegistrationStream, admitted.AccountedSeq, admitted.AccountedAt)
	}
	r.hostShown(0, "gap "+nativeclient.GapContextUnknown+" "+identity, copyLine(seqs[1], 2))
	r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
	if calls := shown(r.host.calls.all()); len(calls) != 2 {
		t.Fatalf("the host was shown %q, want the gap and copy 2 alone", calls)
	}
	var registered []native.NativePosition
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	for _, p := range written {
		if p.Outcome == native.OutcomeRegistered {
			registered = append(registered, p)
		}
	}
	if !readAgainPast(written, admitted.Commit.RegistrationSeq, seqs[0]) {
		t.Fatalf("the session wrote %q, want its view read again past copy %d", writeLines(written), seqs[0])
	}
	if len(registered) != 1 || registered[0].ReadSeq != 0 || registered[0].RegistrationStream != admitted.Commit.RegistrationStream ||
		registered[0].AccountedSeq != admitted.AccountedSeq || !registered[0].AccountedAt.Equal(admitted.AccountedAt) {
		t.Fatalf("registered writes %+v, want one with read_seq 0, registration_stream %s and the answer's watermark %d at %s",
			registered, admitted.Commit.RegistrationStream, admitted.AccountedSeq, admitted.AccountedAt)
	}
}

// libs-v-merged-view-go, position-record case "the same context registered again after it handled
// copies, and after retired" / "the registration again writes registered with read_seq 0 and keeps
// mailbox_seq, source_stream_id and source_seq", with the mutants "writes no position before the
// first copy" and "resets mailbox_seq on a registration again". The session handles copies 1 and
// 2, so its position is copy 2's, with copy 2's source pair. Then the real service holds the
// context's registration retired, by a retirement committed on its head, or holds no head of it,
// its head key deleted as collection deletes it (endRegistration), and answers the heartbeat's tail
// check retired or unknown. The session shows the host that gap and registers the context again,
// and its first position write under the new registration, the next after copy 2's, is outcome
// registered, the new registration_seq, read_seq 0, and copy 2's mailbox_seq and source pair.
// Catches: a session that writes nothing at a registration again, so its record names a
// registration that ended, and one that resets mailbox_seq or the source pair, which loses the
// context's progress through its own mailbox and its sources.
func TestLibsVMergedViewARegistrationAgainKeepsMailboxSeqAndTheSourcePair(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			seqs := []uint64{r.store(1), r.store(2)}
			tap := newWireTap()
			s, handled, beatAt := r.startHandled(r.cluster.URLs(), tap.on, seqs...)
			r.endRegistration(code)
			r.clock.Set(beatAt)
			var written []native.NativePosition
			i := -1
			r.until("the first write under the registration again", func() bool {
				written = positionsWritten(t, tap.carried.all(), r.ctx)
				i = slices.IndexFunc(written, func(p native.NativePosition) bool { return p.RegistrationSeq != r.registration })
				return i >= 0
			})
			kind := nativeclient.GapContextUnknown
			if code == listenerwire.CatchupRefusalRetired {
				kind = nativeclient.GapContextRetired
			}
			if calls := shown(r.host.calls.all()); len(calls) <= len(seqs) || calls[len(seqs)] != "gap "+kind+" "+handled.MailboxStreamID {
				t.Fatalf("after the handled copies the host was shown %q, want the %s gap first", calls[min(len(seqs), len(calls)):], kind)
			}
			again := r.view(s, "the registration again", func(nativeclient.ContextView) bool { return true }).RegistrationSeq
			if i < 1 || written[i-1].MailboxSeq != seqs[1] || written[i-1].Outcome != native.OutcomeHandled {
				t.Fatalf("the session wrote %d positions, the first under another registration at %d, want copy 2's write just before it", len(written), i)
			}
			want := native.NativePosition{
				MailboxSeq: seqs[1], ReadSeq: 0, Outcome: native.OutcomeRegistered, MailboxStreamID: handled.MailboxStreamID,
				SourceStreamID: handled.SourceStreamID, SourceSeq: handled.SourceSeq,
			}
			if got := written[i]; writeLine(got) != writeLine(want) || got.RegistrationSeq != again {
				t.Fatalf("the session's first write after the %s answer is %s under registration %d, want %s under the registration again %d", code, writeLine(got), got.RegistrationSeq, writeLine(want), again)
			}
		})
	}
}

// libs-v-merged-view-go, position-record case "a retried registration" / "the retry keeps
// read_seq", and the change case "a commit whose answer is lost" / "each retry keeps the change's
// 128-bit id; the lost commit's retry takes effect once and keeps read_seq", with the mutant "draws
// a new change id after a lost answer". The context holds no position, so the session registers it
// with the real service as it connects; the service stores the registration and answers, and the
// proxy holds that answer back. Once the registration's answer wait R passes on the session's
// clock, the session sends the registration again, the same change id under a new request id, and
// the service, which holds the context registered, answers it with the same commit answer and
// stores nothing more. The session takes that answer, writes its position registered under the
// commit answer's registration_seq and registration_stream and reads its copies to the host,
// read_seq passing them. Then the first answer comes, late, on the reply token the retry ended: the
// session drops it and counts it, and its read_seq, in its view and in its position, stays where
// the read took it, with no second registered write. The service answers a retry under a new change
// id of a context it holds registered with its registration in force and stores nothing either, so
// the change id the retry carries on the wire is what tells the mutant apart. Catches: a session
// that sends its retry under a new change id, against its registration's one id for every retry,
// one that sends it under the earlier attempt's request id, and one that takes a late answer of its
// registration as a registration again, which starts read_seq at 0 and reads the context's view
// again.
func TestLibsVMergedViewARetriedRegistrationKeepsReadSeq(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	seqs := []uint64{r.store(1), r.store(2)}
	register := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	// The context has no head, so its first registration meets a challenge and the registration
	// that acknowledges it is the one that commits: that one is held and lost.
	held := proxy.Withhold(register, `"acknowledges"`)
	tap := newWireTap()
	before := r.clock.Now()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
	})
	testwait.Receive(t, "the acknowledging registration held back", held.Held())
	first := awaitRecorded(t, "the acknowledging registration on the session's wire", tap.carried, func(all []carried) ([]wireMessage, bool) {
		sent := acknowledgingOn(all, register)
		return sent, len(sent) > 0
	})[0]
	lost := proxy.WithholdServerMessage(first.reply, "")
	held.Release()
	testwait.Receive(t, "the registration's answer held back", lost.Held())
	// Once the tail check the session sent beside its registration is answered, the registration's
	// answer wait is the one deadline R on.
	var retryAt time.Time
	testwait.Until(t, "the registration's answer wait the one deadline R on", func() ([]time.Time, bool) {
		due := armedBetween(r.clock.Armed(), before.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
		if len(due) == 1 {
			retryAt = due[0]
		}
		return due, len(due) == 1
	})
	r.clock.Set(retryAt)
	r.until("copy 2 at the host", func() bool { return slices.Contains(shown(r.host.calls.all()), copyLine(seqs[1], 2)) })
	read := r.awaitView(s, "the read past copy 2", func(v nativeclient.ContextView) bool { return v.ReadSeq >= seqs[1] && !v.Reading })
	r.positionOf(r.ctx, "read_seq past copy 2 written", func(p native.NativePosition) bool { return p.ReadSeq == read.ReadSeq })

	// Answers of attempts the challenge's registration replaced can be counted before it; the late
	// answer is the next.
	unmatched := 0
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountReplyUnmatched {
			unmatched++
		}
	}
	lost.Release()
	if c := r.countOf(nativeclient.CountReplyUnmatched, unmatched+1); c.Detail != first.reply {
		t.Fatalf("the session counted %q as a reply naming no request, want the late answer's subject %s", c.Detail, first.reply)
	}
	if v := r.view(s, "the session's view", func(nativeclient.ContextView) bool { return true }); v.ReadSeq != read.ReadSeq || v.RegistrationSeq != read.RegistrationSeq || v.Reading {
		t.Fatalf("after the late answer the session's view is %+v, want read_seq %d under registration %d and no read", v, read.ReadSeq, read.RegistrationSeq)
	}
	if p, _, _ := r.storedPosition(r.ctx); p.ReadSeq != read.ReadSeq || p.RegistrationSeq != read.RegistrationSeq {
		t.Fatalf("after the late answer the position is %s under registration %d, want read_seq %d under %d", writeLine(p), p.RegistrationSeq, read.ReadSeq, read.RegistrationSeq)
	}
	all := tap.carried.all()
	sent := acknowledgingOn(all, register)
	if len(sent) != 2 {
		t.Fatalf("the session sent %d acknowledging registrations, want the first and its retry", len(sent))
	}
	registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](first.body)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](sent[1].body)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Change != registration.Change || retry.RequestID == registration.RequestID {
		t.Fatalf("the registration went as %+v, then as %+v; want its change id again under a new request id", registration, retry)
	}
	_, _, prefix := r.subjects()
	answers := append(registrationAnswers(all, prefix, registration.RequestID), registrationAnswers(all, prefix, retry.RequestID)...)
	if len(answers) != 2 || answers[0].Result == nil || answers[1].Result == nil || !sameCommit(answers[0].Result.Commit, answers[1].Result.Commit) ||
		answers[0].Result.Commit.Change != registration.Change || answers[0].Result.Commit.RegistrationSeq != read.RegistrationSeq {
		t.Fatalf("the registration and its retry were answered %+v, want the commit answer of change %s, registration %d, both times", answers, registration.Change, read.RegistrationSeq)
	}
	if p, _, _ := r.storedPosition(r.ctx); p.RegistrationStream != answers[0].Result.Commit.RegistrationStream {
		t.Fatalf("the position names registration_stream %s, want the commit answer's %s", p.RegistrationStream, answers[0].Result.Commit.RegistrationStream)
	}
	if n := r.registrationCommits(); n != 1 {
		t.Fatalf("the context's head subject holds %d registration commits, want the one registration's", n)
	}
	registered := 0
	for _, p := range positionsWritten(t, all, r.ctx) {
		if p.Outcome == native.OutcomeRegistered {
			registered++
		}
	}
	if registered != 1 {
		t.Fatalf("the session wrote %d registered positions, want one", registered)
	}
}

// acknowledgingOn is each registration on subject in all that acknowledges a challenge.
func acknowledgingOn(all []carried, subject string) []wireMessage {
	var out []wireMessage
	for _, m := range sentOn(all, subject) {
		if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](m.body); err == nil && req.Acknowledges != nil {
			out = append(out, m)
		}
	}
	return out
}

// sameCommit says a and b are one commit answer, their watermark times the same instant.
func sameCommit(a, b native.ContextCommitAnswer) bool {
	return a.Change == b.Change && a.Seq == b.Seq && a.RegistrationSeq == b.RegistrationSeq &&
		a.RegistrationStream == b.RegistrationStream && a.Watermark.Seq == b.Watermark.Seq && a.Watermark.At.Equal(b.Watermark.At)
}

// libs-v-merged-view-go, position-record case "a retried registration" / "the retry keeps
// read_seq", where read_seq stands above 0 when the retry's answer comes, on real NATS with the
// scripted stand-in of the catch-up service (session_standin_script_live_test.go). The context's
// position names registration 7, and the session reads copies 1 and 2 under it, read_seq passing
// them. The heartbeat's tail check is answered with a challenge over a head that carries lost; the
// host is given its report and answers applied, and the registration that acknowledges the binding
// is lost. Once its answer wait passes on the session's clock, the same registration goes again,
// its change id and binding under a new request id, and the stand-in answers the retry with the
// registration in force, the pair the position names. The context keeps read_seq: it writes no
// registered position, reads on from its position at copy 2, an own-mailbox read from mailbox_seq,
// and hands the host no copy a second time. Catches: a library that takes a retry's answer of the
// pair in force as a new registration, which writes registered with read_seq 0 and reads the
// context's merged view again from read_seq 0.
func TestLibsVMergedViewARetriedRegistrationOfThePairInForceKeepsReadSeq(t *testing.T) {
	t.Parallel()
	x := newReportRig(t, true)
	seqs := []uint64{x.store(1), x.store(2)}
	tap := newWireTap()
	s := x.start(t, "s", tap.on, liveSendSubject)
	x.connect(t, s)
	read := x.awaitView(s, "copies 1 and 2 read", func(v nativeclient.ContextView) bool {
		return v.MailboxSeq == seqs[1] && v.ReadSeq >= seqs[1] && !v.Reading
	})
	x.liveRig.settled()
	x.clock.Advance(sessionPeriods.Heartbeat)
	b := liveBinding(t, x.liveRig, x.ctx, native.ContextChallengeUnknown, stateOf("a head that carries lost"), native.ContextRetirementPair{}, time.Now())
	x.s.tailChallenge(t, x.s.next(t, listenerwire.CatchupVerbTail), b, time.Time{})
	lost := x.s.next(t, listenerwire.CatchupVerbRegister)
	first := lost.register(t)
	lost.lose()
	x.clock.Advance(sessionPeriods.CatchupAnswer)
	retried := x.s.next(t, listenerwire.CatchupVerbRegister)
	if retry := retried.register(t); retry.Change != first.Change || retry.RequestID == first.RequestID || !reflect.DeepEqual(retry.Acknowledges, first.Acknowledges) {
		t.Fatalf("the retry went as %+v after %+v, want the same change and binding under a new request id", retry, first)
	}
	readSubject := serviceSubject(t, listenerwire.CatchupVerbCatchup, x.ctx)
	reads := len(catchupRequestsIn(t, tap.carried.all(), readSubject))
	x.s.registered(t, retried, first.Change, x.pair, 0, time.Time{})
	v := x.awaitView(s, "the retry's answer taken and the read after it ended", func(v nativeclient.ContextView) bool {
		return v.Registered && !v.Reading && len(catchupRequestsIn(t, tap.carried.all(), readSubject)) > reads
	})
	x.flushed(s)
	all := tap.carried.all()
	if v.RegistrationSeq != x.pair.Seq || v.RegistrationStream != x.pair.Stream || v.ReadSeq != read.ReadSeq {
		t.Fatalf("after the retry's answer the view is %+v, want registration %d of %s with read_seq %d kept", v, x.pair.Seq, x.pair.Stream, read.ReadSeq)
	}
	for _, p := range positionsWritten(t, all, x.ctx)[1:] {
		if p.Outcome == native.OutcomeRegistered {
			t.Fatalf("after the start's confirmation the session wrote %s under registration %d, want no registered write for a retry of the pair in force", writeLine(p), p.RegistrationSeq)
		}
	}
	for _, q := range catchupRequestsIn(t, all, readSubject)[reads:] {
		if q.ReadSeq != nil || q.MailboxSeq == nil || *q.MailboxSeq != seqs[1] {
			t.Fatalf("after the retry's answer the session read %q, want each read from its position, mailbox_seq %d", requestLines(catchupRequestsIn(t, all, readSubject)[reads:]), seqs[1])
		}
	}
	var handled []uint64
	for _, c := range x.h.calls.all() {
		if c.copy != nil {
			handled = append(handled, c.copy.MailboxSeq)
		}
	}
	if !slices.Equal(handled, seqs) {
		t.Fatalf("the host was handed the copies %v, want copies %v once each", handled, seqs)
	}
}

// libs-v-merged-view-go, position-record cases "a merged read past a registration marker and copies
// the view excludes; an empty heartbeat tail check; a fully accounted read" / "the merged read, the
// empty tail check and the fully accounted read each write outcome accounted and keep
// source_stream_id and source_seq", with the mutant "carries the last outcome into a write that
// handles nothing". In each run the session first handles copy 1, written handled with copy 1's
// source pair, and then:
//
//   - the merged read: the real service answers the heartbeat's tail check retired (a retirement
//     record stored, as fan-out's absence retirement stores one), the session registers the
//     context again and its merged read's request is held back while the cluster's writer stores,
//     as fan-out does, a copy in the session's other mailbox (its DOCS context's) of a DOCS
//     origin, which the view excludes for the context's INFRA scope, and then the new
//     registration's marker in the context's mailbox. The read passes the marker, its activation
//     point, and the write that passes it moves read_seq and mailbox_seq to the marker, past the
//     excluded copy, which reaches no host;
//   - the empty tail check: the service's clock is the session's, so the heartbeat comes two hours
//     on in the service's time too, and finds nothing above the cursor: the watermark moves to its
//     tail at the service's time, more than an hour after the one the position holds;
//   - the fully accounted read: the position's watermark is two hours old when the session starts,
//     so the read's end moves it to the read's tail.
//
// Each such write has outcome accounted and copy 1's source pair. Catches: a session that writes a
// move that handles nothing with the outcome of the last write, so the record says a marker, an
// excluded copy or a watermark was handled; one that moves the source pair with it; and one that
// writes nothing for it, so a restart reads the excluded copies and the marker again.
func TestLibsVMergedViewAWriteThatHandlesNothingIsAccountedAndKeepsTheSourcePair(t *testing.T) {
	t.Parallel()
	t.Run("a merged read past a registration marker and a copy the view excludes", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		first := r.store(1)
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		tap := newWireTap()
		s, handled, beatAt := r.startHandled([]string{proxy.URL()}, tap.on, first)
		read := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), "")
		r.endRegistration(listenerwire.CatchupRefusalRetired)
		r.clock.Set(beatAt)
		r.awaitHeld("the merged read under the registration again held back", read, 2)
		again := r.view(s, "the registration again", func(v nativeclient.ContextView) bool { return v.Registered }).RegistrationSeq
		if again == r.registration {
			t.Fatalf("the session reads under registration %d after the retired answer", again)
		}
		docs := contextOf(t, "DOCS")
		excluded := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: docs, OriginSubject: contracts.AgentSubject("DOCS", peerSession), Data: r.envelope(50)})
		marker := r.writer.RegistrationMarker(liveSession, r.ctx, again)
		read.Release()
		var passed native.NativePosition
		r.until("the marker passed", func() bool {
			for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
				if p.ReadSeq == marker {
					passed = p
					return true
				}
			}
			return false
		})
		want := native.NativePosition{
			MailboxSeq: marker, ReadSeq: marker, Outcome: native.OutcomeAccounted, MailboxStreamID: handled.MailboxStreamID,
			SourceStreamID: handled.SourceStreamID, SourceSeq: handled.SourceSeq,
		}
		if writeLine(passed) != writeLine(want) || passed.RegistrationSeq != again || excluded >= marker {
			t.Fatalf("the write that passed the marker at %d is %s under registration %d, want %s under %d, past the excluded copy at %d", marker, writeLine(passed), passed.RegistrationSeq, writeLine(want), again, excluded)
		}
		for _, c := range r.host.calls.all() {
			if c.copy != nil && c.copy.MailboxSeq == excluded {
				t.Fatalf("the host was shown the excluded copy: %q", shown(r.host.calls.all()))
			}
		}
	})
	t.Run("an empty heartbeat tail check", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, false)
		catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Now = r.clock.Now })
		r.position()
		first := r.store(1)
		tap := newWireTap()
		_, handled, beatAt := r.startHandled(r.cluster.URLs(), tap.on, first)
		reads := len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)))
		r.clock.Set(beatAt)
		p := r.positionOf(r.ctx, "the tail check's watermark written", func(p native.NativePosition) bool { return p.AccountedSeq == first })
		want := native.NativePosition{
			MailboxSeq: first, ReadSeq: first, Outcome: native.OutcomeAccounted, MailboxStreamID: handled.MailboxStreamID,
			SourceStreamID: handled.SourceStreamID, SourceSeq: handled.SourceSeq,
		}
		if writeLine(p) != writeLine(want) || p.AccountedSeq != first || p.AccountedAt.Before(beatAt) {
			t.Fatalf("after the heartbeat's tail check the position is %s with watermark %d at %s, want %s with watermark %d at the service's time, no earlier than the heartbeat at %s", writeLine(p), p.AccountedSeq, p.AccountedAt.Format(time.RFC3339Nano), writeLine(want), first, beatAt.Format(time.RFC3339Nano))
		}
		if n := len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx))); n != reads {
			t.Fatalf("the heartbeat's tail check sent %d catch-up reads, want none: it found nothing above the cursor", n-reads)
		}
	})
	t.Run("a fully accounted read", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.position()
		old := time.Now().Add(-2 * time.Hour).UTC()
		r.storePosition(native.NativePosition{MailboxSeq: r.marker, ReadSeq: r.marker, AccountedAt: old, Outcome: native.OutcomeAccounted, Activated: true})
		first := r.store(1)
		tap := newWireTap()
		_, handled, _ := r.startHandled(r.cluster.URLs(), tap.on, first)
		p := r.positionOf(r.ctx, "the read's watermark written", func(p native.NativePosition) bool { return p.AccountedAt.After(old.Add(time.Hour)) })
		want := native.NativePosition{
			MailboxSeq: first, ReadSeq: first, Outcome: native.OutcomeAccounted, MailboxStreamID: handled.MailboxStreamID,
			SourceStreamID: handled.SourceStreamID, SourceSeq: handled.SourceSeq,
		}
		if writeLine(p) != writeLine(want) || p.AccountedSeq != first || !p.AccountedAt.After(old.Add(time.Hour)) {
			t.Fatalf("after the read the position is %s with watermark %d at %s, want %s with the watermark moved to %d at the read's time, from %s", writeLine(p), p.AccountedSeq, p.AccountedAt.Format(time.RFC3339Nano), writeLine(want), first, old.Format(time.RFC3339Nano))
		}
	})
}

// readAgainPast says whether written holds, under registration, the write by which a view read again
// from 0 passes the item at seq of the context's own mailbox, which mailbox_seq already covers.
func readAgainPast(written []native.NativePosition, registration, seq uint64) bool {
	return slices.ContainsFunc(written, func(p native.NativePosition) bool {
		return p.RegistrationSeq == registration && p.ReadSeq == seq && p.MailboxSeq >= seq && p.Outcome == native.OutcomeAccounted
	})
}

// libs-v-merged-view-go, position-record case "a direct get that a replica answers before it has
// applied the newest write, once where that write is a registration again" / "after the lagging
// replica's answer the library's confirming compare-and-set is refused, it reads again and acts
// only on the position the leader confirmed", with the mutant "acts on a direct-get answer before
// the leader confirms it". The context's key holds an older position and then the newest; the
// mailbox holds copies 1, 2 and 3. A copy of the positions stream that has not applied the newest
// write answers the start's first direct get with the older position at its revision (liveWire,
// as the file's doc says why). The session's confirmation, a compare-and-set on that revision, is
// refused and counted; it reads again, the newest at its revision, and confirms that. Then:
//
//   - the older position: the older position is copy 1's and the newest copy 2's, under the one
//     registration; the session reads from copy 2 and shows the host copy 3 alone;
//   - a registration again: the older position is copy 1's under the first registration, and the
//     newest the registration again of the context, which the service holds in force: registered
//     under the new registration, read_seq 0, copy 2's mailbox_seq. The session holds the new
//     registration at read_seq 0, reads its view from there, passes copies 1 and 2, which that
//     mailbox_seq covers, shows the host copy 3 alone, and writes under the new registration.
//
// Catches: a session that acts on a direct get's answer it never confirmed at the leader, which
// hands the host a copy it handled or reads and writes under a registration that ended.
func TestLibsVMergedViewALaggingDirectGetIsActedOnOnlyOnceTheLeaderConfirmsIt(t *testing.T) {
	t.Parallel()
	for _, again := range []bool{false, true} {
		name := "the older position"
		if again {
			name = "a registration again"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			seqs := []uint64{r.store(1), r.store(2), r.store(3)}
			identity := r.writer.MailboxIdentity()
			olderAt := r.writer.Position(liveSession, r.ctx, native.NativePosition{
				MailboxStreamID: identity, MailboxSeq: seqs[0], ReadSeq: seqs[0], RegistrationSeq: r.registration,
				SourceStreamID: "source-stream", SourceSeq: 1, AccountedAt: time.Now().UTC(), Outcome: native.OutcomeHandled, Activated: true,
			})
			r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, olderAt)
			older, msg, ok := r.storedPosition(r.ctx)
			if !ok || msg.Sequence != olderAt {
				t.Fatalf("the key holds %+v, want the older position at %d", msg, olderAt)
			}
			registration := r.registration
			newest := native.NativePosition{
				MailboxStreamID: identity, MailboxSeq: seqs[1], ReadSeq: seqs[1], RegistrationSeq: registration,
				SourceStreamID: "source-stream", SourceSeq: 2, AccountedAt: time.Now().UTC(), Outcome: native.OutcomeHandled, Activated: true,
			}
			if again {
				r.endRegistration(listenerwire.CatchupRefusalRetired)
				registration = r.writer.ContextRecord(listenerwire.CatchupContextRecord{
					SessionID: liveSession, ContextID: r.ctx, Kind: listenerwire.CatchupContextRegistration, Change: id.New(),
					Scope: liveToken.Scope, Projects: liveToken.Projects, Topics: []string{liveSendSubject},
					MailboxStreamID: identity, TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
				})
				newest.RegistrationSeq, newest.ReadSeq, newest.Outcome, newest.Activated = registration, 0, native.OutcomeRegistered, false
			}
			newestAt := r.writer.Position(liveSession, r.ctx, newest)
			r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, newestAt)
			key := keySubject(t, r.ctx)
			wire := newLiveWire()
			lagged := wire.answerNextRead(key, msg.Data, olderAt)
			s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				wire.on(cfg)
			})
			testwait.Receive(t, "the start's first direct get answered with the older position", lagged)
			if c := r.countOf(nativeclient.CountPositionConflict, 1); c.Detail != fmt.Sprintf("revision %d", olderAt) {
				t.Fatalf("the refused confirmation names %q, want the older position's revision %d", c.Detail, olderAt)
			}
			if v := r.view(s, "the session's start", func(nativeclient.ContextView) bool { return true }); v.MailboxSeq != newest.MailboxSeq || v.ReadSeq != newest.ReadSeq || v.RegistrationSeq != newest.RegistrationSeq {
				t.Fatalf("the session started at %+v, want the newest position: mailbox_seq %d, read_seq %d under registration %d", v, newest.MailboxSeq, newest.ReadSeq, newest.RegistrationSeq)
			}
			all := wire.tap.carried.all()
			if got, want := readsAnswered(t, all, r.ctx), []uint64{olderAt, newestAt}; !slices.Equal(got, want) {
				t.Fatalf("the start's direct gets were answered at revisions %v, want %v: the lagging copy's, then the newest", got, want)
			}
			traffic := positionTraffic(t, all, r.ctx)
			want := []string{"read", writeOnLine(older.MailboxSeq, older.Outcome, olderAt), "read", writeOnLine(newest.MailboxSeq, newest.Outcome, newestAt)}
			if len(traffic) < len(want) || !slices.Equal(traffic[:len(want)], want) {
				t.Fatalf("the session's start sent %q to its position key, want %q: the confirmation on the older revision refused, then the newest confirmed", traffic, want)
			}
			r.hostShown(0, copyLine(seqs[2], 3))
			p := r.positionOf(r.ctx, "copy 3's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[2] })
			if calls := shown(r.host.calls.all()); len(calls) != 1 {
				t.Fatalf("the host was shown %q, want copy 3 alone", calls)
			}
			if p.RegistrationSeq != registration {
				t.Fatalf("the session wrote %s under registration %d, want %d", writeLine(p), p.RegistrationSeq, registration)
			}
			if written := positionsWritten(t, wire.tap.carried.all(), r.ctx); again && !(readAgainPast(written, registration, seqs[0]) && readAgainPast(written, registration, seqs[1])) {
				t.Fatalf("the session wrote %q, want its view read again past copies %d and %d", writeLines(written), seqs[0], seqs[1])
			}
		})
	}
}

// libs-v-merged-view-go, position-record case "a position write whose acknowledgement is lost while
// a replica has not applied it, once where that write landed and once where it had not, and a
// third run where the write landed and the direct get after the loss returns its new revision" /
// "after the lost acknowledgement the library reads by its direct get and sends the write again
// conditional on the same revision as the first attempt, which is refused where the first landed,
// and one position stands in each run, with no extra position revision in the third", with the
// mutants "writes again with no condition" and "writes again conditional on the revision it read
// after the lost acknowledgement". The host holds copy 1 until the test has made the loss ready;
// copy 1's write then goes on the revision of the start's confirmation, and its answer is lost:
//
//   - landed, read stale: the stream stores the write and the proxy holds its acknowledgement (its
//     publish acknowledgement of that sequence) for good; the direct get after the loss is answered
//     by a copy that has not applied the write (liveWire, as the file's doc says why), with the
//     confirmation's record at its revision. The write again is refused, and the read on that
//     refusal finds copy 1's position;
//   - not landed: the network loses the write (liveWire), so the stream never has it; the read
//     finds the confirmation, and the write again stores copy 1's position;
//   - landed, read new: as the first, but every copy has applied the write when the session reads,
//     so the read finds copy 1's position at its new revision; the write again is refused.
//
// In each run the write's answer wait passes on the session's clock, the session reads, then
// writes again on the first attempt's revision, copy 1's position stands at that revision's next,
// and the host is shown copy 2, whose write goes on copy 1's revision: the positions stream took
// one revision for each copy's write. Catches: a session that writes again before it reads, or
// only after a retry period; one that writes again with no condition, which stores copy 1's
// position a second time where the first attempt landed; and one that writes again on the
// revision it read, which does so where the read found the first attempt.
func TestLibsVMergedViewALostPositionAcknowledgementIsReadAndWrittenAgainOnItsFirstRevision(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name          string
		landed, stale bool
	}{
		{"landed, read stale", true, true},
		{"not landed", false, false},
		{"landed, read new", true, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			written := r.position()
			seqs := []uint64{r.store(1), r.store(2)}
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			wire := newLiveWire()
			handling := make(chan struct{})
			r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				wire.on(cfg)
				cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-1": handling}}
			})
			r.hostShown(0, copyLine(seqs[0], 1))
			// The start's confirmation wrote the rig's position again, at the revision after it.
			confirmed := written + 1
			_, msg, ok := r.storedPosition(r.ctx)
			if !ok || msg.Sequence != confirmed || r.positionsLast() != confirmed {
				t.Fatalf("with copy 1 with the host the key holds %+v, want the start's confirmation at %d", msg, confirmed)
			}
			first := confirmed + 1
			key := keySubject(t, r.ctx)
			r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, confirmed)
			var lost <-chan struct{}
			if run.landed {
				lost = proxy.WithholdPublishAck(positionsStream, first).Held()
			} else {
				lost = wire.loseNext(key)
			}
			var stale <-chan struct{}
			if run.stale {
				stale = wire.answerNextRead(key, msg.Data, confirmed)
			}
			before := r.clock.Now()
			close(handling)
			testwait.Receive(t, "copy 1's write's answer lost", lost)
			answerWait := armedWithin(t, r.clock, "copy 1's write's answer wait", before.Add(nativeclient.DefaultStoreAnswer), r.clock.Now().Add(nativeclient.DefaultStoreAnswer))
			if run.landed {
				r.cluster.AwaitStreamStored(t, testnats.CatchupStoreAccount, positionsStream, 3, first)
			}
			r.clock.Set(answerWait)

			r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2))
			r.positionOf(r.ctx, "copy 2's write", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
			if stale != nil {
				testwait.Receive(t, "the read after the loss answered by the copy that has not applied the write", stale)
			}
			if last := r.positionsLast(); last != first+1 {
				t.Fatalf("the positions stream is at %d after copy 2's write, want %d: copy 1's write at %d and copy 2's at %d, one revision each", last, first+1, first, first+1)
			}
			all := wire.tap.carried.all()
			traffic := positionTraffic(t, all, r.ctx)
			want := []string{
				writeOnLine(seqs[0], native.OutcomeHandled, confirmed),
				"read",
				writeOnLine(seqs[0], native.OutcomeHandled, confirmed),
			}
			reads := []uint64{confirmed}
			switch {
			case run.stale:
				want = append(want, "read")
				reads = append(reads, first)
			case run.landed:
				reads = []uint64{first}
			}
			want = append(want, writeOnLine(seqs[1], native.OutcomeHandled, first))
			// The start's read and confirmation come first.
			if len(traffic) != len(want)+2 || !slices.Equal(traffic[2:], want) {
				t.Fatalf("the session sent %q to its position key, want the start's read and confirmation, then %q", traffic, want)
			}
			if got := readsAnswered(t, all, r.ctx); len(got) != len(reads)+1 || !slices.Equal(got[1:], reads) {
				t.Fatalf("the session's direct gets were answered at revisions %v, want the start's, then %v", got, reads)
			}
			conflicts := 0
			for _, c := range r.counts.all() {
				if c.Reason == nativeclient.CountPositionConflict {
					conflicts++
					if c.Detail != fmt.Sprintf("revision %d", confirmed) {
						t.Fatalf("the session counted a conflict of %q, want the first attempt's revision %d", c.Detail, confirmed)
					}
				}
			}
			if landed := map[bool]int{true: 1}[run.landed]; conflicts != landed {
				t.Fatalf("the session counted %d refused writes, want %d: the write again refused where the first attempt landed", conflicts, landed)
			}
		})
	}
}

// libs-v-send-dial, "Presence puts and position writes carry no publication id; a mutant that
// sets Nats-Msg-Id on either fails": the session writes its presence as it connects, and its
// position at its start's confirmation and for the copy it handles. No such write on the session's
// wire carries Nats-Msg-Id, and the presence and position records the streams hold carry none.
// Catches: a library that puts a publication id on a key-value write, which the stream's duplicate
// window answers as a duplicate of an earlier write under the same id, so a presence or a position
// written again within the window is not stored.
func TestLibsVSendDialPresenceAndPositionWritesCarryNoPublicationID(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	seq := r.store(1)
	tap := newWireTap()
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), tap.on)
	r.hostShown(0, copyLine(seq, 1))
	r.positionOf(r.ctx, "copy 1's write", func(p native.NativePosition) bool { return p.MailboxSeq == seq })
	presence, err := native.PresenceKeySubject(liveSession, liveInstance)
	if err != nil {
		t.Fatal(err)
	}
	position := keySubject(t, r.ctx)
	writes := map[string]int{}
	for _, m := range messagesOf(tap.carried.all(), true) {
		if m.subject != presence && m.subject != position {
			continue
		}
		writes[m.subject]++
		if msgID := headerValue(m.header, jetstream.MsgIDHeader); msgID != "" {
			t.Fatalf("the session's write of %s carries Nats-Msg-Id %q", m.subject, msgID)
		}
	}
	if writes[presence] < 1 || writes[position] < 2 {
		t.Fatalf("the session wrote %v, want its presence and its position's confirmation and copy 1's write", writes)
	}
	for stream, subject := range map[string]string{"KV_" + native.PresenceBucket: presence, positionsStream: position} {
		s, err := r.operator.Stream(testwait.Context(t), stream)
		if err != nil {
			t.Fatalf("open %s: %v", stream, err)
		}
		msg, err := s.GetLastMsgForSubject(testwait.Context(t), subject)
		if err != nil {
			t.Fatalf("read the record of %s: %v", subject, err)
		}
		if msgID := msg.Header.Get(jetstream.MsgIDHeader); msgID != "" {
			t.Fatalf("the record of %s carries Nats-Msg-Id %q", subject, msgID)
		}
	}
	if p, _, _ := r.storedPosition(r.ctx); p.MailboxSeq != seq {
		t.Fatalf("the position record is %s, want copy %d's, which the session wrote", writeLine(p), seq)
	}
}
