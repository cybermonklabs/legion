//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A create replayed over a deposed owner's live create copy, whose record put has not landed, takes
// that copy's own prior: refused for room before the reconcile settles the copy, it writes the copy
// back to the older tombstone the deposed create replaced, so a late mark of the older binding at or
// below that tombstone's N is answered ended by it once room is back, and writes no record (CR74).
func TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_live_create", 0)
	w.owned(t, sid, ctxN(1), 2)
	prior := native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 3,
		DeletedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), Version: 4, Term: earlierTerm,
	}
	deposed := standingRecord(w.notifications, 1, 1)
	deposed.BindingGeneration, deposed.Version, deposed.Term = 2, prior.Version+1, earlierTerm
	w.putCopy(t, sid, native.MarkCopy{Record: &deposed, Prior: &prior})

	settle := newSeamHold(t)
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.BeforeReconcileSession = func(s string) {
		if s == sid {
			settle.wait()
		}
	}
	w.startMarked(t, cfg)
	settle.await(t, "the reconcile to hold the session before it settles the deposed owner's live copy")
	filler := w.fillMarks(t)
	id, _ := w.mark(t, sid, 2, 1)
	if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the replayed create over the live copy is answered %+v, want refused: full", answer)
	}
	if c, ok := w.copyOf(t, sid); !ok || c.Tombstone == nil || *c.Tombstone != prior || c.Record != nil || c.Pending != nil {
		t.Fatalf("after the refusal the copy holds %+v (found %t), want the deposed create's prior %+v standing again", c, ok, prior)
	}

	w.freeMarks(t, filler)
	settle.Release()
	late, _ := w.mark(t, sid, 1, 2)
	if answer := w.awaitAnswer(t, sid, late); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 3 {
		t.Fatalf("the late mark of the older binding is answered %+v, want ended by the prior tombstone's (a) at N 3", answer)
	}
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("a record %+v stands, want none: neither the refused create nor the late mark writes one", rec)
	}
}
