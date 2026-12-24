//go:build natslive

// A new owner's reads of the handled positions and the waiting mail its checkpoint already passed:
// the handled replay below the positions reader's counting start, which a mark's answer and the
// copy ages read, and the oldest waiting copy each marked context's mailbox holds above it.

package scan_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// handledAt is a change of a native position to a handled one of the copy at mailboxSeq of the
// source at sourceSeq of the stream of identity notifications, raising read_seq to sourceSeq.
func handledAt(notifications string, mailboxSeq, sourceSeq uint64) func(*native.NativePosition) {
	return func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, sourceSeq, mailboxSeq, notifications, sourceSeq
	}
}

// positionWriterOf is the writer of c's native position.
func (w *marksWorld) positionWriterOf(t *testing.T, c *fanouttest.HeadContext) *fanouttest.PositionWriter {
	t.Helper()
	return fanouttest.NewPositionWriter(t, w.ops, c.SID, c.Ctx, mailbox(t, c), w.streamIdentity(t, native.MailboxStream), w.notifications)
}

// positionsSeq is partition 0's committed checkpoint's positions reader position, 0 for none.
func (w *marksWorld) positionsSeq(t *testing.T) uint64 {
	t.Helper()
	if c := w.fullCheckpoint(t, 0); c.PositionsSeq != nil {
		return *c.PositionsSeq
	}
	return 0
}

// A takeover answers a mark from handled positions its predecessor's checkpoint passed: owner A
// stores three copies in each of a session's two contexts, the session handles each context to its
// last copy, A counts both receipts and its checkpoint passes both writes, and A stops with no later
// position write. Owner B takes over; the owner stand-in's mark is applied with each context's
// last_below_p and handled equal, so the stand-in freezes; B counts no receipt, refusal or delivery
// again, and its checkpoint's positions position stays where A left it. One more handled write then
// counts one receipt and moves it. Then envoy_session_positions is restored from a snapshot taken
// before that write under a new identity with its recovery record: B's handled positions are
// rebuilt from the restored values, and it counts a receipt only for a handled write past
// restored_through.
func TestATakeoverAnswersAMarkFromPositionsWrittenBeforeItsCheckpoint(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_handled_takeover", 0)
	contexts := []*fanouttest.HeadContext{w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)}
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	for _, c := range contexts {
		w.awaitRegistered(t, c)
	}
	var mail []uint64
	for range 3 {
		mail = append(mail, w.directMail(t, sid))
	}
	writers := make([]*fanouttest.PositionWriter, len(contexts))
	last := make([]uint64, len(contexts))
	var written uint64
	for i, c := range contexts {
		last[i] = w.awaitMailboxCopies(t, c, 3)[2].Sequence
		writers[i] = w.positionWriterOf(t, c)
		written = writers[i].Write(t, handledAt(w.notifications, last[i], mail[2]))
	}
	testwait.Until(t, "A to count both receipts and commit a checkpoint past both writes", func() (uint64, bool) {
		got := w.positionsSeq(t)
		return got, a.Counts().Receipts == 2 && got >= written
	})
	snap := fanouttest.SnapshotBucket(t, w.ops, native.PositionsBucket)
	a.stop()

	fake := clocktest.New(time.Now())
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
	b := w.startMarked(t, cfg)
	before := w.positionsSeq(t)
	owner := fanouttest.NewOwner(t, w.rig, 2, fanouttest.OwnerOptions{AnswerWait: 3 * time.Second, NeverRetry: []uint64{1}})
	answer, err := owner.Suspend(within(t, 15*time.Second), sid, 1, 1)
	want := []native.MarkAppliedContext{{Context: contexts[0].Ctx, LastBelowP: last[0], Handled: last[0]}, {Context: contexts[1].Ctx, LastBelowP: last[1], Handled: last[1]}}
	slices.SortFunc(want, func(x, y native.MarkAppliedContext) int { return compareStrings(x.Context, y.Context) })
	if err != nil || answer.Applied == nil || !slices.Equal(answer.Applied.Contexts, want) {
		t.Errorf("after the takeover the mark is answered %+v (applied %+v), %v; want applied with %+v", answer, answer.Applied, err, want)
	}
	if got := owner.Agent(sid); got != fanouttest.AgentFrozen {
		t.Errorf("the owner holds its agent %s, want frozen: each context is handled to its last copy below P", got)
	}
	if c := b.Counts(); c.Receipts != 0 || c.RefusedReceipts != 0 || c.DeliveredAgain != 0 {
		t.Errorf("B counted %d receipts, %d refused and %d delivered again for the positions its predecessor's checkpoint passed, want none", c.Receipts, c.RefusedReceipts, c.DeliveredAgain)
	}
	for range 5 {
		fake.Advance(200 * time.Millisecond)
		time.Sleep(200 * time.Millisecond)
	}
	if got := w.positionsSeq(t); got != before {
		t.Errorf("B's checkpoint names the positions reader at %d, want %d, unchanged: no position was written", got, before)
	}

	mail = append(mail, w.directMail(t, sid))
	next := w.awaitMailboxCopies(t, contexts[0], 4)[3].Sequence
	moved := writers[0].Write(t, handledAt(w.notifications, next, mail[3]))
	advanceUntil(t, fake, 200*time.Millisecond, "B to count one receipt for the handled write and move its checkpoint", func() (uint64, bool) {
		got := w.positionsSeq(t)
		return got, b.Counts().Receipts == 1 && got >= moved
	})

	link := fanouttest.RestoreBucket(t, w.ops, native.PositionsBucket, snap, 1, "positions-restored", "restore-positions-1")
	advanceUntil(t, fake, 10*time.Second, "B to read the positions bucket under its restored identity", func() (string, bool) {
		c := w.fullCheckpoint(t, 0)
		return c.PositionsStreamID, c.PositionsStreamID == "positions-restored"
	})
	id, _ := w.mark(t, sid, 1, 2)
	restored := w.awaitAnswer(t, sid, id)
	if restored.Applied == nil || len(restored.Applied.Contexts) != 2 {
		t.Fatalf("after the restore the mark is answered %+v, want applied for both contexts", restored)
	}
	for _, c := range restored.Applied.Contexts {
		if want := map[string]uint64{contexts[0].Ctx: last[0], contexts[1].Ctx: last[1]}[c.Context]; c.Handled != want {
			t.Errorf("after the restore the answer names handled %d for %s, want %d, the restored value", c.Handled, c.Context, want)
		}
	}
	receipts := b.Counts().Receipts
	writers[1].Write(t, handledAt(w.notifications, next, mail[3]))
	advanceUntil(t, fake, 200*time.Millisecond, "B to count a receipt for a handled write past restored_through", func() (uint64, bool) {
		got := b.Counts().Receipts
		return got, got == receipts+1
	})
	advanceUntil(t, fake, 200*time.Millisecond, "B's checkpoint to name the positions reader past restored_through", func() (uint64, bool) {
		got := w.positionsSeq(t)
		return got, got > link.RestoredThrough
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// wakeLog takes each marked session's wake the core decides (MarksHooks.MarkWakeDecided).
type wakeLog struct {
	mu  sync.Mutex
	all []protocol.Write
}

func (l *wakeLog) take(w protocol.Write) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, w)
}

