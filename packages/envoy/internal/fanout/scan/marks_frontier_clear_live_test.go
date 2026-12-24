//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
)

// steppedHeld activates a stepped partition 0 of the world's marks configuration whose reconcile
// holds its activation's markcopy.* listing, and answers it once that listing is held.
func (w *marksWorld) steppedHeld(t *testing.T) *scan.Partition {
	t.Helper()
	listing := newSeamHold(t)
	config := w.marksConfig("fanout-a", marksOn())
	config.MarksHooks.BeforeMarkcopyListing = listing.wait
	p := w.stepped(t, config)
	listing.await(t, "the activation's markcopy.* listing to be held")
	return p
}

// A hold ends and no source arrives: the next commit lands at the same checkpoint and leaves the
// field out.
func TestAClearedFrontierLandsWithoutANewSource(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	p := w.steppedHeld(t)
	ctx := testnats.Context(t)
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step: %v", err)
	}
	held, ok := w.checkpointRecord(t, 0)
	if !ok || held.EndsFrontierAt.IsZero() {
		t.Fatalf("the checkpoint during the activation's hold is %+v (found %t), want it to carry the frontier", held, ok)
	}
	p.PostRestore("", scan.RestoreChange{Listed: true})
	p.DrainMarks(ctx)
	if p.HoldsEnds() {
		t.Fatal("the partition holds its ends once the listing returned with no session")
	}
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step once the hold ended: %v", err)
	}
	cleared, _ := w.checkpointRecord(t, 0)
	if cleared.SourceSeq != held.SourceSeq || !cleared.EndsFrontierAt.IsZero() {
		t.Fatalf("the commit once the hold ended, with no new source, is %+v; want the checkpoint at %d with the field left out", cleared, held.SourceSeq)
	}
}

// Once a commit has left the field out, a hold that begins later takes the owed time at its start,
// at or after the time the earlier hold ended: here the stored time of a source the partition owes
// then, stored after the earlier hold ended.
func TestALaterHoldSetsAFreshFrontier(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	p := w.steppedHeld(t)
	ctx := testnats.Context(t)
	earlier, _ := p.EndsFrontier()
	p.PostRestore("", scan.RestoreChange{Listed: true})
	p.DrainMarks(ctx)
	stepThrough(t, p, w.lastSeq(t))
	if left := w.committedFrontier(t, 0); !left.IsZero() {
		t.Fatalf("the commit once the activation's hold ended carries the frontier %s, want the field left out", left)
	}
	ended := time.Now()

	owed := w.directMail(t, w.sessionIn(t, "ses_later_hold", 0))
	p.ShutGate(true)
	p.DrainMarks(ctx)
	later, set := p.EndsFrontier()
	if !set || later.Before(ended) || later.After(w.storedAt(t, owed)) || later.Equal(earlier) {
		t.Fatalf("a hold begun after the field was left out sets the frontier %s (set %t), want a fresh time from %s, when the earlier hold had ended, to %s, the stored time of the source owed at its start", later, set, ended, w.storedAt(t, owed))
	}
	if err := p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step under the later hold: %v", err)
	}
	if got := w.committedFrontier(t, 0); !got.Equal(later) {
		t.Fatalf("the commit under the later hold carries %s, want %s", got, later)
	}
}
