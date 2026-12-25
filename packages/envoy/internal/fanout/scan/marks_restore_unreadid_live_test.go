//go:build natslive

package scan_test

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// An identity record that cannot be read holds the whole reconcile, never read as a change. With
// marks-identity unreadable under a repair of envoy_session_marks, the reconcile takes no branch: a
// restored record with neither copy nor tombstone is not deleted, a copy newer than its restored
// record is not written forward, the record is read again once a minute and the held series names
// it; once it reads, the reconcile settles both. Kept unreadable past UnreadablePurgeAfter,
// partition 0 purges marks-identity, raises the generation, and the reconcile under the change of
// both stores ends with the restore wake stored before marks-reconciled names both identities. An
// unreadable fanout-identity is never removed: the reconcile stays held until a repair of
// envoy_session_marks gives that store a new identity and a readable record.
func TestAnUnreadableIdentityHoldsTheReconcile(t *testing.T) {
	t.Parallel()
	t.Run("marks-identity unreadable under a repair", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		gone, raised := w.sessionIn(t, "ses_unreadid_gone", 0), w.sessionIn(t, "ses_unreadid_raised", 0)
		w.owned(t, gone, ctxN(1), 1)
		w.owned(t, raised, ctxN(1), 1)
		var unreadable atomic.Bool
		fake := clocktest.New(time.Now())
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.Clock = fake
		cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
			return identityUnreadable{MarkStore: s, key: native.MarksIdentityKey, unreadable: &unreadable}
		}
		a := w.activate(t, 0, cfg, 0)
		advance := func() { fake.Advance(5 * time.Second) }
		testwait.Until(t, "the marks gate to answer On", func() (scan.GateAnswer, bool) {
			advance()
			answer := a.MarksGate().MarksOn(testnats.Context(t))
			_, on := answer.(scan.On)
			return answer, on
		})
		w.putMarkRecord(t, gone, standingRecord(w.notifications, 1, 1))
		w.listedRecord(t, raised)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		w.deleteKey(t, native.MarksBucket, native.MarkRecordKeyPrefix+gone)
		raise := standingRecord(w.notifications, 2, 2)
		raise.Version = 2
		w.putMarkRecord(t, raised, raise)
		w.putCopy(t, raised, native.MarkCopy{Record: &raise})

		unreadable.Store(true)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{a.proxy}, MarksAlone: true}).Lift()
		marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
		named := scan.ReconcileHold{Step: "reconcile_put", Key: native.MarksIdentityKey}
		testwait.Until(t, "the held series to name marks-identity", func() ([]scan.ReconcileHold, bool) {
			advance()
			held := a.MarkStats().ReconcileHeld
			return held, slices.Contains(held, named)
		})
		for range 3 {
			fake.Advance(time.Minute)
			time.Sleep(500 * time.Millisecond)
		}
		if _, _, ok := w.record(t, gone); !ok {
			t.Errorf("while marks-identity cannot be read the restored record of %s was deleted", gone)
		}
		if rec, _, ok := w.record(t, raised); !ok || rec.N != 1 {
			t.Errorf("while marks-identity cannot be read the record of %s reads %+v (found %t), want the restored N 1, nothing written forward", raised, rec, ok)
		}
		if m, ok := w.reconciled(t); ok && m.MarksStreamID == marks {
			t.Errorf("while marks-identity cannot be read marks-reconciled names the new identity: %+v", m)
		}

		unreadable.Store(false)
		testwait.Until(t, "the reconcile to settle once marks-identity reads", func() (bool, bool) {
			advance()
			_, _, kept := w.record(t, gone)
			rec, _, ok := w.record(t, raised)
			return !kept && ok && rec.N == 2, !kept && ok && rec.N == 2
		})
		testwait.Until(t, "the held series to drop marks-identity", func() ([]scan.ReconcileHold, bool) {
			advance()
			held := a.MarkStats().ReconcileHeld
			return held, !slices.Contains(held, named)
		})
	})
}

func TestAnUnreadableIdentityHoldsTheReconcilePastThePurge(t *testing.T) {
	t.Parallel()
	t.Run("marks-identity unreadable past the purge", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		w.put(t, native.FanoutBucket, native.MarksIdentityKey, undecodable)
		mc := marksOn()
		mc.UnreadablePurgeAfter = 3 * time.Second
		cfg := w.marksConfig("fanout-a", mc)
		cfg.Clock = runFast(t)
		p := w.startPartition(t, 0, cfg, 0)
		testwait.Until(t, "partition 0 to purge marks-identity and write it again", func() (bool, bool) {
			value, ok := w.fanoutKey(t, native.MarksIdentityKey)
			if !ok {
				return false, false
			}
			_, err := native.DecodeIdentityRecord(value)
			return err == nil, err == nil
		})
		marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
		w.awaitReconciled(t, p, marks)
		m, _ := w.reconciled(t)
		if m.Generation == 0 {
			t.Errorf("after the purge marks-reconciled names generation 0, want a raised generation")
		}
		wake, ok := w.restoreWakeAt(t, marks)
		reconciled, found := w.fanoutKeyAt(t, native.MarksReconciledKey)
		switch {
		case !ok:
			t.Errorf("the owner's lane holds no restore wake naming envoy_session_marks' identity %s", marks)
		case !found || !wake.Before(reconciled.Time):
			t.Errorf("the restore wake is stored at %s, want before marks-reconciled's write at %s (found %t)", wake, reconciled.Time, found)
		}
	})
}

func TestAnUnreadableIdentityHoldsTheReconcileOfFanoutIdentityUntilARepair(t *testing.T) {
	t.Parallel()
	t.Run("fanout-identity unreadable until a repair", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		w.put(t, native.MarksBucket, native.FanoutIdentityKey, undecodable)
		mc := marksOn()
		mc.UnreadablePurgeAfter = 2 * time.Second
		cfg := w.marksConfig("fanout-a", mc)
		cfg.Clock = runFast(t)
		a := w.activate(t, 0, cfg, 0)
		named := scan.ReconcileHold{Step: "reconcile_put", Key: native.FanoutIdentityKey}
		testwait.Until(t, "the held series to name fanout-identity", func() ([]scan.ReconcileHold, bool) {
			held := a.MarkStats().ReconcileHeld
			return held, slices.Contains(held, named)
		})
		time.Sleep(time.Second)
		if value, ok := w.marksKey(t, native.FanoutIdentityKey); !ok || string(value) != string(undecodable) {
			t.Errorf("past UnreadablePurgeAfter fanout-identity reads %q (found %t), want it never removed", value, ok)
		}
		if _, held := a.MarksGate().MarksOn(testnats.Context(t)).(scan.Held); !held {
			t.Errorf("while fanout-identity cannot be read the gate does not hold")
		}
		w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
	})
}

// runFast is a fake clock that moves a second each tenth of a second until the test ends, so the
// reconcile's read again of an identity record, once a minute, comes within seconds.
func runFast(t *testing.T) *clocktest.Fake { return runClock(t, time.Second) }

// runPaced is a fake clock that moves with real time until the test ends, which the test moves on
// at once where it would otherwise wait out a product timer. Unlike runFast it keeps every backoff
// at its real length, so a retry while a restore has the stream down is not stretched ahead of the
// test's own checks.
func runPaced(t *testing.T) *clocktest.Fake { return runClock(t, 100*time.Millisecond) }

// runClock is a fake clock that moves step each tenth of a second until the test ends.
func runClock(t *testing.T, step time.Duration) *clocktest.Fake {
	fake := clocktest.New(time.Now())
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				fake.Advance(step)
			}
		}
	}()
	return fake
}
