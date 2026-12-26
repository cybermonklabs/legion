//go:build natslive

package scan_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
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

// deleteEndDurable deletes partition 0's end durable as the operator.
func deleteEndDurable(t *testing.T, w *zeroWorld) {
	t.Helper()
	stream := "KV_" + native.EndsBucket
	if err := w.ops.JetStream(stream).DeleteConsumer(testnats.Context(t), stream, "envoy-fanout-"+native.EndsBucket+"-p0"); err != nil {
		t.Fatalf("delete partition 0's end durable: %v", err)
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
		deleteEndDurable(t, w)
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
		w := startZeroWorld(t, zeroOptions{marks: true, ends: true, wake: true, object: http.StatusOK})
		sid := w.sessionIn(t, "ses_held_restore", 0)
		w.owned(t, sid, ctxN(1), 1)
		create := newSeamHold(t)
		defer create.Release()
		cfg := w.marksConfig("replica-0", w.marks(t, true))
		cfg.MarksHooks.AtZeroStep = func(step string) {
			if step == "wake-key-create" {
				create.wait()
			}
		}
		r := w.start(t, 0, cfg, 0, nil)
		testwait.Until(t, "the start guard to answer", func() (scan.GuardAnswer, bool) {
			a := r.MarkStats().GuardLastAnswer
			return a, a == scan.GuardAnswered
		})
		deleteStream(t, w, "KV_"+native.MarksBucket)
		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
		awaitWithin(t, 15*time.Second, nil, 0, "the gate to hold the marks under section 6", func() (scan.GateAnswer, bool) {
			a := r.MarksGate().MarksOn(testnats.Context(t))
			return a, a == scan.GateAnswer(scan.Held{})
		})
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "with envoy_session_marks missing and the object present", sid, id, 3*time.Second)
	})
}

func TestBeforeTheBucketsMarksAreRefusedOffKeepsDeliveryAndAbsence(t *testing.T) {
	t.Parallel()
	w := startZeroWorld(t, zeroOptions{object: marksobjectNone})
	sid := w.sessionIn(t, "ses_before_absence", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	clk := clocktest.New(time.Now())
	var projects projectWakeLog
	cfg := w.marksConfig("replica-0", w.marks(t, true))
	cfg.Clock, cfg.CheckpointEvery, cfg.AbsenceBound = clk, 100*time.Millisecond, 3*time.Second
	cfg.MarksHooks.ProjectWakeDecided = projects.take
	r := w.start(t, 0, cfg, 0, nil)
	w.awaitRegistered(t, c)
	w.awaitFirstWeighing(t, clk)
	first := w.directMail(t, sid)
	msg := w.awaitFirstCopy(t, clk, c)
	if ttl := natsgo.Header(msg.Header).Get(native.HeaderNatsTTL); ttl != native.FanoutCopyTTL {
		t.Fatalf("the copy before the buckets carries Nats-TTL %q, want %q", ttl, native.FanoutCopyTTL)
	}
	awaitWithin(t, 5*time.Second, clk, 50*time.Millisecond, "the checkpoint to pass the copy before the buckets", func() (uint64, bool) {
		at := w.checkpoint(t, 0)
		return at, at >= first
	})
	awaitWithin(t, 5*time.Second, nil, 0, "a decided project wake before the buckets", func() ([]protocol.Write, bool) {
		wakes := projects.of(sid)
		return wakes, len(wakes) > 0
	})
	revision := w.headRevision(t, sid, c.Ctx)
	awaitWithin(t, 5*time.Second, clk, 100*time.Millisecond, "the absent context's retirement request before the buckets", func() ([]uint64, bool) {
		requests := w.retirementsOf(t, sid)[c.Ctx]
		return requests, slices.Contains(requests, revision)
	})
	next := w.directMail(t, sid)
	awaitWithin(t, 5*time.Second, clk, 50*time.Millisecond, "copying and checkpoint progress after the absence request before the buckets", func() (int, bool) {
		copies := w.mailboxCopies(t, c)
		return len(copies), len(copies) >= 2 && w.checkpoint(t, 0) >= next
	})
	gate := r.MarksGate().MarksOn(testnats.Context(t))
	if _, off := gate.(scan.Off); !off {
		t.Fatalf("the gate before the buckets is %#v, want Off", gate)
	}
	if err := r.Err(); err != nil {
		t.Fatalf("the owner stopped before the buckets: %v", err)
	}
}
