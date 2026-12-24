//go:build natslive

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The omitted-source seam (scan.Config.Omit): a source it selects skips the core, so it is copied
// nowhere, no count and no decision takes it, and the checkpoint passes it as it passes a source
// routed to no context; a source it does not select is copied, counted and decided as before. The
// seam selects every source on beta, which the context follows. Partition 0 makes its one pass at
// its activation, so no later pass record is a source between the test's reads of its counts.
func TestAnOmittedSourceIsCopiedNowhereAndTheCheckpointPassesIt(t *testing.T) {
	w := startWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_omit", 0)
	var got decisions
	cfg := w.config("replica-a")
	cfg.Authority.PassEvery = time.Hour
	cfg.OnDecided = got.take
	cfg.Omit = func(subject string, _ uint64) bool { return subject == beta }
	a := w.startArm(t, 0, cfg)
	w.awaitOwned(t, a.Arm, "replica A to own the partition")
	w.register(t, sid, ctxN(1), alpha, beta)
	w.awaitMarker(t, sid, ctxN(1))
	first := w.topic(t, alpha)
	w.awaitCopies(t, "a source of the followed topic the seam does not select", sid, ctxN(1), first)
	w.awaitCheckpoint(t, 0, first)

	t.Run("a selected source", func(t *testing.T) {
		stored := a.Counts().Stored
		omitted := w.topic(t, beta)
		w.awaitCheckpoint(t, 0, omitted)
		if counted := a.Counts().Stored; counted != stored {
			t.Errorf("the stored count moved from %d to %d at the omitted source %d, want it unchanged", stored, counted, omitted)
		}
		if taken := got.of(omitted); len(taken) != 0 {
			t.Errorf("the decision hook took the omitted source %d as %+v, want nothing", omitted, taken)
		}
		w.requireCopies(t, "once the checkpoint passed the omitted source", sid, ctxN(1), first)
	})

	t.Run("a source not selected", func(t *testing.T) {
		stored := a.Counts().Stored
		kept := w.topic(t, alpha)
		testwait.Until(t, "a copy of the source the seam does not select", func() ([]uint64, bool) {
			copies := w.copiedSources(t, sid, ctxN(1))
			return copies, slices.Contains(copies, kept)
		})
		w.awaitCheckpoint(t, 0, kept)
		if counted := a.Counts().Stored; counted != stored+1 {
			t.Errorf("the stored count moved from %d to %d at the source %d, want one more", stored, counted, kept)
		}
		recipient := protocol.ContextKey{Session: sid, Context: contextOf(t, sid, ctxN(1))}
		testwait.Until(t, "the decision hook to take the source the seam does not select", func() (int, bool) {
			taken := got.of(kept)
			return len(taken), len(taken) == 1 && slices.Contains(taken[0].Recipients, recipient)
		})
	})
}
