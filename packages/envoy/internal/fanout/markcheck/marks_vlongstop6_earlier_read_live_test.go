//go:build natslive

package markcheck

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMarksVLongStop6EarlierAbsentReadSettlesFromLaterCreate(t *testing.T) {
	t.Parallel()
	t.Log("scope: real earlier absent-read ordering, original create acknowledgement and stale commit refusal, and later exact-record settlement; not K-length head collection or continuous actual-alert firing")
	r := StartRig(t, RigOptions{})
	original := startSixthOriginal(t, r, "fanout-1")
	defer original.pause.Release()
	r.AwaitMarksOn(t, original.f)
	contexts := []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, contexts...)
	holdCreate := original.writes.HoldRecordWrite(heldSession)
	defer holdCreate.Release()
	_, p := r.Mark(t, heldSession, 1, 1)
	testwait.Receive(t, "the original create to be held after its copy", holdCreate.Held())
	for i := range vcopyPastBound {
		if _, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_6_earlier_read_filler", []byte(`{"test":"earlier read past bound `+strconv.Itoa(i)+`"}`)); err != nil {
			t.Fatalf("store filler %d: %v", i, err)
		}
	}
	r.AwaitCheckpointPast(t, 0, p)
	original.pauseOriginal(t, r)

	takeoverFanout := r.StartFanout(t, 1, r.FanoutOptions("fanout-2"))
	takeover := sixthCapture(t, r, takeoverFanout)
	takeover.awaitPending(t, r, "short-takeover-pending")
	original.requireAlive(t, r, "short-after-takeover")
	takeoverFanout.Stop(t)

	reads := newSixthRecordReads(t)
	defer reads.hold.Release()
	opts := reads.options(r.FanoutOptions("fanout-3"))
	f := r.StartFanout(t, 1, opts)
	current := sixthCapture(t, r, f)
	current.awaitPending(t, r, "short-current-pending")
	reads.armAndAwait(t, r, current)
	fence := current.fence(t, r, opts, time.Time{})
	current.requireFenceInterval(t, r, "short-current-absent-hook-admitted", fence)
	frontier := awaitFrontier(t, r, "the short current acquisition's ends frontier", 0)
	cpWatch := &KeyWatch{}
	r.WatchKeys(t, cpWatch, native.FanoutBucket, listenerwire.CheckpointKey(0))

	fence = sixthFenceNow(t, r, fence)
	current.requireFenceInterval(t, r, "short-before-original-create-release", fence)
	reads.requireHeld(t, r, current, "short-before-original-create-release")
	mark := original.ordinary.Mark()
	holdCreate.Release()
	landed := sixthRequireLandedCreate(t, r, original, current)
	reads.requireHeld(t, r, current, "short-create-acknowledged-read-still-held")
	original.requireAlive(t, r, "short-before-original-loop-release")
	fence = sixthFenceNow(t, r, fence)
	current.requireFenceInterval(t, r, "short-before-original-loop-release", fence)
	original.pause.Release()
	original.requireRefusal(t, r, current, frontier, mark)
	reads.requireHeld(t, r, current, "short-original-refused-read-still-held")
	for _, w := range checkpointWrites(t, cpWatch, 0) {
		if w.Checkpoint.EndsFrontierAt.IsZero() {
			t.Fatalf("checkpoint at %s cleared the frontier while the absent response stayed held: %+v", w.At, w.Checkpoint)
		}
	}
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("after original refusal: checkpoint=%+v found=%t, want frontier %s", cp, ok, frontier)
	}
	fence = sixthFenceNow(t, r, fence)
	current.requireFenceInterval(t, r, "short-before-absent-read-release", fence)
	reads.releaseAndAwaitSettlement(t, r, current, landed)
	current.phase(t, r, "short-later-record-read-settled", nil)
}
