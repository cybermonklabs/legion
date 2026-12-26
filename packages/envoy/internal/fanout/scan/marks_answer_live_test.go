//go:build natslive

package scan_test

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// switchHold is a session hold a test sets and clears: it holds every session's sources from at on
// while set.
type switchHold struct {
	mu sync.Mutex
	at *protocol.Position
}

func (h *switchHold) set(at *protocol.Position) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at = at
}

func (h *switchHold) HoldPosition(string) (protocol.Position, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.at == nil {
		return protocol.Position{}, false
	}
	return *h.at, true
}

// While the session hold holds a source of the session below P, the mark's record is written at
// once and the partition goes on storing another session's copies, but the answer waits; once the
// hold clears, one answer names the last copy below P.
func TestTheAnswerWaitsForTheHeldWritesBelowTheMark(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid, other := w.sessionIn(t, "ses_held", 0), w.sessionIn(t, "ses_other", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	o := w.owned(t, other, ctxN(1), 1)
	hold := &switchHold{}
	cfg := marksOn()
	cfg.Holds = hold
	w.startMarked(t, w.marksConfig("fanout-a", cfg))
	held := w.directMail(t, sid)
	hold.set(&protocol.Position{StreamID: w.notifications, Seq: held})
	last := w.awaitMailboxCopies(t, c, 1)[0].Sequence
	id, _ := w.mark(t, sid, 1, 1)
	w.awaitRecord(t, sid, 1)
	w.directMail(t, other)
	w.awaitMailboxCopies(t, o, 1)
	w.requireNoAnswer(t, "while the hold holds a source below P", sid, id, 2*time.Second)
	hold.set(nil)
	answer := w.awaitAnswer(t, sid, id)
	want := []native.MarkAppliedContext{{Context: c.Ctx, LastBelowP: last}}
	if answer.Applied == nil || !slices.Equal(answer.Applied.Contexts, want) {
		t.Fatalf("once the hold cleared the mark is answered %+v (applied %+v), want applied with %+v", answer, answer.Applied, want)
	}
}

// After a takeover the new owner has stored no copy of its own, so a mark's answer names each
// context's newest copy below P that ENVOY_MAILBOXES' leader holds; while that read fails, no answer
// goes, and the owner's retry is answered once it reads. With part (2) bound as the service binds
// it, an owner that crashed with a mark's record unwritten kept its checkpoint below P with later
// copies stored, so the restart replays P and its answer walks back past those copies to each
// context's last copy below P.
func TestTheAnswerNamesTheLastCopyAfterATakeover(t *testing.T) {
	t.Parallel()
	// lastCopies is each context's copy at index i of its mailbox, once it holds one there, as the
	// answer names them.
	lastCopies := func(t *testing.T, w *marksWorld, i int, cs ...*fanouttest.HeadContext) []native.MarkAppliedContext {
		t.Helper()
		var want []native.MarkAppliedContext
		for _, c := range cs {
			seq := testwait.Until(t, "copy "+strconv.Itoa(i)+" in "+c.SID+"/"+c.Ctx+"'s mailbox", func() (uint64, bool) {
				copies := w.mailboxCopies(t, c)
				if len(copies) <= i {
					return 0, false
				}
				return copies[i].Sequence, true
			})
			want = append(want, native.MarkAppliedContext{Context: c.Ctx, LastBelowP: seq})
		}
		slices.SortFunc(want, func(x, y native.MarkAppliedContext) int { return strings.Compare(x.Context, y.Context) })
		return want
	}

	t.Run("a takeover", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_takeover_answer", 0)
		c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		w.directMail(t, sid)
		second := w.directMail(t, sid)
		want := lastCopies(t, w, 1, c1, c2)
		w.awaitCheckpoint(t, 0, second)
		a.crash()
		b, proxy := w.startVia(t, w.marksConfig("fanout-b", marksOn()), nil)
		awaitGate(t, b)
		refused := proxy.RefuseRequests("$JS.API.STREAM.MSG.GET."+native.MailboxStream, "")
		id, _ := w.mark(t, sid, 1, 1)
		w.awaitRecord(t, sid, 1)
		w.requireNoAnswer(t, "while the mailbox read fails", sid, id, 2*time.Second)
		refused.Release()
		answer := w.markAnswered(t, sid, 1, 1)
		if answer.Applied == nil || !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("after the takeover the retry is answered %+v (applied %+v), want applied with %+v", answer, answer.Applied, want)
		}
	})

	t.Run("a restart's replay at P, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_replay_answer", 0)
		c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
		id, at := w.crashedHeldBelow(t, "fanout-a", 1, 1, 2, c1, c2)
		want := lastCopies(t, w, 1, c1, c2)
		w.startHoldingReplay(t, "fanout-a", sid)()
		if answer := w.requireReplayed(t, sid, id, 1, at); !slices.Equal(answer.Applied.Contexts, want) {
			t.Fatalf("the replay at P is answered %+v, want applied with each context's last copy below P %+v", answer.Applied, want)
		}
	})
}

