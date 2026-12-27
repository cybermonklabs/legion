//go:build natslive

package scan_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// requireCopying checks that partition 0 stores sid's mail with Nats-TTL: 72h and that its
// checkpoint passes it.
func (w *zeroWorld) requireCopying(t *testing.T, sid string) {
	t.Helper()
	c := w.owned(t, sid, ctxN(1), 1)
	seq := w.directMail(t, sid)
	for i, m := range w.awaitMailboxCopies(t, c, 1) {
		if got := natsgo.Header(m.Header).Get(native.HeaderNatsTTL); got != native.FanoutCopyTTL {
			t.Fatalf("copy %d of %s carries Nats-TTL %q, want %q", i, sid, got, native.FanoutCopyTTL)
		}
	}
	testwait.Until(t, "partition 0's checkpoint to pass "+sid+"'s mail", func() (uint64, bool) {
		at := w.checkpoint(t, 0)
		return at, at >= seq
	})
}

// requireRefusedOff marks sid and checks the mark is answered refused: off with no record written.
func (w *zeroWorld) requireRefusedOff(t *testing.T, what, sid string) {
	t.Helper()
	id, _ := w.mark(t, sid, 1, 1)
	answer := w.awaitAnswer(t, sid, id)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalOff {
		t.Fatalf("%s the mark is answered %+v, want refused: off", what, answer)
	}
	if _, _, ok := w.record(t, sid); ok {
		t.Fatalf("%s a record of %s stands, want none", what, sid)
	}
}

// deleteEndDurable deletes partition's end durable as the operator.
func (w *marksWorld) deleteEndDurable(t *testing.T, partition uint32) {
	t.Helper()
	stream := "KV_" + native.EndsBucket
	if err := w.ops.JetStream(stream).DeleteConsumer(testnats.Context(t), stream, scan.EndReaderConsumerConfig(partition).Durable); err != nil {
		t.Fatalf("delete partition %d's end durable: %v", partition, err)
	}
}

// provisionEndDurable makes partition's end durable again as the operator.
func (w *marksWorld) provisionEndDurable(t *testing.T, partition uint32) {
	t.Helper()
	stream := "KV_" + native.EndsBucket
	if _, err := w.ops.JetStream(stream).CreateConsumer(testnats.Context(t), stream, scan.EndReaderConsumerConfig(partition)); err != nil {
		t.Fatalf("make partition %d's end durable: %v", partition, err)
	}
}

func TestBeforeTheBucketsMarksAreRefusedOff(t *testing.T) {
	t.Parallel()

	t.Run("envoy_session_ends missing: refused off, copying on, marks-reconciled naming both", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusNotFound})
		deleteStream(t, w, "KV_"+native.EndsBucket)
		sid := w.sessionIn(t, "ses_before", 0)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming both identities and the held generation", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
		w.requireCopying(t, sid)
		w.requireRefusedOff(t, "with envoy_session_ends missing", sid)
	})

	t.Run("the end durable missing: refused off", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: marksobjectNone})
		w.deleteEndDurable(t, 0)
		sid := w.sessionIn(t, "ses_durable", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.requireRefusedOff(t, "with the end durable missing", sid)
	})

	t.Run("a planted wake-key with no mark bucket and no marks-identity under none", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{object: marksobjectNone})
		rev := w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, true))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		w.awaitReconciled(t, "marks-reconciled naming envoy_fanout alone, no gate", native.MarksReconciled{FanoutStreamID: w.streamIdentity(t, "KV_"+native.FanoutBucket)})
		awaitPlanted(t, r.Partition, "planted_key naming the planted wake-key", native.WakeKeyKey)
		if _, now, ok := w.key(t, native.FanoutBucket, native.WakeKeyKey); !ok || now != rev {
			t.Fatalf("the planted wake-key stands at %d (found %t), want it kept at %d", now, ok, rev)
		}
	})

	t.Run("a planted wake-key and copy beside envoy_session_marks, envoy_session_ends missing", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: marksobjectNone})
		deleteStream(t, w, "KV_"+native.EndsBucket)
		w.plantFanout(t, native.WakeKeyKey, plantedWakeKey(t, false))
		const copyKey = native.MarkCopyKeyPrefix + "ses_planted_0"
		w.plantFanout(t, copyKey, copyValue(t, "ses_planted_0", 1))
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		marksID, fanoutID := w.streamIdentity(t, "KV_"+native.MarksBucket), w.streamIdentity(t, "KV_"+native.FanoutBucket)
		w.awaitReconciled(t, "marks-reconciled naming both identities, no gate", native.MarksReconciled{MarksStreamID: marksID, FanoutStreamID: fanoutID})
		awaitPlanted(t, r.Partition, "planted_key naming the planted wake-key and copy", copyKey, native.WakeKeyKey)
		if keys := w.markFamilyKeys(t); !slices.Equal(keys, []string{copyKey, native.WakeKeyKey}) {
			t.Fatalf("envoy_fanout's mark-work keys are %v, want the planted ones, removed by nothing", keys)
		}
	})

	t.Run("an emptied envoy_fanout beside a missing envoy_session_marks with the object present", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, object: http.StatusOK})
		sid := w.sessionIn(t, "ses_held_restore", 0)
		w.owned(t, sid, ctxN(1), 1)
		r := w.start(t, 0, w.marksConfig("replica-0", w.marks(t, true)), 0, nil)
		testwait.Until(t, "the start guard to answer", func() (scan.GuardAnswer, bool) {
			a := r.MarkStats().GuardLastAnswer
			return a, a == scan.GuardAnswered
		})
		awaitGate(t, r.Partition)
		settled, ok := w.reconciled(t)
		if !ok || settled.MarksStreamID == "" {
			t.Fatalf("marks-reconciled reads %+v (found %t) before the loss, want it naming both stores", settled, ok)
		}
		// A held restore left envoy_session_marks absent and envoy_fanout empty of wake-key.
		deleteStream(t, w, "KV_"+native.MarksBucket)
		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
		awaitWithin(t, 15*time.Second, nil, 0, "the gate to hold the marks under section 6", func() (scan.GateAnswer, bool) {
			a := r.MarksGate().MarksOn(testnats.Context(t))
			return a, a == scan.GateAnswer(scan.Held{})
		})
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "with envoy_session_marks missing and the object present", sid, id, 3*time.Second)
		if m, ok := w.reconciled(t); !ok || m != settled {
			t.Fatalf("marks-reconciled reads %+v (found %t) with envoy_session_marks missing and the object present, want it as it stood, %+v", m, ok, settled)
		}
	})
}
