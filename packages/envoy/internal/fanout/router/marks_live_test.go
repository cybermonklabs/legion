//go:build natslive

// The mark step in the router arm: the router routes an owner's mark to the owner of its session's
// partition, whose scan.Partition applies it as the scan arm's owner does, and each path of the
// routed owner that decides a source reads a mark source's raw header block again.

package router_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marksWorld is a one-partition world with the mark stores, wake-key and both ends-identity
// records naming envoy_session_ends' identity, as mm-restore will create them, and the owner's
// connection as the rig's owner account.
type marksWorld struct {
	*world
	owner jetstream.JetStream
}

func startMarksWorld(t *testing.T) *marksWorld {
	t.Helper()
	w := &marksWorld{world: startWorld(t, 1, fanouttest.Options{Marks: true})}
	var wake native.WakeKeyValue
	if _, err := rand.Read(wake.Key[:]); err != nil {
		t.Fatalf("draw wake-key: %v", err)
	}
	value, err := native.EncodeWakeKeyValue(wake)
	if err != nil {
		t.Fatalf("encode wake-key: %v", err)
	}
	w.put(t, native.FanoutBucket, native.WakeKeyKey, value)
	ends := "KV_" + native.EndsBucket
	status, err := w.ops.Leader(ends).StreamStatus(testnats.Context(t), ends, "")
	if err != nil || status.ID == "" {
		t.Fatalf("read %s's identity: %q, %v", ends, status.ID, err)
	}
	record, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: status.ID})
	if err != nil {
		t.Fatalf("encode ends-identity: %v", err)
	}
	w.put(t, native.FanoutBucket, native.EndsIdentityKey, record)
	w.put(t, native.MarksBucket, native.EndsIdentityKey, record)
	w.owner = jetStream(t, w.rig.Connect(t, 1, w.rig.Owner))
	return w
}

// put puts value at key of bucket as the operator.
func (w *marksWorld) put(t *testing.T, bucket, key string, value []byte) {
	t.Helper()
	if _, err := w.ops.JetStream("KV_"+bucket).Publish(testnats.Context(t), "$KV."+bucket+"."+key, value); err != nil {
		t.Fatalf("put %s of %s: %v", key, bucket, err)
	}
}

// marksConfig is holder's configuration with the setting on and the rig's owner declared.
func (w *marksWorld) marksConfig(holder string) router.Config {
	cfg := w.config(holder)
	cfg.Marks = &scan.MarksLoopConfig{Setting: true, OwnerLanes: []string{nativeaccounts.RigOwner}}
	return cfg
}

// owned is session sid's first context, whose authority names the rig's owner at binding 1,
// registered.
func (w *marksWorld) owned(t *testing.T, sid string) *fanouttest.HeadContext {
	t.Helper()
	c := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
	c.Register()
	return c
}

// mailbox is c's mailbox subject.
func mailbox(t *testing.T, c *fanouttest.HeadContext) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the mailbox of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return subject
}

// awaitRegistered waits until c's mailbox holds its registration marker.
func (w *marksWorld) awaitRegistered(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, "the registration marker in "+c.SID+"/"+c.Ctx+"'s mailbox", func() (bool, bool) {
		for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailbox(t, c))) {
			if natsgo.Header(msg.Header).Get(native.HeaderMarker) == native.MarkerRegistration {
				return true, true
			}
		}
		return false, false
	})
}

// mailboxCopies are the copies in c's mailbox, oldest first; a marker is left out.
func (w *marksWorld) mailboxCopies(t *testing.T, c *fanouttest.HeadContext) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailbox(t, c)) {
		if h := natsgo.Header(msg.Header); h.Get(native.HeaderSourceSeq) != "" && h.Get(native.HeaderMarker) == "" {
			out = append(out, msg)
		}
	}
	return out
}

// awaitMailboxCopies waits until c's mailbox holds n copies and returns them.
func (w *marksWorld) awaitMailboxCopies(t *testing.T, c *fanouttest.HeadContext, n int) []bus.SubjectMessage {
	t.Helper()
	return testwait.Until(t, "the copies in "+c.SID+"/"+c.Ctx+"'s mailbox to number "+strconv.Itoa(n), func() ([]bus.SubjectMessage, bool) {
		copies := w.mailboxCopies(t, c)
		return copies, len(copies) == n
	})
}

