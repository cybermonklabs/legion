//go:build natslive

// The header rules of the end keys: an owner's end key applies only where its stored header block
// is the owner's one fresh Nats-Msg-Id, and an operator's .op key only where its block is the
// compare-and-set's Nats-Expected-Last-Subject-Sequence alone, so a direct get's answer aimed at an
// end key, with its headers, with a planted empty line or with none, applies nothing and is deleted
// at its keep.

package scan_test

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// endHeld is the tests' stream beside envoy_session_ends that holds each message a direct get's
// answer aimed at an end key carries.
const endHeld = "END_HELD"

// endsStream is envoy_session_ends' stream.
const endsStream = "KV_" + native.EndsBucket

// endKeysKeep is EndKeyKeep in these tests.
const endKeysKeep = 6 * time.Second

// plantEndAnswer stores at end key key the answer to a direct get, aimed there, of a message that a
// raw HPUB stored in endHeld on a subject of its own, the n-th, with block as its header block and
// end as its body; noHeaders has the get ask its answer with no header (no_hdr). It returns the
// answer's sequence in envoy_session_ends.
func (w *marksWorld) plantEndAnswer(t *testing.T, key, block string, end native.MarkEnd, n int, noHeaders bool) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	if _, err := w.ops.JetStream(endsStream).CreateOrUpdateStream(ctx, jetstream.StreamConfig{Name: endHeld, Subjects: []string{"end.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", endHeld, err)
	}
	held := fmt.Sprintf("end.held.%d", n)
	body, err := native.EncodeMarkEnd(end)
	if err != nil {
		t.Fatal(err)
	}
	until(t, endHeld+" to store the message planted on "+held, func() {
		testnats.PublishHeaderBlock(t, w.rig.Servers[0].URL(), w.rig.OperatorSeed(endsStream), held, []byte(block), body)
	}, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(endsStream).LastBySubject(ctx, endHeld, held)
		return msg, err == nil && bytes.Equal(msg.Data, body)
	})
	subject := "$KV." + native.EndsBucket + "." + key
	get, request := "$JS.API.DIRECT.GET."+endHeld+"."+held, []byte(nil)
	if noHeaders {
		get, request = "$JS.API.DIRECT.GET."+endHeld, []byte(`{"last_by_subj":"`+held+`","no_hdr":true}`)
	}
	return until(t, endsStream+" to store the answer aimed at "+subject, func() {
		if err := w.ops.Conn(endsStream).PublishRequest(get, subject, request); err != nil {
			t.Fatalf("aim a direct get of %s at %s: %v", held, subject, err)
		}
	}, func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(endsStream).LastBySubject(ctx, endsStream, subject)
		return msg, err == nil && bytes.Equal(msg.Data, body)
	}).Sequence
}

// endKeyStands reports whether envoy_session_ends holds a message at seq, read at its leader.
func (w *marksWorld) endKeyStands(t *testing.T, seq uint64) bool {
	t.Helper()
	_, err := w.ops.Leader(endsStream).MessageAt(testnats.Context(t), endsStream, seq)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("read %s at %d: %v", endsStream, seq, err)
	}
	return err == nil
}

// awaitEndKeyGone waits until envoy_session_ends holds no message at seq.
func (w *marksWorld) awaitEndKeyGone(t *testing.T, what string, seq uint64) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		stands := w.endKeyStands(t, seq)
		return stands, !stands
	})
}

// requireStanding fails the test unless sid's record stands at n.
func (w *marksWorld) requireStanding(t *testing.T, what, sid string, n uint64) {
	t.Helper()
	if rec, _, ok := w.record(t, sid); !ok || rec.Ended != nil || rec.N != n {
		t.Errorf("%s: the record of %s is %+v (found %t), want it standing at N %d", what, sid, rec, ok, n)
	}
}

// endKeysConfig is holder's configuration on the world with marks, EndKeyKeep endKeysKeep.
func (w *marksWorld) endKeysConfig(holder string) scan.Config {
	marks := marksOn()
	marks.EndKeyKeep = endKeysKeep
	return w.marksConfig(holder, marks)
}

