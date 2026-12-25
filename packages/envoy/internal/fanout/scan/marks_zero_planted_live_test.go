//go:build natslive

package scan_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requireKeysKept checks, for a while, that envoy_fanout's mark-work keys stay want, removed and
// added by nothing.
func (w *zeroWorld) requireKeysKept(t *testing.T, want ...string) {
	t.Helper()
	slices.Sort(want)
	requireNever(t, 2*time.Second, "envoy_fanout's mark-work keys changed", func() (string, bool) {
		keys := w.markFamilyKeys(t)
		return fmt.Sprintf("%v, want %v", keys, want), !slices.Equal(keys, want)
	})
}

// tombstoneValue is a tombstone copy of sid's record ended by (a) at n.
func tombstoneValue(t *testing.T, n uint64) []byte {
	t.Helper()
	value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: n,
		DeletedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 2, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}})
	if err != nil {
		t.Fatalf("encode a tombstone: %v", err)
	}
	return value
}

func TestAPlantedKeyIsNeverTakenAsAMark(t *testing.T) {
	t.Parallel()

	t.Run("a planted wake-key owing its first wake under none stores no wake", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: marksobjectNone})
		w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, true))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitPlanted(t, r.Partition, "planted_key naming the planted wake-key", native.WakeKeyKey)
		w.requireKeysKept(t, native.WakeKeyKey)
		if v, _ := w.wakeKey(t); !v.FirstWakeOwed {
			t.Fatalf("the planted wake-key's flag was cleared under none")
		}
		if ids := w.restoreWakesOn(t, nativeaccounts.RigOwner); len(ids) != 0 {
			t.Fatalf("a planted wake-key under none stored the restore wakes %v, want none", ids)
		}
	})

	t.Run("an unreadable wake-key under none is removed by nothing", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: marksobjectNone})
		w.plantFanout(t, native.WakeKeyKey, []byte("not a wake-key"))
		cfg := w.marks(t, true)
		cfg.UnreadablePurgeAfter = time.Second
		r := w.start(t, 0, w.marksConfig("replica-0", cfg), 0, nil)
		awaitPlanted(t, r.Partition, "planted_key naming the unreadable wake-key", native.WakeKeyKey)
		time.Sleep(time.Second)
		w.requireKeysKept(t, native.WakeKeyKey)
	})

	t.Run("a planted copy under none is written forward by nothing and creates no wake-key", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: marksobjectNone})
		const sid = "ses_planted_0"
		planted := native.MarkCopyKeyPrefix + sid
		w.plantFanout(t, planted, copyValue(t, sid, 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		testwait.Until(t, "the never-on settle without purging or forwarding the planted copy", func() (native.MarksReconciled, bool) {
			if _, _, ok := w.record(t, sid); ok {
				t.Fatalf("a record of %s was written forward from a planted copy", sid)
			}
			if keys := w.markFamilyKeys(t); !slices.Equal(keys, []string{planted}) {
				t.Fatalf("envoy_fanout's mark-work keys changed: %v, want [%s]", keys, planted)
			}
			m, ok := w.reconciled(t)
			return m, ok && m == (native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
		})
		w.requireNeverOnSettle(t, 0)
		awaitPlanted(t, r.Partition, "planted_key naming the planted copy", planted)
		w.requireKeysKept(t, planted)
		if _, _, ok := w.record(t, sid); ok {
			t.Fatalf("a record of %s was written forward from a planted copy", sid)
		}
	})

	t.Run("a planted wake-key and copy under none hold no gate until the held purge", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: marksobjectNone})
		sid := w.sessionIn(t, "ses_planted", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false))
		const copySID = "ses_planted_copy_0"
		copyKey := native.MarkCopyKeyPrefix + copySID
		w.plantFanout(t, copyKey, copyValue(t, copySID, 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		testwait.Until(t, "the never-on settle without forwarding the planted copy or raising a generation", func() (native.MarksReconciled, bool) {
			if rec, _, ok := w.record(t, copySID); ok {
				t.Fatalf("a record of %s, %+v, was written forward from the planted copy beside a planted wake-key", copySID, rec)
			}
			if g, _, ok := w.generation(t); ok && g.Generation != 0 {
				t.Fatalf("reconcile-gen moved to %+v beside a planted wake-key under none, want generation 0", g)
			}
			m, ok := w.reconciled(t)
			if ok && m.Generation != 0 {
				t.Fatalf("marks-reconciled moved to %+v beside a planted wake-key under none, want generation 0", m)
			}
			return m, ok && m == (native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
		})
		w.requireNeverOnSettle(t, 0)
		awaitPlanted(t, r.Partition, "planted_key naming the planted keys", copyKey, native.WakeKeyKey)
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "beside a planted wake-key under none", sid, id, 3*time.Second)
		w.requireKeysKept(t, copyKey, native.WakeKeyKey)
		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey, "$KV."+native.FanoutBucket+"."+copyKey)
		awaitPlanted(t, r.Partition, "planted_key cleared once the held purge ran")
		w.requireNeverOnSettle(t, 0)
	})

	t.Run("a stale none beside standing marks holds the gate", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, reconciled: true, object: marksobjectNone})
		const sid = "ses_stale_0"
		w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false))
		w.plantFanout(t, native.MarkCopyKeyPrefix+sid, copyValue(t, sid, 1))
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, recordValue(t, sid, 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		testwait.Until(t, "marks-reconciled naming no marks identity under the stale none", func() (native.MarksReconciled, bool) {
			m, _ := w.reconciled(t)
			return m, m.MarksStreamID == ""
		})
		awaitPlanted(t, r.Partition, "planted_key naming the planted keys and the record", native.MarkCopyKeyPrefix+sid, native.MarkRecordKeyPrefix+sid, native.WakeKeyKey)
		w.requireKeysKept(t, native.MarkCopyKeyPrefix+sid, native.WakeKeyKey)
		deleteStream(t, w, "KV_"+native.MarksBucket)
		requireNever(t, 2*time.Second, "the gate opened with envoy_session_marks missing while marks-identity stands", func() (string, bool) {
			m, _ := w.reconciled(t)
			return fmt.Sprintf("%+v", m), m.MarksStreamID != ""
		})
	})

	t.Run("a stale none beside ended marks purges nothing and applies no late mark", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: marksobjectNone})
		sid := w.sessionIn(t, "ses_ended", 0)
		w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false))
		w.plantFanout(t, native.MarkCopyKeyPrefix+sid, tombstoneValue(t, 1))
		answered, err := native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), EndSeq: 1, EndsStreamID: w.streamIdentity(t, "KV_"+native.EndsBucket)})
		if err != nil {
			t.Fatalf("encode an answered key: %v", err)
		}
		answeredKey := native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + sid
		w.plantFanout(t, answeredKey, answered)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.requireCopying(t, sid)
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "a late mark of the ended binding under a stale none", sid, id, 3*time.Second)
		w.requireKeysKept(t, answeredKey, native.MarkCopyKeyPrefix+sid, native.WakeKeyKey)
	})

	t.Run("a real copy after an empty start with the object present", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusOK})
		const sid = "ses_real_copy_0"
		ends := w.identityValue(t, w.streamIdentity(t, "KV_"+native.EndsBucket))
		w.put(t, native.MarksBucket, native.EndsIdentityKey, ends)
		w.put(t, native.MarksBucket, native.FanoutIdentityKey, w.identityValue(t, "the-lost-envoy-fanout"))
		w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, 0, true))
		w.plantFanout(t, native.MarkCopyKeyPrefix+sid, copyValue(t, sid, 1))
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		testwait.Until(t, "wake-key created from the real copy", func() (bool, bool) {
			_, ok := w.wakeKey(t)
			return ok, ok
		})
		w.awaitRecord(t, sid, 1)
	})
}
