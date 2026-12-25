//go:build natslive

package scan_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A session the reconcile holds has its end (c) derived again when it settles. A session held in
// markheld.<sid>, its record unreadable under a new identity of envoy_fanout, whose binding's
// contexts all retire by its own retirement while it is held: once its record reads and the
// reconcile settles it, end (c) applies and is answered; the same with the retired heads collected
// before the settle: no end (c), the mark stands. A session the activation's reconcile listed, held
// at BeforeReconcileSession while its contexts retire by its own retirement: end (c) applies once
// the reconcile settles it. A view a plain start's write-back left pending, whose binding's contexts
// retire by the session's own retirement while it is pending and a context of another binding of the
// owner stays live, decided by the owner's retry of the same N: the mark stands and end (c) applies
// at that decision; with no context left live, the retry finds no live head, so the record is
// written ended (m) at its N and the retry is refused not_owner.
func TestAHeldSessionsSettlingDerivesEndCAgain(t *testing.T) {
	t.Parallel()
	heldInMarkheldDerivesEndCAgain(t, heldInMarkheldRow{name: "a session held in markheld"})
}

func TestAHeldSessionsSettlingDerivesEndCAgainWithItsHeadsCollectedBeforeTheSettle(t *testing.T) {
	t.Parallel()
	heldInMarkheldDerivesEndCAgain(t, heldInMarkheldRow{name: "a session held in markheld, its heads collected before the settle", collected: true})
}

func TestAHeldSessionsSettlingDerivesEndCAgainOfAListedSession(t *testing.T) {
	t.Parallel()
	t.Run("a listed session held before its read", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_heldc_listed", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		hold := newSeamHold(t)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				hold.wait()
			}
		}
		w.startPartition(t, 0, cfg, 0)
		hold.await(t, "the reconcile to reach the listed session")
		c.Retire()
		w.requireStandsFor(t, "while the listed session is unsettled", sid, 1500*time.Millisecond)

		hold.Release()
		w.awaitEndCWithin(t, "once the listed session settled", sid, 1, 5*time.Second)
		w.awaitEndC(t, sid, 1)
	})
}

func TestAHeldSessionsSettlingDerivesEndCAgainOfAWrittenBackView(t *testing.T) {
	t.Parallel()
	writtenBackViewDerivesEndCAgain(t, writtenBackViewRow{name: "a written-back view decided by the owner's retry", other: true})
}

func TestAHeldSessionsSettlingDerivesEndCAgainOfAWrittenBackViewWithNoContextLeft(t *testing.T) {
	t.Parallel()
	writtenBackViewDerivesEndCAgain(t, writtenBackViewRow{name: "a written-back view whose last context retired, decided by the owner's retry"})
}

// heldInMarkheldRow is a session held in markheld.<sid>, its retired heads collected before the
// settle where collected.
type heldInMarkheldRow struct {
	name      string
	collected bool
}

func heldInMarkheldDerivesEndCAgain(t *testing.T, row heldInMarkheldRow) {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_heldc", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			w.listedRecord(t, sid)
			snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
			identity := id.New()
			fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
			var readable atomic.Bool
			cfg := w.marksConfig("fanout-a", marksOn())
			cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
				return unreadableStore{MarkStore: s, records: map[string]bool{sid: true}, readable: &readable}
			}
			p := w.startPartition(t, 0, cfg, 0)
			testwait.Until(t, "markheld."+sid, func() (bool, bool) {
				_, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
				return ok, ok
			})
			awaitGate(t, p)
			c.Retire()
			if row.collected {
				w.collectHead(t, c)
			}
			w.requireStandsFor(t, "while the session is held", sid, 1500*time.Millisecond)

			readable.Store(true)
			testwait.Until(t, "markheld."+sid+" to go", func() (bool, bool) {
				_, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
				return ok, !ok
			})
			if row.collected {
				w.requireStandsFor(t, "its retired heads collected before the settle", sid, 3*time.Second)
				return
			}
			w.awaitEndCWithin(t, "once the held session settled", sid, 1, 5*time.Second)
			w.awaitEndC(t, sid, 1)
		})
}

// writtenBackViewRow is a written-back view decided by the owner's retry, with a context of another
// binding of the owner live where other.
type writtenBackViewRow struct {
	name  string
	other bool
}

func writtenBackViewDerivesEndCAgain(t *testing.T, row writtenBackViewRow) {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_heldc_pending", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			if row.other {
				w.owned(t, sid, ctxN(2), 2)
			}
			w.putMarkRecord(t, sid, standingRecord(w.notifications, 1, 1))
			raise := standingRecord(w.notifications, 2, 3)
			raise.Version, raise.Term = 2, earlierTerm
			w.putCopy(t, sid, native.MarkCopy{Record: &raise})
			p := w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
			awaitWrittenBack(t, p, sid, 2)
			c.Retire()
			w.requireStandsFor(t, "while the written-back view is pending", sid, 1500*time.Millisecond)

			answer := w.markAnswered(t, sid, 1, 2)
			if !row.other {
				if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
					t.Errorf("with no context live the owner's retry is answered %+v, want refused: not_owner", answer)
				}
				w.awaitEnded(t, sid, native.MarkEndCaseM, 1)
				return
			}
			if answer.Applied == nil {
				t.Errorf("with another binding's context live the owner's retry is answered %+v, want applied", answer)
			}
			w.awaitEndCWithin(t, "once the owner's retry decided the pending view", sid, 2, 5*time.Second)
			w.awaitEndC(t, sid, 2)
		})
}