// awaitGate waits until o's marks gate answers On.
func awaitGate(t *testing.T, o *router.Owner) {
	t.Helper()
	testwait.Until(t, "the routed owner's marks gate to answer On", func() (scan.GateAnswer, bool) {
		answer := o.MarksGate().MarksOn(testnats.Context(t))
		_, on := answer.(scan.On)
		return answer, on
	})
}

// markBody is the body of the rig's owner's mark of sid at n of binding 1 under publication id id.
func markBody(t *testing.T, sid, id string, n uint64) []byte {
	t.Helper()
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: 1})
	if err != nil {
		t.Fatalf("encode the mark of %s: %v", sid, err)
	}
	return body
}

// publicationID is the n-th publication id of a test's marks.
func publicationID(n int) string { return fmt.Sprintf("%032x", 0xb000+n) }

// mark publishes the owner's mark of sid at n of binding 1 under id as its publication id and
// Nats-Msg-Id, as the owner stand-in does, and returns its sequence, its P.
func (w *marksWorld) mark(t *testing.T, sid, id string, n uint64) uint64 {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	ack, err := w.owner.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: markBody(t, sid, id, n)})
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("publish the mark of %s as the owner: %+v, %v", sid, ack, err)
	}
	return ack.Sequence
}

// answerTo is fan-out's answer on the owner's lane to the mark of sid with publication id id, false
// for none yet.
func (w *marksWorld) answerTo(t *testing.T, sid, id string) (native.MarkAnswer, bool) {
	t.Helper()
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("a message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		if a := m.MarkAnswer; a != nil && a.Session == sid && a.Echo.PublicationID == id {
			return *a, true
		}
	}
	return native.MarkAnswer{}, false
}

// awaitAnswer waits for fan-out's answer to sid's mark of publication id id.
func (w *marksWorld) awaitAnswer(t *testing.T, sid, id string) native.MarkAnswer {
	t.Helper()
	return testwait.Until(t, "fan-out's answer to the mark "+id+" of "+sid, func() (native.MarkAnswer, bool) {
		return w.answerTo(t, sid, id)
	})
}

// record is sid's record, read at envoy_session_marks' leader; false for none.
func (w *marksWorld) record(t *testing.T, sid string) (native.MarkRecord, bool) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	if errors.Is(err, bus.ErrNoMessage) {
		return native.MarkRecord{}, false
	}
	if err != nil {
		t.Fatalf("read %s's record: %v", sid, err)
	}
	rec, err := native.DecodeMarkRecord(msg.Data)
	if err != nil {
		t.Fatalf("%s's record does not decode: %v", sid, err)
	}
	return rec, true
}

// The router routes an owner's mark to the owner of its session's partition, which applies it and
// answers it on the owner's lane, naming the context's last copy below the mark.
func TestARoutedOwnerAppliesAMark(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t)
	sid := w.sessionIn(t, "ses_routed", 0)
	c := w.owned(t, sid)
	cfg := w.marksConfig("routed")
	w.startRouter(t, 0, cfg)
	owners, _ := w.startOwners(t, 1, cfg)
	awaitGate(t, owners[0])
	w.awaitRegistered(t, c)
	w.directMail(t, sid)
	last := w.awaitMailboxCopies(t, c, 1)[0].Sequence
	id := publicationID(1)
	p := w.mark(t, sid, id, 1)
	answer := w.awaitAnswer(t, sid, id)
	want := []native.MarkAppliedContext{{Context: c.Ctx, LastBelowP: last}}
	if answer.Applied == nil || answer.Applied.P != p || !slices.Equal(answer.Applied.Contexts, want) {
		t.Fatalf("the routed owner answers the mark at %d %+v (applied %+v), want applied at %d with %+v", p, answer, answer.Applied, p, want)
	}
	if rec, ok := w.record(t, sid); !ok || rec.N != 1 || rec.PublicationID != id || rec.Source.Seq != p || rec.Ended != nil {
		t.Errorf("the record is %+v (found %t), want the mark %s at %d standing", rec, ok, id, p)
	}
}

