//go:build natslive

package scan_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The gate's last step writes fanout-identity naming envoy_fanout's identity and the identity of
// envoy_session_marks it was written under, after marks-identity and before marks-reconciled names
// both: a restore of envoy_session_marks gives that bucket a new identity, which the reconcile's
// fanout-identity then names, though envoy_fanout's identity did not change.
func TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{marks: true, wake: true, ends: true, reconciled: true, object: http.StatusOK})
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
	awaitGate(t, r.Partition)
	kw := &keyWatch{}
	w.watchKeys(t, kw, native.FanoutBucket, native.MarksReconciledKey, native.MarksIdentityKey)
	restore := fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{r.proxy}})
	w.watchKeys(t, kw, native.MarksBucket, native.FanoutIdentityKey)
	restore.Lift()
	marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
	w.awaitReconciled(t, "marks-reconciled naming the restore's identity", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID, Generation: restore.Generation.Generation + 1})

	data, _, ok := w.key(t, native.MarksBucket, native.FanoutIdentityKey)
	if !ok {
		t.Fatalf("fanout-identity reads missing after the reconcile")
	}
	rec, err := native.DecodeFanoutIdentityRecord(data)
	if err != nil {
		t.Fatalf("decode fanout-identity: %v", err)
	}
	if want := (native.FanoutIdentityRecord{StreamID: fanoutID, MarksStreamID: marksID}); rec != want {
		t.Fatalf("after the reconcile fanout-identity reads %+v, want %+v: envoy_fanout's identity, written under the restored identity of envoy_session_marks", rec, want)
	}
	var order []string
	for _, s := range kw.seen() {
		switch s.key {
		case native.FanoutBucket + "/" + native.MarksIdentityKey:
			if m, err := native.DecodeIdentityRecord(s.data); err == nil && m.StreamID == marksID {
				order = append(order, "marks-identity")
			}
		case native.MarksBucket + "/" + native.FanoutIdentityKey:
			if f, err := native.DecodeFanoutIdentityRecord(s.data); err == nil && f.MarksStreamID == marksID {
				order = append(order, "fanout-identity")
			}
		case native.FanoutBucket + "/" + native.MarksReconciledKey:
			if m, err := native.DecodeMarksReconciled(s.data); err == nil && m.MarksStreamID == marksID {
				order = append(order, "marks-reconciled")
			}
		}
	}
	if want := []string{"marks-identity", "fanout-identity", "marks-reconciled"}; !slices.Equal(compact(order), want) {
		t.Fatalf("the gate's last step wrote %v, want %v (every write seen: %v)", order, want, kw.keys())
	}
}
