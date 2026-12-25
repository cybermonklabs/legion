//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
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

// Rule (1) of the spec's Decision 4 at the reconcile: after both identities change, a restored
// standing record with no copy ends by (c) where its binding's contexts all retired by the
// session's own retirement, after or before the mark applied, or, with no context of its binding,
// where every one of its owner's generation-0 contexts did; it stands, its copy written and counted
// among the restored untouched records, where an owner's requested retirement retired them, by an
// end (b) or for absence, and where a generation-0 context of its owner is live. With heads that
// keep Lost, which the core reads unknown, the reconcile reads them raw at the leader: the own
// retirement ends the mark by (c) the same.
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

		p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		for _, sid := range []string{ownAfter, ownBefore, gen0Retired} {
			w.awaitEndC(t, sid, 1)
		}
		for _, sid := range []string{endB, absent, gen0Live} {
			w.requireStanding(t, "after both identities changed", sid, 1)
			if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.Ended != nil {
				t.Errorf("the restored standing record of %s has the copy %+v (found %t), want its record's", sid, c, ok)
			}
		}
		time.Sleep(time.Second)
		for _, sid := range []string{endB, absent, gen0Live} {
			w.requireStanding(t, "a second on", sid, 1)
		}
		if got := p.MarkStats().RestoredUntouched; got != 3 {
			t.Errorf("the restored untouched records number %d, want the 3 that stand", got)
		}
	})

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