// of are the payloads of the wakes decided for sid, in order.
func (l *wakeLog) of(sid string) []protocol.MarkWake {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []protocol.MarkWake
	for _, w := range l.all {
		if w.Session == sid && w.MarkWake != nil {
			out = append(out, *w.MarkWake)
		}
	}
	return out
}

// A restart, and a takeover, keep the age of a marked session's mail waiting below the checkpoint:
// a copy stored and unhandled, the checkpoint past it, the owner stopped with no later write; once
// the new owner's handled replay and its oldest waiting reads have answered, its owner's clock moving
// gives a WakeRewake whose OldestSeq and OldestAt are that copy's mailbox sequence and stored time.
// A session whose copy was handled before the stop gets no wake.
func TestARestartKeepsTheAgeOfMailWaitingBelowItsCheckpoint(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	waiting, handled := w.sessionIn(t, "ses_waiting", 0), w.sessionIn(t, "ses_handled", 0)
	cw, ch := w.owned(t, waiting, ctxN(1), 1), w.owned(t, handled, ctxN(1), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	w.awaitRegistered(t, cw)
	w.awaitRegistered(t, ch)
	for _, sid := range []string{waiting, handled} {
		id, _ := w.mark(t, sid, 1, 1)
		if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	w.directMail(t, waiting)
	handledMail := w.directMail(t, handled)
	copied := w.awaitMailboxCopies(t, cw, 1)[0]
	written := w.positionWriterOf(t, ch).Write(t, handledAt(w.notifications, w.awaitMailboxCopies(t, ch, 1)[0].Sequence, handledMail))
	testwait.Until(t, "A's checkpoint to pass the mail and the handled write", func() (uint64, bool) {
		got := w.positionsSeq(t)
		return got, got >= written && w.checkpoint(t, 0) >= handledMail
	})
	a.stop()

	for _, holder := range []string{"fanout-a", "fanout-b"} {
		fake := clocktest.New(time.Now())
		var wakes wakeLog
		marks := marksOn()
		marks.RewakeInterval = time.Hour
		cfg := w.marksConfig(holder, marks)
		cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
		cfg.MarksHooks.MarkWakeDecided = wakes.take
		p := w.activate(t, 0, cfg, 0)
		what := "a restart"
		if holder != "fanout-a" {
			what = "a takeover"
		}
		wake := advanceUntil(t, fake, time.Minute, what+": the re-wake of "+waiting, func() (protocol.MarkWake, bool) {
			for _, w := range wakes.of(waiting) {
				if w.WakeKind == protocol.WakeRewake {
					return w, true
				}
			}
			return protocol.MarkWake{}, false
		})
		if wake.OldestSeq != copied.Sequence || !wake.OldestAt.Equal(copied.Time) {
			t.Errorf("%s: the re-wake names the oldest copy %d at %s, want the waiting copy %d at %s", what, wake.OldestSeq, wake.OldestAt, copied.Sequence, copied.Time)
		}
		fake.Advance(2 * time.Hour)
		time.Sleep(500 * time.Millisecond)
		if got := wakes.of(handled); len(got) != 0 {
			t.Errorf("%s: %s, whose copy was handled before the stop, is woken %+v, want no wake", what, handled, got)
		}
		p.stop()
	}
}
