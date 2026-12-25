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

// requireBefore fails the test unless the first write of each of first comes before the first
// write of then in seen.
func requireBefore(t *testing.T, seen []string, then string, first ...string) {
	t.Helper()
	at := slices.Index(seen, then)
	if at < 0 {
		t.Fatalf("no write of %s among %v", then, seen)
	}
	for _, k := range first {
		if i := slices.Index(seen, k); i < 0 || i > at {
			t.Fatalf("the writes landed as %v: want %s before %s", seen, k, then)
		}
	}
}

func TestTheGenerationIsWrittenInItsOrder(t *testing.T) {
	t.Parallel()

	t.Run("a bucket with no reconcile-gen gets generation 0 first", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusOK})
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.MarksBucket, ">")
		w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey, native.MarksIdentityKey, native.EndsIdentityKey)
		var create *testnats.Withheld
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, func(p *testnats.Proxy) {
			create = p.Withhold("$KV."+native.MarksBucket+"."+native.ReconcileGenKey, "")
		})
		requireHeldWithin(t, create, "partition 0's create of reconcile-gen")
		requireNever(t, 3*time.Second, "with reconcile-gen's create held, a write landed in envoy_session_marks", func() (string, bool) {
			seen := kw.keys()
			return fmt.Sprint(seen), slices.ContainsFunc(seen, func(k string) bool { return strings.HasPrefix(k, native.MarksBucket+"/") })
		})
		create.Release()
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming both identities and generation 0", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
		if g, _, ok := w.generation(t); !ok || g != (native.ReconcileGen{Ended: true}) {
			t.Fatalf("reconcile-gen is %+v (found %t), want generation 0 with ended true", g, ok)
		}
		seen := kw.keys()
		if len(seen) == 0 || seen[0] != native.MarksBucket+"/"+native.ReconcileGenKey {
			t.Fatalf("the mark core's writes landed as %v: want reconcile-gen's create first in envoy_session_marks", seen)
		}
		requireBefore(t, seen, native.FanoutBucket+"/"+native.MarksReconciledKey, native.MarksBucket+"/"+native.ReconcileGenKey)
	})

	t.Run("the never-on settle names the generation reconcile-gen holds, ended first", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusOK})
		w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, 3, false))
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.MarksBucket, native.ReconcileGenKey)
		w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming the held generation 3", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: 3})
		if g, _, _ := w.generation(t); g != (native.ReconcileGen{Generation: 3, Ended: true}) {
			t.Fatalf("reconcile-gen is %+v after the never-on settle, want generation 3 with ended true", g)
		}
		requireBefore(t, kw.keys(), native.FanoutBucket+"/"+native.MarksReconciledKey, native.MarksBucket+"/"+native.ReconcileGenKey)
	})

	t.Run("the branch before the buckets after a rehearsed repair, envoy_session_ends missing", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{}).Lift()
		g, _, _ := w.generation(t)
		deleteStream(t, w, "KV_"+native.EndsBucket)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming the rehearsed repair's generation", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: g.Generation})
		if now, _, _ := w.generation(t); now != (native.ReconcileGen{Generation: g.Generation, Ended: true}) {
			t.Fatalf("reconcile-gen is %+v in the branch before the buckets, want the repair's %d with ended true", now, g.Generation)
		}
		if _, _, ok := w.key(t, native.FanoutBucket, native.MarksIdentityKey); ok {
			t.Fatalf("the branch before the buckets wrote marks-identity, want no key but marks-reconciled")
		}
	})

	t.Run("a restore's generation is raised, gated and ended in order", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitGate(t, r.Partition)
		kw := &keyWatch{}
		w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey, native.MarksIdentityKey, "owner.0")
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
		w.watchKeys(t, kw, native.MarksBucket, native.ReconcileGenKey, native.FanoutIdentityKey)
		restore.Lift()
		g := restore.Generation.Generation
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming the restore's identity and g + 1", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: g + 1})
		awaitWithin(t, 10*time.Second, nil, 0, "the watch to receive the final marks-reconciled write", func() (int, bool) {
			seen := kw.seen()
			return len(seen), slices.ContainsFunc(seen, func(s keyWrite) bool {
				if s.key != native.FanoutBucket+"/"+native.MarksReconciledKey {
					return false
				}
				m, err := native.DecodeMarksReconciled(s.data)
				return err == nil && m.MarksStreamID == marksID && m.FanoutStreamID == fanoutID && m.Generation == g+1
			})
		})
		var order []string
		for _, s := range kw.seen() {
			switch s.key {
			case native.MarksBucket + "/" + native.ReconcileGenKey:
				v, err := native.DecodeReconcileGen(s.data)
				if err == nil && v.Generation == g+1 {
					order = append(order, map[bool]string{false: "gen-open", true: "gen-ended"}[v.Ended])
				}
			case native.FanoutBucket + "/" + native.MarksReconciledKey:
				m, err := native.DecodeMarksReconciled(s.data)
				if err == nil && m.Generation == g+1 {
					order = append(order, map[bool]string{false: "reconciled-unnamed", true: "reconciled-named"}[m.MarksStreamID == marksID])
				}
			case native.FanoutBucket + "/owner.0":
				if o, err := decodeOwner(s.data); err == nil && o.Gate != nil && o.Gate.ReconcileGen == g+1 && !slices.Contains(order, "gate") {
					order = append(order, "gate")
				}
			}
		}
		want := []string{"gen-open", "reconciled-unnamed", "gate", "gen-ended", "reconciled-named"}
		if !slices.Equal(compact(order), want) {
			t.Fatalf("the generation's writes landed as %v, want %v (every write seen: %v)", order, want, kw.keys())
		}
	})

	t.Run("a raise whose answer is lost is put again within the store's request wait", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		awaitGate(t, r.Partition)
		lost := r.proxy.LoseAnswers("$KV."+native.MarksBucket+"."+native.ReconcileGenKey, "", 1, 0)
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
		restore.Lift()
		testwait.Receive(t, "the raise's answer lost", lost.Lost())
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		awaitWithin(t, 20*time.Second, nil, 0, "marks-reconciled naming the restore's identity after the lost answer", func() (native.MarksReconciled, bool) {
			m, ok := w.reconciled(t)
			return m, ok && m.MarksStreamID == marksID && m.FanoutStreamID == fanoutID && m.Generation > restore.Generation.Generation
		})
	})

	t.Run("an emptied envoy_fanout beside a held session raises the generation", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusOK})
		w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, 0, true))
		w.put(t, native.MarksBucket, native.FanoutIdentityKey, w.identityValue(t, "the-emptied-envoy-fanout"))
		held, err := native.EncodeHeld(native.Held{})
		if err != nil {
			t.Fatalf("encode held: %v", err)
		}
		w.put(t, native.MarksBucket, native.HeldKeyPrefix+"ses_held_0", held)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, false)), 0, nil)
		testwait.Until(t, "reconcile-gen raised above 0", func() (native.ReconcileGen, bool) {
			g, _, _ := w.generation(t)
			return g, g.Generation >= 1
		})
	})

	t.Run("a repair while an unreadable wake-key awaits its purge raises the generation", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, reconciled: true, object: http.StatusOK})
		w.plantFanout(t, native.WakeKeyKey, []byte("not a wake-key"))
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
		restore.Lift()
		testwait.Until(t, "reconcile-gen raised above the repair's", func() (native.ReconcileGen, bool) {
			g, _, _ := w.generation(t)
			return g, g.Generation > restore.Generation.Generation && !g.Ended
		})
	})

	t.Run("a held forward write keeps the generation open and the gate unrecorded", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		hooks := fanouttest.NewMarkHooks()
		marks := w.marks(t, true)
		marks.StoreHooks = hooks.Hooks()
		r := w.start(t, 0, w.marksConfig("replica-0", marks), 0, nil)
		awaitGate(t, r.Partition)
		const sid = "ses_forward_0"
		w.owned(t, sid, "1", 0)
		w.markAnswered(t, sid, 0, 1)
		hold := hooks.HoldRecordWrite(sid)
		restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
		restore.Lift()
		g := restore.Generation.Generation
		testwait.Receive(t, "the reconcile's forward write of "+sid+" to reach its hold", hold.Held())
		testwait.Until(t, "reconcile-gen raised to g + 1, ended false", func() (native.ReconcileGen, bool) {
			v, _, _ := w.generation(t)
			return v, v == native.ReconcileGen{Generation: g + 1}
		})
		requireNever(t, 2*time.Second, "the generation ended or partition 0's gate recorded while its forward write is held", func() (string, bool) {
			v, _, _ := w.generation(t)
			o, _, _ := w.ownerKey(t, 0)
			gated := o.Gate != nil && o.Gate.ReconcileGen == g+1
			return fmt.Sprintf("reconcile-gen %+v, gate %+v", v, o.Gate), v.Ended || gated
		})
		hold.Release()
		testwait.Until(t, "the generation ended once the forward write landed", func() (native.ReconcileGen, bool) {
			v, _, _ := w.generation(t)
			return v, v == native.ReconcileGen{Generation: g + 1, Ended: true}
		})
		if _, _, ok := w.record(t, sid); !ok {
			t.Fatalf("the generation ended with %s's record not written forward", sid)
		}
	})
}

// genValue is reconcile-gen's value at generation g.
func genValue(t *testing.T, g uint64, ended bool) []byte {
	t.Helper()
	value, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: g, Ended: ended})
	if err != nil {
		t.Fatalf("encode reconcile-gen: %v", err)
	}
	return value
}

// compact is s with each run of a repeated step taken once.
func compact(s []string) []string { return slices.Compact(slices.Clone(s)) }

// deleteStream deletes stream as its account's operator.
func deleteStream(t *testing.T, w *zeroWorld, stream string) {
	t.Helper()
	if err := w.ops.JetStream(stream).DeleteStream(testnats.Context(t), stream); err != nil {
		t.Fatalf("delete %s: %v", stream, err)
	}
}