// The answer's handled is the position the partition's positions reader holds: a reader that lags
// gives a lower one, never a higher, and a position of another ENVOY_MAILBOXES than the checkpoint's
// gives 0.
func TestTheAnswerNeverRunsAheadOfTheHandledPosition(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_handled_answer", 0)
	c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	for range 3 {
		w.directMail(t, sid)
	}
	copies1 := w.awaitMailboxCopies(t, c1, 3)
	copies2 := w.awaitMailboxCopies(t, c2, 3)
	mailboxes := w.streamIdentity(t, native.MailboxStream)
	handled := copies1[1].Sequence
	fanouttest.NewPositionWriter(t, w.ops, sid, c1.Ctx, mailbox(t, c1), mailboxes, w.notifications).Write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 2, handled, w.notifications, 2
	})
	fanouttest.NewPositionWriter(t, w.ops, sid, c2.Ctx, mailbox(t, c2), "ANOTHER_MAILBOXES", w.notifications).Write(t, func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 3, copies2[2].Sequence, w.notifications, 3
	})
	testwait.Until(t, "an answer naming the handled position the reader took", func() (native.MarkAnswer, bool) {
		answer := w.markAnswered(t, sid, 1, 1)
		if answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		for _, c := range answer.Applied.Contexts {
			switch c.Context {
			case c1.Ctx:
				if c.Handled > handled {
					t.Fatalf("the answer names handled %d for %s, ahead of the position %d its library wrote", c.Handled, c.Context, handled)
				}
			case c2.Ctx:
				if c.Handled != 0 {
					t.Fatalf("the answer names handled %d for %s, whose position names another ENVOY_MAILBOXES; want 0", c.Handled, c.Context)
				}
			}
		}
		i := slices.IndexFunc(answer.Applied.Contexts, func(c native.MarkAppliedContext) bool { return c.Context == c1.Ctx })
		return answer, i >= 0 && answer.Applied.Contexts[i].Handled == handled
	})
}

// A mark applied before a takeover stands: the new owner holds the session's view from its copy,
// and answers the owner's retry of the same N from the record, writing nothing new. The new owner
// replays the mark, which the old owner's checkpoint did not pass, while its start guard's first
// probe has no answer yet; the replay waits for the probe and is answered from the record too,
// never refused: off.
func TestAMarkAppliedBeforeATakeoverStands(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_stands", 0)
	w.owned(t, sid, ctxN(1), 1)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.CheckpointEvery = time.Hour
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	id, seq := w.mark(t, sid, 1, 1)
	w.awaitAnswer(t, sid, id)
	rec, revision, _ := w.record(t, sid)
	if at := w.checkpoint(t, 0); at >= seq {
		t.Fatalf("the old owner's checkpoint is at %d before its crash, want it below the mark at %d", at, seq)
	}
	a.crash()
	var probe *testnats.Withheld
	b, _ := w.startVia(t, w.marksConfig("fanout-b", marksOn()), func(proxy *testnats.Proxy) {
		probe = proxy.Withhold("$JS.API.STREAM.INFO.KV_"+native.MarksBucket, "")
	})
	testwait.Until(t, "the new owner's replay of the mark while its start guard's probe is withheld", func() (struct{}, bool) {
		_, pending := b.MarkView(sid).(protocol.PendingView)
		return struct{}{}, pending || len(w.answersTo(t, sid, id)) > 1
	})
	probe.Release()
	awaitGate(t, b)
	testwait.Until(t, "the new owner's standing view of N 1 after the replay", func() (protocol.MarkView, bool) {
		v, ok := b.MarkView(sid).(protocol.Standing)
		return b.MarkView(sid), ok && v.Record.N == 1 && v.Record.Version == rec.Version
	})
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the retry after the takeover is answered %+v, want applied", answer)
	}
	if _, now, ok := w.record(t, sid); !ok || now != revision {
		t.Errorf("after the retry the record is at revision %d (found %t), want it unchanged at %d", now, ok, revision)
	}
	for _, answer := range w.answersTo(t, sid, id) {
		if answer.Applied == nil {
			t.Errorf("after the new owner replayed the mark, it is answered %+v, want every answer applied", answer)
		}
	}
}

// A mark applied before a takeover stands where the old owner's checkpoint passed its source, so
// the new owner has no replay of it and learns it only from the store: once the new owner has
// decided the session's view, the view stands at the record's N and version, and the owner's retry
// of the same N is answered applied from the record, writing nothing new.
func TestAMarkCommittedBeforeATakeoverStands(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_committed", 0)
	w.owned(t, sid, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	id, seq := w.mark(t, sid, 1, 1)
	w.awaitAnswer(t, sid, id)
	rec, revision, _ := w.record(t, sid)
	w.awaitCheckpoint(t, 0, seq)
	a.crash()
	b, _ := w.startVia(t, w.marksConfig("fanout-b", marksOn()), nil)
	awaitGate(t, b)
	view := testwait.Until(t, "the new owner to decide its view of the session", func() (protocol.MarkView, bool) {
		v := b.MarkView(sid)
		_, pending := v.(protocol.PendingView)
		return v, !pending
	})
	if v, ok := view.(protocol.Standing); !ok || v.Record.N != 1 || v.Record.Version != rec.Version {
		t.Fatalf("the new owner, whose checkpoint is past the mark at %d, holds %+v for the session, want its standing record of N 1 at version %d", seq, view, rec.Version)
	}
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the retry after the takeover is answered %+v, want applied", answer)
	}
	if _, now, ok := w.record(t, sid); !ok || now != revision {
		t.Errorf("after the retry the record is at revision %d (found %t), want it unchanged at %d", now, ok, revision)
	}
}

