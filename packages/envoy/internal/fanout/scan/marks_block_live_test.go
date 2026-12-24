//go:build natslive

// The reader rule's real-server cases for a mark source: what the core decides a mark source on is
// its raw header block as ENVOY_NOTIFICATIONS' leader stores it, in a live step, a moved session's
// backfill and a rebuild, so a direct get's answer aimed at a mark subject, whose decoded header
// can show the owner's Nats-Msg-Id alone, applies nothing; and the owner's own mark, published
// through its account's service import, is stored with that one header and applies.

package scan_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// markHeld is the stream of the tests' own beside ENVOY_NOTIFICATIONS that holds each message a
// direct get's answer aimed at a mark subject carries.
const markHeld = "MARK_HELD"

// notificationsGet is the stream message get of ENVOY_NOTIFICATIONS by which a reader reads a mark
// source's stored header block again.
const notificationsGet = "$JS.API.STREAM.MSG.GET." + bus.Stream

// A planted header block, as a raw HPUB stores it in markHeld for a mark whose publication id is
// id: the owner's one header alone; that header, an empty line and a header past it; or that header
// and lines of bare LFs, which nats.go reads as line ends and so as an empty line.
func ownerBlock(id string) string {
	return "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\r\n"
}

func pastEmptyLine(id string) string {
	return "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\r\nX-Planted: 1\r\n\r\n"
}