// markHeld is the stream of the tests' own beside ENVOY_NOTIFICATIONS that holds each message a
// direct get's answer aimed at a mark subject carries.
const markHeld = "MARK_HELD"

// notificationsGet is the stream message get of ENVOY_NOTIFICATIONS by which a reader reads a mark
// source's stored header block again.
const notificationsGet = "$JS.API.STREAM.MSG.GET." + bus.Stream

// plantMark stores on sid's mark subject the answer to a direct get, aimed there, of a message a
// raw HPUB stored in markHeld whose header block holds the owner's Nats-Msg-Id id, an empty line
// and a header past it, with the mark of sid at 1 naming id as its body, and returns the answer's
// sequence in ENVOY_NOTIFICATIONS.
func (w *marksWorld) plantMark(t *testing.T, sid, id string) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	if _, err := w.ops.JetStream(bus.Stream).CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: markHeld, Subjects: []string{"mark.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", markHeld, err)
	}
	const held = "mark.held.1"
	body := markBody(t, sid, id, 1)
	block := "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\r\nX-Planted: 1\r\n\r\n"
	until(t, markHeld+" to store the message planted on "+held, func() {
		testnats.PublishHeaderBlock(t, w.rig.Servers[0].URL(), w.rig.OperatorSeed(bus.Stream), held, []byte(block), body)
	}, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, markHeld, held)
		return msg, err == nil && bytes.Equal(msg.Data, body)
	})
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	return until(t, bus.Stream+" to store the answer aimed at "+subject, func() {
		if err := w.ops.Conn(bus.Stream).PublishRequest("$JS.API.DIRECT.GET."+markHeld+"."+held, subject, nil); err != nil {
			t.Fatalf("aim a direct get of %s at %s: %v", held, subject, err)
		}
	}, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, subject)
		return msg, err == nil && bytes.Equal(msg.Data, body)
	}).Sequence
}

// until sends, then waits until read holds, sending again each half second meanwhile: a core
// publish right after markHeld's creation can reach a server that does not route the stream's
// subjects or its direct gets yet, which drops it.
func until[T any](t *testing.T, what string, send func(), read func() (T, bool)) T {
	t.Helper()
	var sent time.Time
	return testwait.Until(t, what, func() (T, bool) {
		if got, ok := read(); ok {
			return got, true
		}
		if time.Since(sent) >= 500*time.Millisecond {
			send()
			sent = time.Now()
		}
		return read()
	})
}

// decidedAt waits for the first decision of the source at seq that d took, and answers it.
func decidedAt(t *testing.T, d *decisions, what string, seq uint64) scan.Decision {
	t.Helper()
	return testwait.Until(t, what+": the decision of the source at "+strconv.FormatUint(seq, 10), func() (scan.Decision, bool) {
		got := d.of(seq)
		if len(got) == 0 {
			return scan.Decision{}, false
		}
		return got[0], true
	})
}

// requireMarkDecisions fails the test unless the owner's mark at mark reached the core with its
// stored header block, decided its mark with no refusal of the reader rule, and the planted answer
// at planted was withheld as no owner's mark.
func requireMarkDecisions(t *testing.T, d *decisions, what string, planted, mark uint64) {
	t.Helper()
	if got := decidedAt(t, d, what, planted); got.Arm != scan.ArmRouter || got.Family != protocol.ClassMark || got.Decision != scan.DecisionNone || !strings.Contains(got.Reason, "mark source") {
		t.Errorf("%s: the planted answer at %d is decided %+v, want it withheld by the routed owner as no owner's mark", what, planted, got)
	}
	if got := decidedAt(t, d, what, mark); got.Arm != scan.ArmRouter || got.Family != protocol.ClassMark || got.Decision != scan.DecisionNone || got.Reason != "" {
		t.Errorf("%s: the owner's mark at %d is decided %+v, want its mark by the routed owner with no refusal: the core read its stored block", what, mark, got)
	}
}

