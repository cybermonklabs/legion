//go:build natslive

// The helpers the reconcile's tests share: the identity records and marks-reconciled planted as
// partition 0 writes them, and the reads of a partition's gate and reconcile.

package scan_test

import (
	"context"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantReconciled plants both stores' identity records naming the current identities,
// reconcile-gen at generation 0 ended, and marks-reconciled naming both identities and that
// generation, as partition 0 leaves a reconciled stack: an activation on it is a plain start.
func (w *marksWorld) plantReconciled(t *testing.T) {
	t.Helper()
	w.plantIdentities(t, w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket), 0)
}

// plantIdentities plants marks-identity naming marks and fanout-identity naming fanout,
// reconcile-gen at generation gen ended, and marks-reconciled naming both and gen.
func (w *marksWorld) plantIdentities(t *testing.T, marks, fanout string, gen uint64) {
	t.Helper()
	encode := func(what string, value []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return value
	}
	marksID, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: marks})
	w.put(t, native.FanoutBucket, native.MarksIdentityKey, encode(native.MarksIdentityKey, marksID, err))
	fanoutID, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: fanout})
	w.put(t, native.MarksBucket, native.FanoutIdentityKey, encode(native.FanoutIdentityKey, fanoutID, err))
	generation, err := native.EncodeReconcileGen(native.ReconcileGen{Generation: gen, Ended: true})
	w.put(t, native.MarksBucket, native.ReconcileGenKey, encode(native.ReconcileGenKey, generation, err))
	reconciled, err := native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: marks, FanoutStreamID: fanout, Generation: gen})
	w.put(t, native.FanoutBucket, native.MarksReconciledKey, encode(native.MarksReconciledKey, reconciled, err))
}

// putCopy puts c as sid's copy into envoy_fanout as the operator, and returns its revision.
func (w *marksWorld) putCopy(t *testing.T, sid string, c native.MarkCopy) uint64 {
	t.Helper()
	value, err := native.EncodeMarkCopy(c)
	if err != nil {
		t.Fatalf("encode the copy of %s: %v", sid, err)
	}
	return w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, value)
}

// putMarkRecord puts rec as sid's record into envoy_session_marks as the operator, and returns its
// revision.
func (w *marksWorld) putMarkRecord(t *testing.T, sid string, rec native.MarkRecord) uint64 {
	t.Helper()
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the record of %s: %v", sid, err)
	}
	return w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, value)
}

// deleteKey puts a key-value delete marker on key of bucket as the operator, so the key reads
// missing.
func (w *marksWorld) deleteKey(t *testing.T, bucket, key string) {
	t.Helper()
	msg := &natsgo.Msg{Subject: "$KV." + bucket + "." + key, Header: natsgo.Header{"KV-Operation": []string{"DEL"}}}
	if _, err := w.ops.JetStream("KV_"+bucket).PublishMsg(testnats.Context(t), msg); err != nil {
		t.Fatalf("delete %s of %s: %v", key, bucket, err)
	}
}

// reconciled is marks-reconciled as envoy_fanout's leader holds it, false for none.
func (w *marksWorld) reconciled(t *testing.T) (native.MarksReconciled, bool) {
	t.Helper()
	value, ok := w.fanoutKey(t, native.MarksReconciledKey)
	if !ok {
		return native.MarksReconciled{}, false
	}
	m, err := native.DecodeMarksReconciled(value)
	return m, err == nil
}

// awaitReconciled waits until marks-reconciled names marks as envoy_session_marks' identity and p's
// gate answers On again.
func (w *marksWorld) awaitReconciled(t *testing.T, p *scan.Partition, marks string) {
	t.Helper()
	testwait.Until(t, "marks-reconciled to name envoy_session_marks' identity "+marks, func() (native.MarksReconciled, bool) {
		m, ok := w.reconciled(t)
		return m, ok && m.MarksStreamID == marks
	})
	awaitGate(t, p)
}

// repairMarks restores envoy_session_marks from snap under the writer hold over proxy, a repair of
// the bucket alone where alone, lifts the hold, waits until the reconcile under the new identity
// has opened p's gate, and answers the new identity.
func (w *marksWorld) repairMarks(t *testing.T, p *scan.Partition, proxy *testnats.Proxy, snap fanouttest.BucketSnapshot, opts fanouttest.RestoreMarksOptions) string {
	t.Helper()
	opts.Proxies = []*testnats.Proxy{proxy}
	restore := fanouttest.RestoreMarks(t, w.ops, snap, opts)
	restore.Lift()
	marks := w.streamIdentity(t, "KV_"+native.MarksBucket)
	w.awaitReconciled(t, p, marks)
	return marks
}

// restoreWakeAt is the stored time of the restore wake on the owner's lane that names marks as
// envoy_session_marks' new identity, false for none.
func (w *marksWorld) restoreWakeAt(t *testing.T, marks string) (time.Time, bool) {
	t.Helper()
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err == nil && m.MarksRestored != nil && m.MarksRestored.Bucket == native.MarksBucket && m.MarksRestored.StreamID == marks {
			return msg.Time, true
		}
	}
	return time.Time{}, false
}

// fanoutKeyAt is key's value in envoy_fanout and its stored time, read at the leader; false for none.
func (w *marksWorld) fanoutKeyAt(t *testing.T, key string) (bus.SubjectMessage, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+key)
	if err != nil {
		return bus.SubjectMessage{}, false
	}
	return msg, true
}

// marksKey is key's value in envoy_session_marks, read at its leader; false for none.
func (w *marksWorld) marksKey(t *testing.T, key string) ([]byte, bool) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.MarksBucket+"."+key)
	if err != nil {
		return nil, false
	}
	return msg.Data, true
}

// activateVia is world.activate with before run on the owner's proxy, which carries its storage and
// pinned connections, before the activation sends anything.
func (w *marksWorld) activateVia(t *testing.T, cfg scan.Config, before func(*testnats.Proxy)) *activated {
	t.Helper()
	conn, proxy := w.rig.ConnectFanout(t, 0)
	before(proxy)
	p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 as %s: %v", cfg.Holder, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	a := &activated{Partition: p, conn: conn, proxy: proxy}
	var once sync.Once
	a.stop = func() {
		once.Do(func() {
			cancel()
			<-done
			p.Close()
		})
	}
	t.Cleanup(a.stop)
	return a
}