func bareLFLines(id string) string {
	return "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\n\n\n\r\n"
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

// publicationID is the n-th publication id of a test's planted marks.
func publicationID(n int) string { return fmt.Sprintf("%032x", 0xa000+n) }

// plantMark stores on sid's mark subject the answer to a direct get, aimed there, of a message that a
// raw HPUB stored in markHeld on a subject of its own, the n-th, with block as its header block and
// the mark of sid at 1 naming id as its body; noHeaders has the get ask its answer with no header
// (no_hdr). It returns the answer's sequence in ENVOY_NOTIFICATIONS.
func (w *world) plantMark(t *testing.T, sid, id, block string, n int, noHeaders bool) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	if _, err := w.ops.JetStream(bus.Stream).CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: markHeld, Subjects: []string{"mark.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", markHeld, err)
	}
	held := fmt.Sprintf("mark.held.%d", n)
	body := markBody(t, sid, id, 1)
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
	get, request := "$JS.API.DIRECT.GET."+markHeld+"."+held, []byte(nil)
	if noHeaders {
		get, request = "$JS.API.DIRECT.GET."+markHeld, []byte(`{"last_by_subj":"`+held+`","no_hdr":true}`)
	}
	return until(t, bus.Stream+" to store the answer aimed at "+subject, func() {
		if err := w.ops.Conn(bus.Stream).PublishRequest(get, subject, request); err != nil {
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
	return testwait.Until(t, what+": the decision of the source at "+fmt.Sprint(seq), func() (scan.Decision, bool) {
		got := d.of(seq)
		if len(got) == 0 {
			return scan.Decision{}, false
		}
		return got[0], true
	})
}

// requireReadWithBlock fails the test unless the mark source at seq reached the core with its
// stored header block: the core decided its mark with no refusal of the reader rule.
func requireReadWithBlock(t *testing.T, d *decisions, what string, seq uint64) {
	t.Helper()
	if got := decidedAt(t, d, what, seq); got.Family != protocol.ClassMark || got.Decision != scan.DecisionNone || got.Reason != "" {
		t.Errorf("%s: the owner's mark at %d is decided %+v, want its mark with no refusal: the core read its stored block", what, seq, got)
	}
}

// requireWithheld fails the test unless the core withheld the mark source at seq by the reader rule.
func requireWithheld(t *testing.T, d *decisions, what string, seq uint64) {
	t.Helper()
	if got := decidedAt(t, d, what, seq); got.Family != protocol.ClassMark || got.Decision != scan.DecisionNone || !strings.Contains(got.Reason, "mark source") {
		t.Errorf("%s: the planted answer at %d is decided %+v, want it withheld as no owner's mark", what, seq, got)
	}
}

// answeredWithin is fan-out's answer to sid's mark of publication id id, waited for at most d;
// false where none came.
func (w *marksWorld) answeredWithin(t *testing.T, sid, id string, d time.Duration) (native.MarkAnswer, bool) {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		if a, _, ok := w.answerTo(t, sid, id); ok || time.Now().After(deadline) {
			return a, ok
		}
	}
}

// storedBlock is the stored header block that answer, a stream message get's answer, carries.
func storedBlock(t *testing.T, answer testnats.Answer) []byte {
	t.Helper()
	var got struct {
		Message struct {
			Header []byte `json:"hdrs"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		t.Fatalf("a stream message get's answer %q: %v", answer.Data, err)
	}
	return got.Message.Header
}

// In each arm's path that decides a source, the live step, a moved session's backfill and a
// rebuild, a mark source reaches the core with its raw header block as ENVOY_NOTIFICATIONS' leader
// stores it: the owner's mark is decided its mark and applied, and a direct get's answer aimed at
// the session's mark subject, whose stored block hides the answer's four headers past a planted
// empty line, is withheld. The backfill of a moved session following notifications.> reads both
// sources' blocks again at the leader; the core copies neither.
func TestEveryArmReadsAMarkSourcesBlock(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid, moved := w.sessionIn(t, "ses_block", 0), w.sessionIn(t, "ses_moved", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	var live decisions
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.OnDecided = live.take
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	w.awaitRegistered(t, c)
	snap, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatalf("snapshot %s before the marks: %v", native.MailboxStream, err)
	}
	start := w.directMail(t, sid)
	plantedID := publicationID(1)
	planted := w.plantMark(t, sid, plantedID, pastEmptyLine(plantedID), 1, false)
	id, mark := w.mark(t, sid, 1, 1)

	requireWithheld(t, &live, "the live step", planted)
	requireReadWithBlock(t, &live, "the live step", mark)
	if answer, ok := w.answeredWithin(t, sid, id, 10*time.Second); !ok || answer.Applied == nil {
		t.Errorf("the live step: the owner's mark is answered %+v (answered %t), want applied", answer, ok)
	}
	w.requireNoAnswer(t, "the live step's planted answer", sid, plantedID, time.Second)

	reads := map[uint64]*testnats.RecordedAnswers{}
	for _, seq := range []uint64{planted, mark} {
		reads[seq] = a.proxy.RecordAnswers(notificationsGet, fmt.Sprintf(`{"seq":%d}`, seq))
	}
	m := w.heads.ContextOf(moved, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
	m.RegisterTransfer(listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: start}, "notifications.>")
	w.awaitRegistered(t, m)
	want := map[uint64][]byte{mark: []byte(ownerBlock(id))}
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
		if got := storedBlock(t, answers[len(answers)-1]); !bytes.Equal(got, want[seq]) {
			t.Errorf("the backfill: %s at %d is read with the block %q, want %q as the stream stores it", what, seq, got, want[seq])
		}
	}
	if got := w.mailboxCopies(t, m); len(got) != 0 {
		t.Errorf("the backfill copies %d sources into the moved session's mailbox, want none: it copies no mark source", len(got))
	}

	last := w.directMail(t, sid)
	w.awaitMailboxCopies(t, c, 2)
	w.awaitCheckpoint(t, 0, last)
	a.stop()
	fanouttest.RestoreMailbox(t, w.ops, snap, "block-mailboxes-restored")
	var rebuilt decisions
	successor := w.marksConfig("fanout-b", marksOn())
	successor.OnDecided = rebuilt.take
	w.startPartition(t, 1, successor, 0)
	requireWithheld(t, &rebuilt, "the rebuild", planted)
	requireReadWithBlock(t, &rebuilt, "the rebuild", mark)
}

// A direct get's answer aimed at a mark subject applies nothing and is answered nothing, however its
// stored block shows the owner's Nats-Msg-Id to nats.go: an answer that carries the four headers of a
// direct get's answer; one whose stored block hides them past a planted empty line; one padded with
// bare-LF lines, which nats.go reads as an empty line before them; one a no_hdr direct get stored
// with no header; and neither does the owner's mark whose Nats-Msg-Id is not its publication_id, or
// one it publishes with Nats-Expected-Stream beside its Nats-Msg-Id. The owner's mark of another
// session meanwhile applies.
func TestAMarkSourceFromADirectGetIsWithheld(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	rows := []struct {
		name  string
		store func(sid, id string) uint64
	}{
		{"a direct get's answer", func(sid, id string) uint64 { return w.plantMark(t, sid, id, ownerBlock(id), 1, false) }},
		{"an answer whose block hides the four headers past an empty line", func(sid, id string) uint64 {
			return w.plantMark(t, sid, id, pastEmptyLine(id), 2, false)
		}},
		{"an answer padded with bare-LF lines", func(sid, id string) uint64 { return w.plantMark(t, sid, id, bareLFLines(id), 3, false) }},
		{"a no_hdr direct get's answer", func(sid, id string) uint64 { return w.plantMark(t, sid, id, ownerBlock(id), 4, true) }},
		{"a Nats-Msg-Id that is not the publication_id", func(sid, id string) uint64 {
			return w.markWith(t, sid, publicationID(99), markBody(t, sid, id, 1))
		}},
		{"a Nats-Expected-Stream beside the Nats-Msg-Id", func(sid, id string) uint64 {
			subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
			if err != nil {
				t.Fatal(err)
			}
			return w.publish(t, w.owner, &natsgo.Msg{Subject: subject, Data: markBody(t, sid, id, 1), Header: natsgo.Header{
				jetstream.MsgIDHeader: []string{id}, jetstream.ExpectedStreamHeader: []string{bus.Stream},
			}})
		}},
	}
	sessions := make([]string, len(rows))
	var registered []*fanouttest.HeadContext
	for i := range rows {
		sessions[i] = w.sessionIn(t, fmt.Sprintf("ses_withheld_%d", i), 0)
		registered = append(registered, w.owned(t, sessions[i], ctxN(1), 1))
	}
	other := w.sessionIn(t, "ses_applied", 0)
	registered = append(registered, w.owned(t, other, ctxN(1), 1))
	var got decisions
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.OnDecided = got.take
	w.startMarked(t, cfg)
	for _, c := range registered {
		w.awaitRegistered(t, c)
	}

	seqs := make([]uint64, len(rows))
	for i, row := range rows {
		seqs[i] = row.store(sessions[i], publicationID(i+1))
	}
	id, _ := w.mark(t, other, 1, 1)
	if answer := w.awaitAnswer(t, other, id); answer.Applied == nil {
		t.Fatalf("the owner's mark of another session is answered %+v, want applied", answer)
	}
	for i, row := range rows {
		requireWithheld(t, &got, row.name, seqs[i])
	}
	time.Sleep(time.Second)
	for i, row := range rows {
		sid := sessions[i]
		for _, m := range w.lane(t) {
			if a := m.msg.MarkAnswer; a != nil && a.Session == sid {
				t.Errorf("%s: fan-out answered it %+v, want no answer", row.name, *a)
			}
		}
		if rec, _, ok := w.record(t, sid); ok {
			t.Errorf("%s: the record %+v stands, want none", row.name, rec)
		}
		if c, ok := w.copyOf(t, sid); ok {
			t.Errorf("%s: the copy %+v stands, want none", row.name, c)
		}
	}
}

// The owner's mark crosses its account's same-name service import into the account of
// ENVOY_NOTIFICATIONS, which stamps Nats-Request-Info on it, and the stream stores it with the
// owner's Nats-Msg-Id as its one header, since JetStream removes that stamp: the reader rule
// admits that block, and the mark applies.
func TestAMarkThroughTheServiceImportApplies(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_imported", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	w.awaitRegistered(t, c)
	id, seq := w.mark(t, sid, 1, 1)
	block, err := w.ops.Leader(bus.Stream).StoredHeaderBlock(testnats.Context(t), bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the mark's stored header block at %d: %v", seq, err)
	}
	if want := ownerBlock(id); string(block) != want {
		t.Errorf("the owner's mark crossed the service import and is stored with the block %q, want %q", block, want)
	}
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the owner's mark is answered %+v, want applied", answer)
	}
	if rec := w.awaitRecord(t, sid, 1); rec.PublicationID != id || rec.Source.Seq != seq {
		t.Errorf("the record is %+v, want the mark %s at %d", rec, id, seq)
	}
}