// An owner's end key applies only where its stored header block passes the owner's rule: the owner
// stand-in's put with a fresh 32-hex Nats-Msg-Id applies; its put with a Nats-Msg-Id in another
// form is withheld; and a direct get's answer aimed at a marked session's end key, fetched from a
// message whose header holds a random-form Nats-Msg-Id, with the answer's headers, with a planted
// empty line after that header, and with no_hdr, each stored at a sequence of its own, is withheld.
// No withheld key ends its mark, and each is deleted at its keep.
func TestAnOwnerEndKeyAppliesOnlyWhereItsHeadersPass(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sids := map[string]string{}
	for _, row := range []string{"own", "form", "headers", "empty", "nohdr"} {
		sids[row] = w.sessionIn(t, "ses_owner_key_"+row, 0)
		w.owned(t, sids[row], ctxN(len(sids)), 1)
	}
	w.startMarked(t, w.endKeysConfig("fanout-a"))
	for row, sid := range sids {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("%s: the mark is answered %+v, want applied", row, answer)
		}
	}
	end := native.MarkEnd{Kind: native.MarkEndCaseA, N: 1, Actor: fanouttest.OwnerActor, BindingGeneration: 1}
	withheld := map[string]uint64{
		"form":    w.putOwnerEndWith(t, sids["form"], natsgo.Header{jetstream.MsgIDHeader: []string{"ABCDEF0123456789ABCDEF0123456789"}}, end),
		"headers": w.plantEndAnswer(t, ownerEndKey(t, sids["headers"]), ownerBlock(publicationID(7)), end, 1, false),
		"empty":   w.plantEndAnswer(t, ownerEndKey(t, sids["empty"]), pastEmptyLine(publicationID(8)), end, 2, false),
		"nohdr":   w.plantEndAnswer(t, ownerEndKey(t, sids["nohdr"]), ownerBlock(publicationID(9)), end, 3, true),
	}
	w.putOwnerEnd(t, sids["own"], native.MarkEndCaseA, 1, 1)
	if answer := w.awaitEndAnswer(t, sids["own"], ownerEndKey(t, sids["own"])); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the owner's own end is answered %+v, want ended (a) at N 1", answer)
	}
	w.awaitEnded(t, sids["own"], native.MarkEndCaseA, 1)
	for row, seq := range withheld {
		sid := sids[row]
		w.requireNoEndAnswer(t, row, sid, ownerEndKey(t, sid), 0)
		w.requireStanding(t, row, sid, 1)
		w.awaitEndKeyGone(t, row+": the withheld end key's delete at its keep", seq)
		w.requireStanding(t, row+", after its delete", sid, 1)
	}
}

// An operator's .op end key applies only where its stored header block passes the operator's rule:
// the operator stand-in's compare-and-set put at revision 0, and one at a later revision, each
// applies; a direct get's answer holding an end (b), fetched from a message whose header holds
// Nats-Expected-Last-Subject-Sequence: 0 alone, aimed at a marked session's .op key with the
// answer's headers, with a planted empty line right after that header, and with no_hdr, each is
// withheld and the record does not change. A withheld key is deleted EndKeyKeep after its stored
// time, also where fan-out restarts between the withhold and the keep: the new owner finds the key
// again from sequence 1. Where envoy_session_ends is restored between a withhold and its keep, so the
// remembered sequence names another, unanswered key, that key stands until it is answered, and the
// withheld key, found again from sequence 1 under the new identity, is deleted at its own keep.
func TestAnOpEndKeyAppliesOnlyWhereItsHeadersPass(t *testing.T) {
	t.Parallel()
	t.Run("its header block and a restart", opKeysAtTheirHeaders)
	t.Run("a restore between a withhold and its keep", opKeyWithheldAcrossARestore)
}

