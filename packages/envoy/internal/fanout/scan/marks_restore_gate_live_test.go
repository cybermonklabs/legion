//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// identityUnreadable is a marks store that answers the reads of one identity record as a key the
// stream lists and cannot read while unreadable is set.
type identityUnreadable struct {
	scan.MarkStore
	key        string
	unreadable *atomic.Bool
}

func (s identityUnreadable) refuse(key string) error {
	if key == s.key && s.unreadable.Load() {
		return fmt.Errorf("%w: the test reads %s as listed and unreadable", store.ErrKeyUnavailable, key)
	}
	return nil
}

func (s identityUnreadable) ReadFanoutKey(ctx context.Context, key string) (store.FanoutKey, error) {
	if err := s.refuse(key); err != nil {
		return store.FanoutKey{}, err
	}
	return s.MarkStore.ReadFanoutKey(ctx, key)
}

func (s identityUnreadable) ReadMarksKey(ctx context.Context, key string) (store.FanoutKey, error) {
	if err := s.refuse(key); err != nil {
		return store.FanoutKey{}, err
	}
	return s.MarkStore.ReadMarksKey(ctx, key)
}

// awaitGateHeld waits until p's marks gate holds the mark-dependent acts.
func awaitGateHeld(t *testing.T, p *scan.Partition, advance func()) {
	t.Helper()
	testwait.Until(t, "the marks gate to hold", func() (scan.GateAnswer, bool) {
		advance()
		answer := p.MarksGate().MarksOn(testnats.Context(t))
		_, held := answer.(scan.Held)
		return answer, held
	})
}

// endsStepSeesTheGate waits two passes of the ends step (endsIdle, a second), so the step has read
// the gate the test just saw shut and takes no end key the reader delivers.
func endsStepSeesTheGate() { time.Sleep(2 * time.Second) }

// awaitEndAnswerWithin waits up to d for fan-out's answer to sid's end key key, and fails the test
// past it.
func (w *marksWorld) awaitEndAnswerWithin(t *testing.T, sid, key string, d time.Duration) native.EndAnswer {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		if got := w.endAnswersTo(t, sid, key); len(got) > 0 {
			return *got[len(got)-1].msg.EndAnswer
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s on, fan-out has not answered the end key %s", d, key)
		}
	}
}

// An end key put while the partition holds its mark-dependent acts is not taken, and applies once
// that hold ends: while a repair's gate is shut, the end reader reads every end key again once the
// gate opens (also where the repair lost the standing record whose live copy stands: no answer
// before marks-reconciled, then the end answered against the record written forward); while an
// identity record cannot be read, the same once it reads; and while its session is held in
// markheld.<sid>, once a read settles the session. And with envoy_fanout restored alone from a
// backup that lacks a standing mark's copy, the view stands again once the gate opens, so the
// session's contexts are kept past the absence bound.
func TestTheGateOpeningReadsTheEndsAgain(t *testing.T) {
	t.Parallel()
	gateOpeningReadsTheEndsAgain(t, gateRow{name: "an end put while a repair's gate is shut"})
}

func TestTheGateOpeningReadsTheEndsAgainAgainstARecordTheRepairLost(t *testing.T) {
	t.Parallel()
	gateOpeningReadsTheEndsAgain(t, gateRow{name: "an end before marks-reconciled against a record the repair lost", lost: true})
}

// An end, and a mark, sent right after the repair, before the reconcile's next read of the
// identities has shut the gate: the record read answers from the repaired bucket, so neither may act
// on it; each waits for the gate, and decides once the reconcile has written the record forward.
func TestTheGateOpeningReadsTheEndsAgainAgainstARecordTheRepairLostEndRightAfter(t *testing.T) {
	t.Parallel()
	gateOpeningReadsTheEndsAgain(t, gateRow{name: "an end right after the repair, before the gate has read it", lost: true, after: actEnd})
}

func TestTheGateOpeningReadsTheEndsAgainAgainstARecordTheRepairLostMarkRightAfter(t *testing.T) {
	t.Parallel()
	gateOpeningReadsTheEndsAgain(t, gateRow{name: "a mark right after the repair, before the gate has read it", lost: true, after: actMark})
}

// gateRow is an end put while a repair's gate is shut; lost takes the backup before the mark, so
// the repair loses its record; after, where set, is the act sent right after the repair in place of
// the end put once the gate holds.
type gateRow struct {
	name  string
	lost  bool
	after rightAfter
}

// rightAfter is an act sent right after a repair.
type rightAfter int

const (
	actNone rightAfter = iota
	actEnd
	actMark
)

// beforeTheGateReads spans the reconcile's next read of the stores' identities, each five seconds,
// which shuts the gate after a repair.
const beforeTheGateReads = 7 * time.Second

