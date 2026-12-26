//go:build natslive

package markcheck

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMarksVLongStop6OriginalTermCheckpointRefusal(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	original := startSixthOriginal(t, r, "fanout-1")
	defer original.pause.Release()
	r.AwaitMarksOn(t, original.f)
	contexts := []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, contexts...)
	holdCreate := original.writes.HoldRecordWrite(heldSession)
	defer holdCreate.Release()
	_, p := r.Mark(t, heldSession, 1, 1)
	testwait.Receive(t, "the original acquisition's create of A to be held after its copy", holdCreate.Held())
	for i := range vcopyPastBound {
		if _, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_6_short_filler", []byte(`{"test":"short past bound `+strconv.Itoa(i)+`"}`)); err != nil {
			t.Fatalf("store filler %d: %v", i, err)
		}
	}
	r.AwaitCheckpointPast(t, 0, p)

	original.pauseOriginal(t, r)
	optsB := r.FanoutOptions("fanout-2")
	reads := newVcopyHold(t)
	defer reads.Release()
	var holdTarget atomic.Pointer[scan.Partition]
	var b *Fanout
	optsB.Marks.TestHooks = &service.MarksTestHooks{Writes: store.MarkWriteHooks{AfterRecordRead: func(sid string) {
		if target := holdTarget.Load(); sid == heldSession && target != nil && target.Err() == nil && b != nil && b.Owner(0) == target {
			reads.wait()
		}
	}}}
	b = r.StartFanout(t, 1, optsB)
	current := sixthCapture(t, r, b)
	current.awaitPending(t, r, "takeover-reconcile-pending")
	original.requireAlive(t, r, "after-takeover")
	frontier := awaitFrontier(t, r, "the takeover acquisition to carry the ends frontier", 0)
	fence := current.fence(t, r, optsB, time.Time{})
	current.phase(t, r, "takeover-before-original-release", &fence)

	cpWatch := &KeyWatch{}
	r.WatchKeys(t, cpWatch, native.FanoutBucket, listenerwire.CheckpointKey(0))
	mark := original.ordinary.Mark()
	current.requireCurrent(t, r, "arming-short-current-record-read")
	holdTarget.Store(current.p)
	holdCreate.Release()
	sixthRequireLandedCreate(t, r, original, current)
	original.requireAlive(t, r, "before-original-release")
	original.pause.Release()
	original.requireRefusal(t, r, current, frontier, mark)
	testwait.Until(t, "the captured takeover acquisition's pending record read", func() (string, bool) {
		current.requireCurrent(t, r, "short-current-record-read-held")
		select {
		case <-reads.reached:
			return "the captured takeover acquisition's record read is held", true
		default:
			return "the captured takeover acquisition has not reached the held read", false
		}
	})
	for _, w := range checkpointWrites(t, cpWatch, 0) {
		if w.Checkpoint.EndsFrontierAt.IsZero() {
			t.Fatalf("a checkpoint commit at %s cleared the frontier during the short refusal proof: %+v", w.At, w.Checkpoint)
		}
	}
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("after the original term's refused checkpoint, stored checkpoint=%+v (found %t), want frontier %s kept", cp, ok, frontier)
	}
	current.phase(t, r, "short-before-current-read-release", &fence)
	reads.Release()
}
