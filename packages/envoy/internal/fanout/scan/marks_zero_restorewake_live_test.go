//go:build natslive

package scan_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// bucketWakeID is the Nats-Msg-Id of the restore wake of bucket's identity on the rig owner's lane,
// keyed by key.
func bucketWakeID(key []byte, bucket, identity string) string {
	return marks.RestoreWakeID(key, nativeaccounts.RigOwner, bucket, identity)
}

// awaitRestoreWakes waits until the rig owner's lane holds the restore wakes want, in order.
func (w *zeroWorld) awaitRestoreWakes(t *testing.T, what string, want ...string) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		ids := w.restoreWakesOn(t, nativeaccounts.RigOwner)
		return ids, slices.Equal(ids, want)
	})
}

// restoreFanout restores envoy_fanout alone from snap under a new identity, as INFRA-7052's restore
// of the bucket does, before any partition runs.
func (w *zeroWorld) restoreFanout(t *testing.T, snap fanouttest.BucketSnapshot) string {
	t.Helper()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, w.partitions, identity, "restore-fanout-"+identity)
	return identity
}

func TestTheRestoreWakeFollowsOnlyANewIdentity(t *testing.T) {
	t.Parallel()

	t.Run("a new envoy_session_marks, and none at a plain restart", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitGate(t, r.Partition)
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}}).Lift()
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		want := bucketWakeID(w.wake, native.MarksBucket, marksID)
		w.awaitRestoreWakes(t, "the restore wake of the new envoy_session_marks", want)
		testwait.Until(t, "marks-reconciled naming the new identity", func() (native.MarksReconciled, bool) {
			m, _ := w.reconciled(t)
			return m, m.MarksStreamID == marksID && m.FanoutStreamID == fanoutID
		})
		var wakeAt time.Time
		for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
			if headerID(msg.Header) == want {
				wakeAt = msg.Time
			}
		}
		for _, s := range kw.seen() {
			if m, err := native.DecodeMarksReconciled(s.data); err == nil && m.MarksStreamID == marksID && !wakeAt.Before(s.at) {
				t.Fatalf("marks-reconciled named the new identity at %v, before the restore wake stored at %v", s.at, wakeAt)
			}
		}
		r.crash()
		var published *testnats.RecordedPublishes
		again := w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, func(p *testnats.Proxy) { published = p.RecordPublishes(ownerLane) })
		awaitGate(t, again.Partition)
		requireNever(t, 3*time.Second, "a restore wake at a plain restart", func() (string, bool) {
			ids, sent := w.restoreWakesOn(t, nativeaccounts.RigOwner), publishedIDs(t, published)
			return "restore wakes " + joinIDs(ids) + ", published again " + joinIDs(sent), !slices.Equal(ids, []string{want}) || len(sent) > 0
		})
	})

	t.Run("a repair under an owner set off: it reconciles and stores the wake, and rewrites no current copy", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		sid := w.sessionIn(t, "ses_restored", 0)
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, recordValue(t, sid, 1))
		planted := w.plantFanout(t, native.MarkCopyKeyPrefix+sid, copyValue(t, sid, 1))
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-off", w.marks(t, false)), 0, nil)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}}).Lift()
		marksID := w.streamIdentity(t, "KV_"+native.MarksBucket)
		w.awaitRestoreWakes(t, "the repair's restore wake from the owner set off", bucketWakeID(w.wake, native.MarksBucket, marksID))
		testwait.Until(t, "marks-reconciled naming the repair's identity", func() (native.MarksReconciled, bool) {
			m, _ := w.reconciled(t)
			return m, m.MarksStreamID == marksID
		})
		if _, revision, ok := w.key(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid); !ok || revision != planted {
			t.Errorf("after the repair the restored record's copy stands at %d (found %t), want it kept at %d: it was current", revision, ok, planted)
		}
	})

	t.Run("an empty repair before any flag is on: each partition settles, with no wake-key and no wake", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		zero := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		one := w.start(t, 1, w.marksConfig("replica-1", w.marks(t, false)), 1, nil)
		w.requireNeverOnSettle(t, 0)
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{zero.proxy, one.proxy}})
		restore.Lift()
		w.requireNeverOnSettle(t, restore.Generation.Generation)
		for p, r := range []*running{zero, one} {
			testwait.Until(t, fmt.Sprintf("partition %d to hold nothing once the empty repair settled", p), func() (scan.MarkStats, bool) {
				stats := r.MarkStats()
				return stats, len(stats.ReconcileHeld) == 0 && stats.Held == 0
			})
		}
		requireNever(t, 2*time.Second, "the empty repair created wake-key or stored a restore wake", func() (string, bool) {
			_, created := w.wakeKey(t)
			ids := w.restoreWakesOn(t, nativeaccounts.RigOwner)
			return fmt.Sprintf("wake-key found %t, restore wakes %s", created, joinIDs(ids)), created || len(ids) > 0
		})
	})

	t.Run("a new envoy_fanout alone with wake-key created again", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusOK})
		ends := w.identityValue(t, w.streamIdentity(t, "KV_"+native.EndsBucket))
		w.put(t, native.MarksBucket, native.EndsIdentityKey, ends)
		w.put(t, native.MarksBucket, native.FanoutIdentityKey, w.identityValue(t, "the-lost-envoy-fanout"))
		w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, 0, true))
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+"ses_standing_0", recordValue(t, "ses_standing_0", 1))
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		v := testwait.Until(t, "wake-key created again with its flag cleared", func() (native.WakeKeyValue, bool) {
			v, ok := w.wakeKey(t)
			return v, ok && !v.FirstWakeOwed
		})
		w.awaitRestoreWakes(t, "the one restore wake first_wake_owed owes", w.firstWakeID(t, v.Key, nativeaccounts.RigOwner))
		requireNever(t, 2*time.Second, "a second restore wake for a new envoy_fanout alone", func() (string, bool) {
			ids := w.restoreWakesOn(t, nativeaccounts.RigOwner)
			return joinIDs(ids), len(ids) != 1
		})
	})

	for _, owed := range []bool{true, false} {
		name := map[bool]string{true: "a new envoy_fanout alone, restored with the flag set", false: "a new envoy_fanout alone, restored with the flag clear"}[owed]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := startZeroWorld(t, zeroOptions{marks: true, ends: true, reconciled: true, object: http.StatusOK})
			value := plantedWakeKey(t, owed)
			w.plantFanout(t, native.WakeKeyKey, value)
			key, err := native.DecodeWakeKeyValue(value)
			if err != nil {
				t.Fatalf("decode wake-key: %v", err)
			}
			snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
			fanoutID := w.restoreFanout(t, snap)
			w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
			testwait.Until(t, "marks-reconciled naming the restored envoy_fanout", func() (native.MarksReconciled, bool) {
				m, _ := w.reconciled(t)
				return m, m.FanoutStreamID == fanoutID && m.MarksStreamID != ""
			})
			var want []string
			if owed {
				want = []string{bucketWakeID(key.Key[:], native.FanoutBucket, fanoutID)}
				w.awaitRestoreWakes(t, "the restored flag's one restore wake", want...)
			}
			requireNever(t, 2*time.Second, "restore wakes other than the restored flag owes", func() (string, bool) {
				ids := w.restoreWakesOn(t, nativeaccounts.RigOwner)
				return joinIDs(ids), !slices.Equal(ids, want)
			})
		})
	}

	t.Run("a crash after the wake and before marks-reconciled stores it again", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		hold := newZeroStepHold("marks-reconciled")
		c := w.marksConfig("replica-0", w.marks(t, true))
		c.MarksHooks.AtZeroStep = hold.hook
		r := w.start(t, 0, c, 0, nil)
		hold.crashed = func() <-chan struct{} { return r.crashed }
		awaitGate(t, r.Partition)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}}).Lift()
		testwait.Receive(t, "partition 0 to reach marks-reconciled", hold.reached)
		marksID := w.streamIdentity(t, "KV_"+native.MarksBucket)
		want := bucketWakeID(w.wake, native.MarksBucket, marksID)
		if ids := w.restoreWakesOn(t, nativeaccounts.RigOwner); !slices.Equal(ids, []string{want}) {
			t.Fatalf("at marks-reconciled the owner's lane holds the restore wakes %v, want the new identity's %s stored first", ids, want)
		}
		r.crash()
		if m, _ := w.reconciled(t); m.MarksStreamID == marksID {
			t.Fatalf("marks-reconciled names the new identity after the crash, want the change still visible")
		}
		var published *testnats.RecordedPublishes
		w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, func(p *testnats.Proxy) { published = p.RecordPublishes(ownerLane) })
		testwait.Until(t, "the next owner storing the restore wake again", func() ([]string, bool) {
			ids := publishedIDs(t, published)
			return ids, slices.Contains(ids, want)
		})
		testwait.Until(t, "marks-reconciled naming the new identity", func() (native.MarksReconciled, bool) {
			m, _ := w.reconciled(t)
			return m, m.MarksStreamID == marksID
		})
	})

	t.Run("a crash after an ends-only wake and before the ends-identity records stores it again", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		hold := newZeroStepHold("ends-identity")
		c := w.marksConfig("replica-0", w.marks(t, true))
		c.MarksHooks.AtZeroStep = hold.hook
		r := w.start(t, 0, c, 0, nil)
		hold.crashed = func() <-chan struct{} { return r.crashed }
		awaitGate(t, r.Partition)
		ends := id.New()
		fanouttest.RecreateBucket(t, w.ops, native.EndsBucket, 0, ends, "recreate-ends-"+ends)
		testwait.Receive(t, "partition 0 to reach the ends-identity records", hold.reached)
		want := bucketWakeID(w.wake, native.EndsBucket, ends)
		if ids := w.restoreWakesOn(t, nativeaccounts.RigOwner); !slices.Equal(ids, []string{want}) {
			t.Fatalf("at the ends-identity records the owner's lane holds the restore wakes %v, want the new identity's %s stored first", ids, want)
		}
		r.crash()
		var published *testnats.RecordedPublishes
		w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, func(p *testnats.Proxy) { published = p.RecordPublishes(ownerLane) })
		testwait.Until(t, "the next owner storing the ends wake again", func() ([]string, bool) {
			ids := publishedIDs(t, published)
			return ids, slices.Contains(ids, want)
		})
		for _, bucket := range []string{native.FanoutBucket, native.MarksBucket} {
			testwait.Until(t, "ends-identity of "+bucket+" naming the new identity", func() (string, bool) {
				got := w.identity(t, bucket, native.EndsIdentityKey)
				return got, got == ends
			})
		}
	})
}

// joinIDs is ids for a failure message.
func joinIDs(ids []string) string {
	out := "["
	for i, id := range ids {
		if i > 0 {
			out += " "
		}
		out += id
	}
	return out + "]"
}