// fillMarks fills envoy_session_marks with filler keys, as the operator, until its byte limit
// refuses one byte more, and returns the filler's sequences.
func (w *marksWorld) fillMarks(t *testing.T) []uint64 {
	t.Helper()
	var seqs []uint64
	js := w.ops.JetStream("KV_" + native.MarksBucket)
	for n, size := 0, 0; size < 3; size++ {
		for ; ; n++ {
			ack, err := js.Publish(testnats.Context(t), "$KV."+native.MarksBucket+".filler."+strconv.Itoa(n), make([]byte, []int{1 << 10, 64, 1}[size]))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler in %s: %v", native.MarksBucket, err)
				}
				break
			}
			seqs = append(seqs, ack.Sequence)
		}
	}
	return seqs
}

// freeMarks deletes the filler at seqs from envoy_session_marks, as the operator.
func (w *marksWorld) freeMarks(t *testing.T, seqs []uint64) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	s, err := w.ops.JetStream(stream).Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	for _, seq := range seqs {
		if err := s.DeleteMsg(testnats.Context(t), seq); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", stream, seq, err)
		}
	}
}

// A record write refused for room answers refused: full: the copy is written back, here a purge of
// the create's copy, which carried no prior, the session's view is set back, no refused mark is
// written later in the background, and the partition goes on: another session's copy is stored.
func TestARefusedRecordWriteAnswersFull(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid, other := w.sessionIn(t, "ses_full", 0), w.sessionIn(t, "ses_full_other", 0)
	w.owned(t, sid, ctxN(1), 1)
	o := w.owned(t, other, ctxN(1), 1)
	p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	filler := w.fillMarks(t)
	id, _ := w.mark(t, sid, 1, 1)
	answer := w.awaitAnswer(t, sid, id)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the mark over a full %s is answered %+v, want refused: full", native.MarksBucket, answer)
	}
	if c, ok := w.copyOf(t, sid); ok {
		t.Errorf("after the refusal the session's copy holds %+v, want it written back to none", c)
	}
	if v := p.MarkView(sid); v != nil {
		t.Errorf("after the refusal the session's view is %+v, want none", v)
	}
	w.directMail(t, other)
	w.awaitMailboxCopies(t, o, 1)
	w.freeMarks(t, filler)
	time.Sleep(2 * time.Second)
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("once room came back the refused mark's record %+v stands, want none: no refused mark is written in the background", rec)
	}
}

// A create over a tombstone that a record write refuses for room writes the copy back to that
// tombstone at its own version, so a late mark of the older binding is still answered ended by it.
func TestARefusedCreateOverATombstoneRestoresIt(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_tombstone", 0)
	w.owned(t, sid, ctxN(1), 2)
	tombstone := native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 3,
		DeletedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), Version: 4, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
	value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &tombstone})
	if err != nil {
		t.Fatalf("encode the tombstone: %v", err)
	}
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, value)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	w.fillMarks(t)
	id, _ := w.mark(t, sid, 2, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the create over the tombstone is answered %+v, want refused: full", answer)
	}
	if c, ok := w.copyOf(t, sid); !ok || c.Tombstone == nil || *c.Tombstone != tombstone || c.Record != nil {
		t.Fatalf("after the refusal the copy holds %+v (found %t), want the older tombstone %+v standing again", c, ok, tombstone)
	}
	late, _ := w.mark(t, sid, 1, 2)
	answer := w.awaitAnswer(t, sid, late)
	if answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 3 {
		t.Fatalf("the late mark of the older binding is answered %+v, want ended by the tombstone's (a) at N 3", answer)
	}
}

// A mark refused full, then its owner's end (a) of that N put, then the owner's republish of the N
// under a new publication id: answered ended by that end, with no record written.
func TestAReplayedRefusedMarkIsAnsweredEndedWhileItsEndStands(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_replayed", 0)
	w.owned(t, sid, ctxN(1), 1)
	owner := fanouttest.NewOwner(t, w.rig, 2, fanouttest.OwnerOptions{})
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	w.fillMarks(t)
	id, _ := w.mark(t, sid, 1, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the mark is answered %+v, want refused: full", answer)
	}
	if _, err := owner.End(within(t, 10*time.Second), sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of N 1: %v", err)
	}
	again, _ := w.mark(t, sid, 1, 1)
	answer := w.awaitAnswer(t, sid, again)
	if answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
		t.Fatalf("the republished mark is answered %+v, want ended by the end (a) at N 1", answer)
	}
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("a record %+v stands, want none", rec)
	}
}
