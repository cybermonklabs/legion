//go:build natslive

package scan_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantOwner puts partition's owner key as an owner of another replica wrote it, holding gate.
func (w *zeroWorld) plantOwner(t *testing.T, partition uint32, term uint64, gate *listenerwire.FanoutGate) {
	t.Helper()
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutOwner{Term: term, Holder: "replica-elsewhere", Phase: listenerwire.FanoutPhaseActive, Gate: gate})
	if err != nil {
		t.Fatalf("encode owner.%d: %v", partition, err)
	}
	w.put(t, native.FanoutBucket, store.OwnerKey(partition), value)
}

func TestPartitionZeroCountsOnlyCurrentGates(t *testing.T) {
	t.Parallel()
	t.Run("a partition held for damage records its gate under its term", partitionHeldForDamage)
	const gen = 5
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
	marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
	w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, gen, false))
	unnamed, err := native.EncodeMarksReconciled(native.MarksReconciled{FanoutStreamID: fanoutID, Generation: gen})
	if err != nil {
		t.Fatalf("encode marks-reconciled: %v", err)
	}
	w.put(t, native.FanoutBucket, native.MarksReconciledKey, unnamed)
	r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
	gated := func() (string, bool) {
		m, _ := w.reconciled(t)
		g, _, _ := w.generation(t)
		return fmt.Sprintf("marks-reconciled %+v, reconcile-gen %+v", m, g), m.MarksStreamID != "" || g.Ended || g.Generation != gen
	}
	current := listenerwire.FanoutGate{MarksStreamID: marksID, FanoutStreamID: fanoutID, ReconcileGen: gen, Term: 7}
	for _, row := range []struct {
		name string
		term uint64
		gate *listenerwire.FanoutGate
	}{
		{"no gate", 7, nil},
		{"a gate of an older generation", 7, &listenerwire.FanoutGate{MarksStreamID: marksID, FanoutStreamID: fanoutID, ReconcileGen: gen - 1, Term: 7}},
		{"a gate of another marks identity", 7, &listenerwire.FanoutGate{MarksStreamID: "an-older-marks-identity", FanoutStreamID: fanoutID, ReconcileGen: gen, Term: 7}},
		{"a gate of another fanout identity", 7, &listenerwire.FanoutGate{MarksStreamID: marksID, FanoutStreamID: "an-older-fanout-identity", ReconcileGen: gen, Term: 7}},
		{"a gate an older release's takeover carried under its term", 8, &current},
	} {
		w.plantOwner(t, 1, row.term, row.gate)
		requireNever(t, 2*time.Second, "partition 0 counted "+row.name, gated)
	}
	testwaitOwnerGate(t, w, 0, gen)
	r.crash()
	w.start(t, 1, w.marksConfig("replica-1", w.marks(t, true)), 0, nil)
	requireNever(t, 2*time.Second, "a restart of partition 0 inside the reconcile raised its generation or counted the carried gate", gated)
	testwaitOwnerGate(t, w, 0, gen)
	w.plantOwner(t, 1, 7, &current)
	w.awaitReconciled(t, "marks-reconciled naming both identities once every gate is current", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: gen})
	if g, _, _ := w.generation(t); g != (native.ReconcileGen{Generation: gen, Ended: true}) {
		t.Fatalf("reconcile-gen is %+v once marks-reconciled names both, want generation %d ended", g, gen)
	}
}

// partitionHeldForDamage is TestPartitionZeroCountsOnlyCurrentGates' row of a partition held for
// damage (CR31): partition 1's first owner records its gate and stops at damage; the replica that
// takes the slot still reconciles and records its gate under its own term, its phase kept damaged,
// so partition 0 counts it and the reconcile ends.
func partitionHeldForDamage(t *testing.T) {
	t.Parallel()
	const gen = 5
	w := startZeroWorld(t, zeroOptions{partitions: 2, marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK,
		store: fanouttest.Options{LivenessAge: 3 * time.Second}})
	marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
	w.put(t, native.MarksBucket, native.ReconcileGenKey, genValue(t, gen, false))
	unnamed, err := native.EncodeMarksReconciled(native.MarksReconciled{FanoutStreamID: fanoutID, Generation: gen})
	if err != nil {
		t.Fatalf("encode marks-reconciled: %v", err)
	}
	w.put(t, native.FanoutBucket, native.MarksReconciledKey, unnamed)
	first := w.start(t, 1, w.marksConfig("replica-a", w.marks(t, true)), 1, nil)
	stopped := testwait.Until(t, "partition 1's first owner's gate", func() (listenerwire.FanoutOwner, bool) {
		o, _, ok := w.ownerKey(t, 1)
		return o, ok && gateCurrentFor(o, marksID, fanoutID, gen)
	})
	first.crash()
	stopped.Phase, stopped.Gate = listenerwire.FanoutPhaseDamaged, nil
	stopped.Damaged = &listenerwire.FanoutDamage{Kind: listenerwire.FanoutDamageKindSkippedSequence, Stream: listenerwire.FanoutDamageStreamNotifications, StreamID: w.notifications, Seq: 1 << 40}
	damaged, err := listenerwire.EncodeFanout(stopped)
	if err != nil {
		t.Fatalf("encode the damaged owner key: %v", err)
	}
	w.put(t, native.FanoutBucket, store.OwnerKey(1), damaged)
	w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
	conn, proxy := w.rig.ConnectFanout(t, 1)
	held := w.pinnedThrough(t, proxy, w.marksConfig("replica-1", w.marks(t, true)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _, _ = scan.Activate(ctx, conn, held, 1) }()
	o := testwait.Until(t, "the damaged partition's gate under its own term", func() (listenerwire.FanoutOwner, bool) {
		o, _, ok := w.ownerKey(t, 1)
		return o, ok && o.Term > stopped.Term && gateCurrentFor(o, marksID, fanoutID, gen)
	})
	if o.Phase != listenerwire.FanoutPhaseDamaged || o.Damaged == nil {
		t.Fatalf("partition 1's owner key is %+v with its gate, want its phase kept damaged", o)
	}
	w.awaitReconciled(t, "marks-reconciled naming both identities once the damaged partition's gate counts", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: gen})
}

// gateCurrentFor reports whether o's gate names the identities and generation under o's term.
func gateCurrentFor(o listenerwire.FanoutOwner, marksID, fanoutID string, gen uint64) bool {
	g := o.Gate
	return g != nil && g.MarksStreamID == marksID && g.FanoutStreamID == fanoutID && g.ReconcileGen == gen && g.Term == o.Term
}

// testwaitOwnerGate waits until partition's owner key records a gate of generation gen under its
// own term.
func testwaitOwnerGate(t *testing.T, w *zeroWorld, partition uint32, gen uint64) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		o, _, ok := w.ownerKey(t, partition)
		if ok && o.Gate != nil && o.Gate.ReconcileGen == gen && o.Gate.Term == o.Term {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("partition %d's owner key records %+v, want a gate of generation %d under its term", partition, o.Gate, gen)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
