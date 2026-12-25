//go:build natslive

package scan_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requireNeverOnSettle waits until partition 0's never-on settle has written the four identity
// records and marks-reconciled naming both identities and generation gen, and checks it raised no
// generation.
func (w *zeroWorld) requireNeverOnSettle(t *testing.T, gen uint64) {
	t.Helper()
	marksID, fanoutID, endsID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket), w.streamIdentity(t, "KV_"+native.EndsBucket)
	w.awaitReconciled(t, "the never-on settle's marks-reconciled", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: gen})
	for _, rec := range []struct{ bucket, key, want string }{
		{native.FanoutBucket, native.MarksIdentityKey, marksID},
		{native.MarksBucket, native.FanoutIdentityKey, fanoutID},
		{native.FanoutBucket, native.EndsIdentityKey, endsID},
		{native.MarksBucket, native.EndsIdentityKey, endsID},
	} {
		testwait.Until(t, rec.key+" of "+rec.bucket+" naming "+rec.want, func() (string, bool) {
			got := w.identity(t, rec.bucket, rec.key)
			return got, got == rec.want
		})
	}
	if g, _, _ := w.generation(t); g != (native.ReconcileGen{Generation: gen, Ended: true}) {
		t.Fatalf("reconcile-gen is %+v after the never-on settle, want generation %d ended", g, gen)
	}
}

// awaitRaised waits until partition 0 raises the generation above 0, as a reconcile on a stack that
// is not never-on does.
func (w *zeroWorld) awaitRaised(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (native.ReconcileGen, bool) {
		g, _, _ := w.generation(t)
		return g, g.Generation >= 1
	})
}

// markFamilyKeys are envoy_fanout's mark-work keys that stand: wake-key, markcopy.*, markheld.*,
// answered.* and the repair counts.
func (w *zeroWorld) markFamilyKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	if _, _, ok := w.key(t, native.FanoutBucket, native.WakeKeyKey); ok {
		keys = append(keys, native.WakeKeyKey)
	}
	if _, _, ok := w.key(t, native.FanoutBucket, native.MarksRepairKey); ok {
		keys = append(keys, native.MarksRepairKey)
	}
	stream := "KV_" + native.FanoutBucket
	for _, prefix := range []string{native.MarkCopyKeyPrefix, native.MarkHeldKeyPrefix, native.AnsweredKeyPrefix, native.MarksRepairKeyPrefix} {
		listing, err := w.ops.Leader(stream).ListSubjects(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+prefix+">")
		if err != nil {
			t.Fatalf("list %s* of envoy_fanout: %v", prefix, err)
		}
		for subject := range listing.Subjects {
			keys = append(keys, strings.TrimPrefix(subject, "$KV."+native.FanoutBucket+"."))
		}
	}
	slices.Sort(keys)
	return keys
}

func TestNoGateOnANeverOnStack(t *testing.T) {
	t.Parallel()

	t.Run("nothing listed: no gate, and no wait for an older release's owner", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, object: http.StatusOK})
		w.start(t, 1, w.config("replica-old"), 1, nil)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		w.requireNeverOnSettle(t, 0)
		if o, _, _ := w.ownerKey(t, 1); o.Gate != nil {
			t.Fatalf("the older release's owner key records a gate %+v", o.Gate)
		}
	})

	for _, row := range []struct {
		name  string
		plant func(t *testing.T, w *zeroWorld)
	}{
		{"a real mark.* record", func(t *testing.T, w *zeroWorld) {
			w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+"ses_real_0", recordValue(t, "ses_real_0", 1))
		}},
		{"a real markcopy.* key", func(t *testing.T, w *zeroWorld) {
			w.plantFanout(t, native.MarkCopyKeyPrefix+"ses_real_0", copyValue(t, "ses_real_0", 1))
		}},
		{"a held.* key", func(t *testing.T, w *zeroWorld) {
			held, err := native.EncodeHeld(native.Held{})
			if err != nil {
				t.Fatalf("encode held: %v", err)
			}
			w.put(t, native.MarksBucket, native.HeldKeyPrefix+"ses_real_0", held)
		}},
		{"a real wake-key", func(t *testing.T, w *zeroWorld) {
			w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false))
		}},
	} {
		t.Run(row.name+" makes the stack not never-on", func(t *testing.T) {
			t.Parallel()
			w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
			row.plant(t, w)
			w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
			w.awaitRaised(t, "a generation raised beside "+row.name)
		})
	}

	t.Run("a planted key, with wake-key and the object absent, counts for nothing", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		const planted = native.MarkCopyKeyPrefix + "ses_planted_0"
		w.plantFanout(t, planted, copyValue(t, "ses_planted_0", 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.requireNeverOnSettle(t, 0)
		awaitPlanted(t, r.Partition, "planted_key naming the planted copy", planted)
		if keys := w.markFamilyKeys(t); !slices.Equal(keys, []string{planted}) {
			t.Fatalf("envoy_fanout's mark-work keys are %v, want the planted copy alone, removed by nothing", keys)
		}
	})

	t.Run("a repair rehearsed before the turn-on writes only the settle's keys", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		const sid = "ses_undecodable_0"
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, []byte("{not a mark record"))
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.requireNeverOnSettle(t, 0)
		ended := w.sessionIn(t, "ses_ended", 0)
		w.putOwnerEnd(t, ended, native.MarkEndCaseA, 0, 1)
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
		restore.Lift()
		repaired := w.streamIdentity(t, "KV_"+native.MarksBucket)
		testwait.Until(t, "the never-on reconcile without forbidden mark-work keys", func() (native.MarksReconciled, bool) {
			if keys := w.markFamilyKeys(t); len(keys) > 0 {
				t.Fatalf("a mark-work key written before the turn-on: %v", keys)
			}
			m, ok := w.reconciled(t)
			return m, ok && m.MarksStreamID == repaired && m.Generation == restore.Generation.Generation
		})
		w.requireNeverOnSettle(t, restore.Generation.Generation)
		awaitPlanted(t, r.Partition, "planted_key naming the undecodable record", native.MarkRecordKeyPrefix+sid)
		requireNever(t, 5*time.Second, "a mark-work key written before the turn-on", func() (string, bool) {
			keys := w.markFamilyKeys(t)
			return fmt.Sprint(keys), len(keys) > 0
		})
		w.object.status.Store(http.StatusOK)
		w.awaitEndAnswer(t, ended, ownerEndKey(t, ended))
	})
}