// opKeysAtTheirHeaders is the operator's own puts beside three direct-get answers, and a restart.
func opKeysAtTheirHeaders(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	sids := map[string]string{}
	for _, row := range []string{"zero", "later", "headers", "empty", "nohdr"} {
		sids[row] = w.sessionIn(t, "ses_op_key_"+row, 0)
		w.owned(t, sids[row], ctxN(len(sids)), 1)
	}
	a := w.activate(t, 0, w.endKeysConfig("fanout-a"), 0)
	awaitGate(t, a.Partition)
	for row, sid := range sids {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("%s: the mark is answered %+v, want applied", row, answer)
		}
	}
	w.putOpEnd(t, sids["zero"], 1, 2)
	if answer := w.awaitEndAnswer(t, sids["zero"], opEndKey(t, sids["zero"])); !endedBy(answer, native.MarkEndCaseB, 2) {
		t.Errorf("the operator's put at revision 0 is answered %+v, want ended (b) at N 2", answer)
	}
	later := sids["later"]
	w.putOpEnd(t, later, 1, 2)
	w.awaitEnded(t, later, native.MarkEndCaseB, 2)
	if answer := w.markAnswered(t, later, 1, 3); answer.Applied == nil {
		t.Fatalf("the re-mark at N 3 is answered %+v, want applied", answer)
	}
	w.putOpEnd(t, later, 1, 4)
	w.awaitEnded(t, later, native.MarkEndCaseB, 4)

	end := native.MarkEnd{Kind: native.MarkEndCaseB, N: 2, Actor: fanouttest.OwnerActor, BindingGeneration: 1}
	block := "NATS/1.0\r\n" + jetstream.ExpectedLastSubjSeqHeader + ": 0\r\n\r\n"
	planted := "NATS/1.0\r\n" + jetstream.ExpectedLastSubjSeqHeader + ": 0\r\n\r\nX-Planted: 1\r\n\r\n"
	withheld := map[string]uint64{
		"headers": w.plantEndAnswer(t, opEndKey(t, sids["headers"]), block, end, 1, false),
		"empty":   w.plantEndAnswer(t, opEndKey(t, sids["empty"]), planted, end, 2, false),
		"nohdr":   w.plantEndAnswer(t, opEndKey(t, sids["nohdr"]), block, end, 3, true),
	}
	for row, seq := range withheld {
		sid := sids[row]
		w.requireNoEndAnswer(t, row, sid, opEndKey(t, sid), 0)
		w.requireStanding(t, row, sid, 1)
		if !w.endKeyStands(t, seq) {
			t.Fatalf("%s: the withheld key at %d is gone before its keep", row, seq)
		}
	}
	a.stop()
	w.startMarked(t, w.endKeysConfig("fanout-b"))
	for row, seq := range withheld {
		w.awaitEndKeyGone(t, row+": the withheld key's delete at its keep after the restart", seq)
		w.requireStanding(t, row+", after its delete", sids[row], 1)
	}
}

// opKeyWithheldAcrossARestore withholds two direct-get answers aimed at .op keys, the second after a
// backup of envoy_session_ends, then restores the stream from that backup under a new identity
// before either key's keep; the owner's end key of a third session then takes the sequence the
// second withheld key held. At the second key's keep its remembered sequence, now that unanswered
// key's under another identity, deletes nothing: the key stands until it is answered. The first
// withheld key, found again from sequence 1 under the new identity, is deleted at its own keep. The
// partition runs on a test clock, so no keep passes while the stream is restored, and the marks store
// adapter reads the new identity only once the clock passes its minute.
func opKeyWithheldAcrossARestore(t *testing.T) {
	w := startMarksWorld(t, fanouttest.Options{})
	first, second, answered := w.sessionIn(t, "ses_op_restore_first", 0), w.sessionIn(t, "ses_op_restore_second", 0), w.sessionIn(t, "ses_op_restore_answered", 0)
	for i, sid := range []string{first, second, answered} {
		w.owned(t, sid, ctxN(i+1), 1)
		w.plantRecord(t, sid, w.standingOf(1))
	}
	fake := clocktest.New(time.Now())
	loop := marksOn()
	loop.EndKeyKeep = endKeysKeep
	loop.EndReaderHooks.CheckEvery = time.Second
	cfg := w.marksConfig("fanout-a", loop)
	cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
	w.startMarked(t, cfg)

	end := native.MarkEnd{Kind: native.MarkEndCaseB, N: 2, Actor: fanouttest.OwnerActor, BindingGeneration: 1}
	block := "NATS/1.0\r\n" + jetstream.ExpectedLastSubjSeqHeader + ": 0\r\n\r\n"
	firstSeq := w.plantEndAnswer(t, opEndKey(t, first), block, end, 1, false)
	snap := fanouttest.SnapshotBucket(t, w.ops, native.EndsBucket)
	secondSeq := w.plantEndAnswer(t, opEndKey(t, second), block, end, 2, false)
	secondAt := w.messageTime(t, endsStream, secondSeq)
	w.requireNoEndAnswer(t, "the withheld direct-get answers", second, opEndKey(t, second), 2*time.Second)
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.EndsBucket, snap, 1, identity, "restore-ends-"+identity)
	key := ownerEndKey(t, answered)
	if seq := w.putOwnerEnd(t, answered, native.MarkEndCaseA, 1, 1); seq != secondSeq {
		t.Fatalf("the owner's end key put after the restore is at %d, want %d, the second withheld key's sequence", seq, secondSeq)
	}
	fake.Set(secondAt.Add(endKeysKeep + time.Second))
	time.Sleep(2 * time.Second)
	if !w.endKeyStands(t, secondSeq) {
		t.Fatalf("past the second withheld key's keep the unanswered end key at its remembered sequence %d is gone", secondSeq)
	}
	w.requireNoEndAnswer(t, "before the marks store adapter reads the new identity", answered, key, 0)

	fake.Advance(2 * time.Minute)
	for deadline := time.Now().Add(15 * time.Second); len(w.endAnswersTo(t, answered, key)) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the end key at the remembered sequence %d is not answered under the new identity", secondSeq)
		}
		fake.Advance(time.Second)
	}
	if !w.endKeyStands(t, secondSeq) {
		t.Errorf("the end key at the remembered sequence %d is gone when its answer comes", secondSeq)
	}
	if answer := w.awaitEndAnswer(t, answered, key); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the end key at the remembered sequence is answered %+v, want ended (a) at N 1", answer)
	}
	for deadline := time.Now().Add(10 * time.Second); w.endKeyStands(t, firstSeq); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the first withheld key at %d stands under the new identity past its keep, want it found again from 1 and deleted", firstSeq)
		}
		fake.Advance(time.Second)
	}
	w.requireStanding(t, "after the found-again key's delete", first, 1)
}