// In each path of the routed owner that decides a source, the live step, a moved session's backfill
// and a rebuild, a mark source reaches the core with its raw header block as ENVOY_NOTIFICATIONS'
// leader stores it: the owner's mark is decided its mark, and a direct get's answer aimed at the
// session's mark subject, whose stored block hides the answer's four headers past a planted empty
// line, is withheld. The backfill of a moved session following notifications.> reads both sources'
// blocks again at the leader; the core copies neither.
func TestEveryArmReadsAMarkSourcesBlock(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t)
	sid := w.sessionIn(t, "ses_block", 0)
	moved := w.sessionIn(t, "ses_moved", 0)
	c := w.owned(t, sid)
	var live decisions
	cfg := w.marksConfig("arm-a")
	cfg.OnDecided = live.take
	a, running := w.startArm(t, 0, cfg)
	testwait.Until(t, "the arm to run the router and the owner", func() (bool, bool) {
		ready := a.Routing() && len(a.Owned()) == 1
		return ready, ready
	})
	w.awaitRegistered(t, c)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("snapshot %s before the marks: %v", native.MailboxStream, err)
	}
	start := w.directMail(t, sid)
	planted := w.plantMark(t, sid, publicationID(1))
	mark := w.mark(t, sid, publicationID(2), 1)
	requireMarkDecisions(t, &live, "the live step", planted, mark)

	reads := map[uint64]*testnats.RecordedAnswers{}
	for _, seq := range []uint64{planted, mark} {
		reads[seq] = running.proxy.RecordAnswers(notificationsGet, fmt.Sprintf(`{"seq":%d}`, seq))
	}
	m := w.heads.ContextOf(moved, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
	m.RegisterTransfer(listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: start}, "notifications.>")
	w.awaitRegistered(t, m)
	want := map[uint64][]byte{mark: []byte("NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + publicationID(2) + "\r\n\r\n")}
	want[planted], err = w.ops.Leader(bus.Stream).StoredHeaderBlock(testnats.Context(t), bus.Stream, planted)
	if empty := bytes.Index(want[planted], []byte("\r\n\r\n")); err != nil || empty < 0 || !bytes.Contains(want[planted][empty:], []byte(native.HeaderNatsStream+": "+markHeld)) {
		t.Fatalf("the planted answer at %d is stored with the block %q, %v; want the answer's four headers past its empty line", planted, want[planted], err)
	}
	for seq, what := range map[uint64]string{planted: "the planted answer", mark: "the owner's mark"} {
		answers := reads[seq].Answers()
		if len(answers) == 0 {
			t.Errorf("the backfill: %s at %d is read no header block at the leader, want its stored block read again", what, seq)
			continue
		}
		var got struct {
			Message struct {
				Header []byte `json:"hdrs"`
			} `json:"message"`
		}
		if err := json.Unmarshal(answers[len(answers)-1].Data, &got); err != nil {
			t.Fatalf("the backfill: the leader's answer for %s at %d: %v", what, seq, err)
		}
		if !bytes.Equal(got.Message.Header, want[seq]) {
			t.Errorf("the backfill: %s at %d is read with the block %q, want %q as the stream stores it", what, seq, got.Message.Header, want[seq])
		}
	}
	if got := w.mailboxCopies(t, m); len(got) != 0 {
		t.Errorf("the backfill copies %d sources into the moved session's mailbox, want none: it copies no mark source", len(got))
	}

	last := w.directMail(t, sid)
	w.awaitMailboxCopies(t, c, 2)
	w.awaitCheckpoint(t, 0, last)
	running.drained(t)
	fanouttest.RestoreMailbox(t, w.ops, snap, "block-mailboxes-restored")
	var rebuilt decisions
	successor := w.marksConfig("arm-b")
	successor.OnDecided = rebuilt.take
	b, _ := w.startArm(t, 1, successor)
	testwait.Until(t, "the successor to rebuild the owner and run the router", func() (bool, bool) {
		ready := b.Routing() && len(b.Owned()) == 1
		return ready, ready
	})
	requireMarkDecisions(t, &rebuilt, "the rebuild", planted, mark)
}
