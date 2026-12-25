//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// plantLowestHeld rewrites partition 0's committed checkpoint to name seq, under ENVOY_NOTIFICATIONS'
// identity, as its lowest held source. It stands for the write of INFRA-8633's part (8): the
// checkpoint an owner commits while its session hold keeps seq unstored, which no owner in this
// tree writes yet.
func (w *marksWorld) plantLowestHeld(t *testing.T, seq uint64) {
	t.Helper()
	checkpoint, ok := w.checkpointRecord(t, 0)
	if !ok {
		t.Fatal("partition 0 has no committed checkpoint to name a held source in")
	}
	checkpoint.LowestHeldStreamID, checkpoint.LowestHeldSeq = w.notifications, &seq
	value, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatalf("encode the checkpoint naming the held source %d: %v", seq, err)
	}
	w.put(t, topology.FanoutStateBucket, listenerwire.CheckpointKey(0), value)
}

// heldBelowCheckpoint runs owner fanout-a stepped until it has committed every source, a source of
// one session among them, and closes it; it answers that source's sequence.
func (w *marksWorld) heldBelowCheckpoint(t *testing.T, cfg scan.Config) uint64 {
	t.Helper()
	a := w.stepped(t, cfg)
	drainUntil(t, a, "the earlier owner's activation hold to end", false)
	held := w.directMail(t, w.sessionIn(t, "ses_lowest_held", 0))
	w.directMail(t, w.sessionIn(t, "ses_lowest_later", 0))
	stepThrough(t, a, w.lastSeq(t))
	a.Close()
	return held
}

// The ends frontier takes the lowest held source the committed checkpoint names, a source of
// another session that INFRA-8633's session hold keeps below the checkpoint: at an activation it is
// that source's stored time, before the first source above the checkpoint, and a commit that names
// the source no longer, as one after INFRA-8633 released it does, keeps the frontier; and the same
// at a hold that begins later while fan-out runs.
func TestTheEndsFrontierTakesTheLowestHeldSource(t *testing.T) {
	t.Parallel()

	// The earlier owner's checkpoint naming the held source is planted (plantLowestHeld), standing
	// for INFRA-8633's part (8) write.
	t.Run("at an activation", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		held := w.heldBelowCheckpoint(t, w.marksConfig("fanout-a", marksOn()))
		w.plantLowestHeld(t, held)
		listing := newSeamHold(t)
		config := w.marksConfig("fanout-b", marksOn())
		config.MarksHooks.BeforeMarkcopyListing = listing.wait
		b := w.stepped(t, config)
		at, set := b.EndsFrontier()
		if want := w.storedAt(t, held); !set || !at.Equal(want) {
			t.Fatalf("the activation's frontier is %s (set %t), want the stored time %s of the lowest held source %d", at, set, want, held)
		}
		if err := b.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the new owner's commit step: %v", err)
		}
		committed, _ := w.checkpointRecord(t, 0)
		if committed.LowestHeldSeq != nil || !committed.EndsFrontierAt.Equal(at) {
			t.Fatalf("the new owner's commit, which names no held source, is %+v; want it to carry the frontier %s", committed, at)
		}
		listing.Release()
	})

	t.Run("at a hold that begins later while fan-out runs", func(t *testing.T) {
		t.Skip("waits on INFRA-8633's part (8): the owner's checkpoint commits writing lowest_held_stream_id and lowest_held_seq")
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_lowest_running", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		p := w.stepped(t, w.boundConfig("fanout-a", marksOn(), 0))
		ctx := testnats.Context(t)
		drainUntil(t, p, "the activation's hold to end", false)
		stepThrough(t, p, w.lastSeq(t))
		held := w.directMail(t, sid)
		p.HoldSession(sid, protocol.HoldUnavailable, c.Ctx, protocol.Position{StreamID: w.notifications, Seq: held}, time.Now())
		stepThrough(t, p, w.directMail(t, w.sessionIn(t, "ses_lowest_running_later", 0)))
		if committed, _ := w.checkpointRecord(t, 0); committed.LowestHeldSeq == nil || *committed.LowestHeldSeq != held {
			t.Fatalf("the owner's commit with %s held at %d is %+v, want it to name that source as its lowest held", sid, held, committed)
		}
		p.ShutGate(true)
		p.DrainMarks(ctx)
		at, set := p.EndsFrontier()
		if want := w.storedAt(t, held); !set || at.After(want) {
			t.Fatalf("a hold begun while running sets the frontier %s (set %t), want at or before the stored time %s of the lowest held source %d", at, set, want, held)
		}
		p.EndHoldCause(sid, protocol.HoldUnavailable, c.Ctx)
		stepThrough(t, p, w.lastSeq(t))
		if got, _ := p.EndsFrontier(); !got.Equal(at) {
			t.Fatalf("once INFRA-8633 released the source the frontier is %s, want it kept at %s", got, at)
		}
		if committed := w.committedFrontier(t, 0); !committed.Equal(at) {
			t.Fatalf("once INFRA-8633 released the source the commit carries the frontier %s, want %s", committed, at)
		}
	})
}
