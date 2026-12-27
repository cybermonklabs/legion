//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recoverBoth gives both mark stores a new identity in place, as a forced recovery of both that
// lost every copy and record write since the records w planted.
func (w *marksWorld) recoverBoth(t *testing.T) {
	t.Helper()
	for _, bucket := range []string{native.MarksBucket, native.FanoutBucket} {
		identity := id.New()
		fanouttest.Reidentify(t, w.ops, bucket, identity, "recover-"+identity)
	}
}

// startRestored starts partition 0 over the restored records w planted, with its write of
// marks-reconciled held once the reconcile has settled every session, and requires there that each
// of sids' records stands with a copy from itself, ended by nothing while the gate is shut; then it
// lets the gate open.
func (w *marksWorld) startRestored(t *testing.T, sids ...string) *scan.Partition {
	t.Helper()
	hold := newSeamHold(t)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.AtZeroStep = heldReconciled(hold, func() bool { return true })
	p := w.startPartition(t, 0, cfg, 0)
	hold.await(t, "partition 0 to reach its write of marks-reconciled")
	for _, sid := range sids {
		w.requireStanding(t, "while the gate is shut", sid, 1)
		rec, _, _ := w.record(t, sid)
		if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Ended != nil || !sameMark(*c.Record, rec) {
			t.Errorf("while the gate is shut the restored record of %s has the copy %+v (found %t), want a copy of the record %+v", sid, c, ok, rec)
		}
	}
	hold.Release()
	awaitGate(t, p)
	return p
}

// Rule (1) of the spec's Decision 4: after both identities change, the reconcile gives every
// restored standing record with no copy a copy from itself, and once the gate opens the ordinary
// end (c) check ends it by (c) where its binding's contexts all retired by the session's own
// retirement, after or before the mark applied, or, with no context of its binding, where every one
// of its owner's generation-0 contexts did; it stands, counted among the restored untouched records,
// where an owner's requested retirement retired them, by an end (b) or for absence, and where a
// generation-0 context of its owner is live. With heads that keep Lost, which the core reads
// unknown, the check reads them raw at the leader: the own retirement ends the mark by (c) the same.
// So it does while fan-out refuses each new mark off.
func TestDecisionFourRuleOneAtReconcile(t *testing.T) {
	t.Parallel()
	t.Run("after both identities change", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		ownAfter, ownBefore := w.sessionIn(t, "ses_rule1_own_after", 0), w.sessionIn(t, "ses_rule1_own_before", 0)
		endB, absent := w.sessionIn(t, "ses_rule1_end_b", 0), w.sessionIn(t, "ses_rule1_absent", 0)
		gen0Retired, gen0Live := w.sessionIn(t, "ses_rule1_gen0_retired", 0), w.sessionIn(t, "ses_rule1_gen0_live", 0)
		plant := func(sid string) { w.putMarkRecord(t, sid, standingRecord(w.notifications, 1, 1)) }

		c := w.owned(t, ownAfter, ctxN(1), 1)
		plant(ownAfter)
		c.Retire()
		w.owned(t, ownBefore, ctxN(1), 1).Retire()
		plant(ownBefore)
		w.retireByRequest(t, w.owned(t, endB, ctxN(1), 1))
		plant(endB)
		w.retireByRequest(t, w.owned(t, absent, ctxN(1), 1))
		plant(absent)
		w.owned(t, gen0Retired, ctxN(1), 0).Retire()
		plant(gen0Retired)
		w.owned(t, gen0Live, ctxN(1), 0)
		plant(gen0Live)
		w.recoverBoth(t)

		p := w.startRestored(t, ownAfter, ownBefore, endB, absent, gen0Retired, gen0Live)
		for _, sid := range []string{ownAfter, ownBefore, gen0Retired} {
			w.awaitEndC(t, sid, 1)
		}
		time.Sleep(time.Second)
		for _, sid := range []string{endB, absent, gen0Live} {
			w.requireStanding(t, "a second on", sid, 1)
		}
		if got := p.MarkStats().RestoredUntouched; got != 3 {
			t.Errorf("the restored untouched records number %d, want the 3 that stand", got)
		}
	})

	for _, row := range refusingStarts {
		t.Run("while fan-out refuses each new mark, "+row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			own, live := w.sessionIn(t, "ses_rule1_refusing_own", 0), w.sessionIn(t, "ses_rule1_refusing_live", 0)
			w.owned(t, own, ctxN(1), 1).Retire()
			w.putMarkRecord(t, own, standingRecord(w.notifications, 1, 1))
			w.owned(t, live, ctxN(1), 1)
			w.putMarkRecord(t, live, standingRecord(w.notifications, 1, 1))
			w.recoverBoth(t)

			marks := marksOn()
			row.start(t, w, w.marksConfig("fanout-a", marks), marks)
			w.awaitEndC(t, own, 1)
			w.requireStandsFor(t, "with a live context of its binding", live, time.Second)
		})
	}

	t.Run("heads that keep Lost", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		after, before := w.sessionIn(t, "ses_rule1_lost_after", 0), w.sessionIn(t, "ses_rule1_lost_before", 0)
		c := w.owned(t, after, ctxN(1), 1)
		loseHead(c)
		w.putMarkRecord(t, after, standingRecord(w.notifications, 1, 1))
		retireLost(t, c)
		c = w.owned(t, before, ctxN(1), 1)
		loseHead(c)
		last := retireLost(t, c)
		w.putMarkRecord(t, before, standingRecord(w.notifications, 1, 1))
		w.recoverBoth(t)

		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		for _, sid := range []string{after, before} {
			w.awaitEndC(t, sid, 1)
		}
		w.awaitCheckpoint(t, 0, last)
		w.requireUnknown(t, "after its own retirement that keeps Lost", c)
	})
}