func gateOpeningReadsTheEndsAgain(t *testing.T, row gateRow) {
	t.Run(row.name, func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_gate_end", 0)
		w.owned(t, sid, ctxN(1), 1)
		var snap fanouttest.BucketSnapshot
		if row.lost {
			snap = fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		}
		var armed atomic.Bool
		hold := newSeamHold(t)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid && armed.Load() {
				hold.wait()
			}
		}
		a := w.activate(t, 0, cfg, 0)
		awaitGate(t, a.Partition)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		if !row.lost {
			snap = fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		}

		armed.Store(true)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
		marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
		switch row.after {
		case actEnd:
			w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
			w.requireNoEndAnswer(t, "right after the repair, before the gate has read it", sid, ownerEndKey(t, sid), beforeTheGateReads)
		case actMark:
			id, _ := w.mark(t, sid, 1, 2)
			w.requireNoAnswer(t, "right after the repair, before the gate has read it", sid, id, beforeTheGateReads)
			if rec, _, ok := w.record(t, sid); ok {
				t.Fatalf("right after the repair a record of %s stands in the repaired bucket: %+v", sid, rec)
			}
		}
		hold.await(t, "the reconcile under the new identity to reach the session")
		awaitGateHeld(t, a.Partition, func() {})
		if row.after == actNone {
			endsStepSeesTheGate()
			w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
			w.requireNoEndAnswer(t, "while the gate is shut", sid, ownerEndKey(t, sid), 1500*time.Millisecond)
		}
		if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
			t.Fatalf("marks-reconciled names the new identity before the reconcile settled the session: %+v", m)
		}

		hold.Release()
		w.awaitReconciled(t, a.Partition, marks)
		if row.after == actMark {
			if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
				t.Fatalf("once the gate opened the owner's retry of N 2 is answered %+v, want applied", answer)
			}
			return
		}
		answer := w.awaitEndAnswerWithin(t, sid, ownerEndKey(t, sid), 15*time.Second)
		if !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the gate opened the end is answered %+v, want ended (a) at N 1", answer)
		}
		w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	})
}

func TestTheGateOpeningReadsTheEndsAgainOnceAnIdentityRecordReads(t *testing.T) {
	t.Parallel()
	t.Run("an end put while an identity record cannot be read", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_gate_identity", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		var unreadable atomic.Bool
		fake := clocktest.New(time.Now())
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.Clock = fake
		cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
			return identityUnreadable{MarkStore: s, key: native.MarksIdentityKey, unreadable: &unreadable}
		}
		p := w.startPartition(t, 0, cfg, 0)
		advance := func() { fake.Advance(5 * time.Second) }
		testwait.Until(t, "the marks gate to answer On", func() (scan.GateAnswer, bool) {
			advance()
			answer := p.MarksGate().MarksOn(testnats.Context(t))
			_, on := answer.(scan.On)
			return answer, on
		})
		unreadable.Store(true)
		awaitGateHeld(t, p, advance)
		endsStepSeesTheGate()
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "while marks-identity cannot be read", sid, ownerEndKey(t, sid), 1500*time.Millisecond)

		unreadable.Store(false)
		read := time.Now()
		for {
			advance()
			if rec, _, ok := w.record(t, sid); ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseA && rec.Ended.N == 1 {
				break
			}
			if time.Since(read) > 15*time.Second {
				t.Fatalf("15s after marks-identity read again the end has not applied")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once marks-identity read the end is answered %+v, want ended (a) at N 1", answer)
		}
	})
}

func TestTheGateOpeningReadsTheEndsAgainOnceAHeldSessionSettles(t *testing.T) {
	t.Parallel()
	t.Run("an end put while its session is held in markheld", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_gate_held", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
		var readable atomic.Bool
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
			return unreadableStore{MarkStore: s, copies: map[string]bool{sid: true}, readable: &readable}
		}
		p := w.startPartition(t, 0, cfg, 0)
		testwait.Until(t, "markheld."+sid, func() (bool, bool) {
			_, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
			return ok, ok
		})
		awaitGate(t, p)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "while the session is held", sid, ownerEndKey(t, sid), 1500*time.Millisecond)
		if rec, _, ok := w.record(t, sid); !ok || rec.Ended != nil {
			t.Fatalf("while the session is held its record reads %+v (found %t), want it standing", rec, ok)
		}

		readable.Store(true)
		answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
		if !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the held session settled the end is answered %+v, want ended (a) at N 1", answer)
		}
		w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		if _, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid); ok {
			t.Errorf("markheld.%s stands after its end applied", sid)
		}
	})
}

func TestTheGateOpeningReadsTheEndsAgainWithTheViewsRefilled(t *testing.T) {
	t.Parallel()
	t.Run("the views refilled when the gate opens", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_gate_refill", 0)
		w.owned(t, sid, ctxN(1), 1)
		rec := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, sid, rec)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		w.putCopy(t, sid, native.MarkCopy{Record: &rec})
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)

		fake := clocktest.New(time.Now())
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.Clock, cfg.CheckpointEvery = fake, 100*time.Millisecond
		p, _ := w.startVia(t, cfg, nil)
		testwait.Until(t, "the marks gate to answer On", func() (scan.GateAnswer, bool) {
			fake.Advance(time.Second)
			answer := p.MarksGate().MarksOn(testnats.Context(t))
			_, on := answer.(scan.On)
			return answer, on
		})
		opened := time.Now()
		for {
			if _, standing := p.MarkView(sid).(protocol.Standing); standing {
				break
			}
			if time.Since(opened) > 10*time.Second {
				t.Fatalf("10s after the gate opened the view is %+v, want it standing again from the activation read", p.MarkView(sid))
			}
			time.Sleep(100 * time.Millisecond)
		}
		for moved := time.Duration(0); moved < 3*protocol.AbsenceLimit; moved += 12 * time.Hour {
			fake.Advance(12 * time.Hour)
			time.Sleep(150 * time.Millisecond)
		}
		if requested := w.retirementsOf(t, sid); len(requested) > 0 {
			t.Errorf("past the absence bound the owner requested the retirement of %v, want the marked session's contexts kept", requested)
		}
		if _, standing := p.MarkView(sid).(protocol.Standing); !standing {
			t.Errorf("past the absence bound the view is %+v, want it standing", p.MarkView(sid))
		}
	})
}
