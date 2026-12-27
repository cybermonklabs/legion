//go:build natslive

package router_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The omitted-source seam in the read-once arm (scan.Config.Omit, which router.Config carries):
// the router routes a source it selects, which the partition's owner skips, so it is copied nowhere,
// neither the router's stored count nor any decision takes it, and both checkpoints pass it as they
// pass a source routed to no context; a source it does not select is copied, counted and decided as
// before. The seam selects every source on beta, which the context follows. Partition 0 makes its
// one pass at its activation, so no later pass record is a source between the test's reads. The
// session has no presence, so each copy to it owes it a wake, which fan-out stores in
// ENVOY_NOTIFICATIONS on the project's wake lane: a source of its own, which the router routes and
// counts as it counts any other, while the omitted source, copied nowhere, owes none.
func TestAnOmittedSourceIsCopiedNowhereAndBothCheckpointsPassIt(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_omit", 0)
	var got decisions
	cfg := w.config("replica-a")
	cfg.Authority.PassEvery = time.Hour
	cfg.OnDecided = got.take
	cfg.Omit = func(subject string, _ uint64) bool { return subject == beta }
	arm, _ := w.startArm(t, 0, cfg)
	w.awaitAll(t, arm, "replica A to run the router and the partition")
	w.register(t, sid, ctxN(1), alpha, beta)
	w.awaitMarker(t, sid, ctxN(1))
	first := w.topic(t, alpha)
	w.awaitCopies(t, "a source of the followed topic the seam does not select", sid, ctxN(1), first)
	wake := w.awaitWake(t, sid, first)
	w.awaitCheckpoint(t, listenerwire.RouterSlot, wake)
	w.awaitCheckpoint(t, 0, wake)

	t.Run("a selected source", func(t *testing.T) {
		stored := arm.Counts().Stored
		omitted := w.topic(t, beta)
		w.awaitCheckpoint(t, listenerwire.RouterSlot, omitted)
		w.awaitCheckpoint(t, 0, omitted)
		if counted := arm.Counts().Stored; counted != stored {
			t.Errorf("the router's stored count moved from %d to %d at the omitted source %d, want it unchanged", stored, counted, omitted)
		}
		if taken := got.of(omitted); len(taken) != 0 {
			t.Errorf("the decision hook took the omitted source %d as %+v, want nothing", omitted, taken)
		}
		w.requireCopies(t, "once both checkpoints passed the omitted source", sid, ctxN(1), first)
		if wakes := w.wakesAbove(t, sid, omitted); len(wakes) != 0 {
			t.Errorf("ENVOY_NOTIFICATIONS holds wakes of %s at %v above the omitted source %d, want none", sid, wakes, omitted)
		}
	})

	t.Run("a source not selected", func(t *testing.T) {
		stored := arm.Counts().Stored
		kept := w.topic(t, alpha)
		testwait.Until(t, "a copy of the source the seam does not select", func() ([]uint64, bool) {
			copies := w.copiedSources(t, sid, ctxN(1))
			return copies, slices.Contains(copies, kept)
		})
		wake := w.awaitWake(t, sid, kept)
		w.awaitCheckpoint(t, listenerwire.RouterSlot, wake)
		if counted := arm.Counts().Stored; counted != stored+2 {
			t.Errorf("the router's stored count moved from %d to %d at the source %d and the wake %d its copy owes, want two more", stored, counted, kept, wake)
		}
		recipient := protocol.ContextKey{Session: sid, Context: contextOf(t, sid, ctxN(1))}
		testwait.Until(t, "the decision hook to take the source the seam does not select", func() (int, bool) {
			taken := got.of(kept)
			return len(taken), len(taken) == 1 && slices.Contains(taken[0].Recipients, recipient)
		})
	})
}

// awaitWake waits until ENVOY_NOTIFICATIONS holds a wake of sid above seq on the tests' wake lane,
// fails the test unless it holds exactly one, and returns its sequence.
func (w *world) awaitWake(t *testing.T, sid string, seq uint64) uint64 {
	t.Helper()
	wakes := testwait.Until(t, fmt.Sprintf("a wake of %s above %d", sid, seq), func() ([]uint64, bool) {
		wakes := w.wakesAbove(t, sid, seq)
		return wakes, len(wakes) > 0
	})
	if len(wakes) != 1 {
		t.Fatalf("ENVOY_NOTIFICATIONS holds wakes of %s at %v above %d, want one", sid, wakes, seq)
	}
	return wakes[0]
}

// wakesAbove are the sequences of the wakes of sid that ENVOY_NOTIFICATIONS holds above seq on the
// tests' wake lane, read at the stream's leader.
func (w *world) wakesAbove(t *testing.T, sid string, seq uint64) []uint64 {
	t.Helper()
	var out []uint64
	for _, msg := range w.messagesOn(t, bus.Stream, wakeLane(t)) {
		if msg.Sequence <= seq {
			continue
		}
		var item listenerwire.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatalf("the wake at %d is no envelope: %v", msg.Sequence, err)
		}
		var report listenerwire.WakeReport
		if err := json.Unmarshal([]byte(item.Payload), &report); err != nil {
			t.Fatalf("the wake at %d carries no wake report: %v", msg.Sequence, err)
		}
		if report.Session == sid {
			out = append(out, msg.Sequence)
		}
	}
	return out
}