// The end reader reads every end key again when wake-key first reads (CR66): an owner's end key and
// an operator's .op key that passes the header rule, put while wake-key does not read and kept past
// EndKeyKeep, are neither answered nor deleted meanwhile, and both are answered once wake-key reads.
func TestTheEndReaderReadsAgainAtEachReset(t *testing.T) {
	t.Parallel()
	w := startMarksWorldWith(t, fanouttest.Options{}, false)
	own, op := w.sessionIn(t, "ses_cr66_own", 0), w.sessionIn(t, "ses_cr66_op", 0)
	w.owned(t, own, ctxN(1), 1)
	w.owned(t, op, ctxN(2), 1)
	w.plantRecord(t, own, w.standingOf(1))
	w.plantRecord(t, op, w.standingOf(1))
	const keep = 3 * time.Second
	loop := marksOn()
	loop.EndKeyKeep = keep
	p := w.startPartition(t, 0, w.marksConfig("fanout-a", loop), 0)
	ownSeq := w.putOwnerEnd(t, own, native.MarkEndCaseA, 1, 1)
	opSeq := w.putOpEnd(t, op, 1, 2)
	time.Sleep(keep + time.Second)
	if _, on := p.MarksGate().MarksOn(testnats.Context(t)).(scan.On); on {
		t.Fatalf("the marks gate answers On while wake-key does not read")
	}
	for _, k := range []struct {
		sid, key string
		seq      uint64
	}{{own, ownerEndKey(t, own), ownSeq}, {op, opEndKey(t, op), opSeq}} {
		w.requireNoEndAnswer(t, "before wake-key reads", k.sid, k.key, 0)
		if !w.endKeyStands(t, k.seq) {
			t.Fatalf("the end key %s at %d is gone before wake-key reads, want it kept unanswered", k.key, k.seq)
		}
	}
	w.wake = w.plantWakeKey(t)
	awaitGate(t, p)
	if answer := w.awaitEndAnswer(t, own, ownerEndKey(t, own)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("once wake-key reads the owner's end is answered %+v, want ended (a) at N 1", answer)
	}
	if answer := w.awaitEndAnswer(t, op, opEndKey(t, op)); !endedBy(answer, native.MarkEndCaseB, 2) {
		t.Errorf("once wake-key reads the operator's end is answered %+v, want ended (b) at N 2", answer)
	}
}
