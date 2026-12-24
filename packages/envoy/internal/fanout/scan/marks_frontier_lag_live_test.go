//go:build natslive

package scan_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
)

// laggedOwner is partition 0's owner on a fake clock, its reconcile's listing held, activated step
// by step: stats is its MarkStats before its activation read the checkpoint record.
type laggedOwner struct {
	p     *scan.Partition
	clk   *clocktest.Fake
	stats scan.MarkStats
}

func (w *marksWorld) activateLagged(t *testing.T, holder string) laggedOwner {
	t.Helper()
	o := laggedOwner{clk: clocktest.New(time.Now())}
	listing := newSeamHold(t)
	cfg := w.marksConfig(holder, marksOn())
	cfg.Clock = o.clk
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	conn, proxy := w.rig.ConnectFanout(t, 0)
	ctx := testnats.Context(t)
	a, err := scan.Contend(ctx, conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("contend for partition 0: %v", err)
	}
	t.Cleanup(a.Close)
	o.stats = a.Partition().MarkStats()
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("an acquisition step: %v", err)
		}
	}
	if o.p, err = a.Activate(ctx); err != nil {
		t.Fatalf("activate partition 0: %v", err)
	}
	for done := false; !done; {
		if done, err = o.p.RebuildStep(ctx); err != nil {
			t.Fatalf("a rebuild step: %v", err)
		}
	}
	if err := o.p.Start(ctx); err != nil {
		t.Fatalf("start partition 0: %v", err)
	}
	listing.await(t, "the activation's markcopy.* listing to be held")
	return o
}

// lag is p's ends lag series value now, failing t where p exports none.
func endsLag(t *testing.T, p *scan.Partition, what string) float64 {
	t.Helper()
	stats := p.MarkStats()
	if !stats.EndsLagExported {
		t.Fatalf("%s: the partition exports no ends lag", what)
	}
	return stats.EndsLagSeconds
}

// The ends lag series counts from the frontier on the partition's clock: it rises with the fake
// clock while a hold stands, still counts once the hold ended and until a commit without the field
// lands, and is 0 after; a new owner exports no value before its activation has read the checkpoint
// record; and the partition count is the configuration's.
func TestTheEndsLagSeriesCountsFromTheFrontier(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	o := w.activateLagged(t, "fanout-a")
	ctx := testnats.Context(t)
	if o.stats.EndsLagExported {
		t.Fatalf("before its activation read the checkpoint record the owner exports the ends lag %v", o.stats.EndsLagSeconds)
	}
	if stats := o.p.MarkStats(); stats.Partitions != 1 {
		t.Fatalf("the partition count reads %d, want the configuration's 1", stats.Partitions)
	}
	frontier, set := o.p.EndsFrontier()
	if !set {
		t.Fatal("no frontier during the activation's hold")
	}
	first := endsLag(t, o.p, "during the activation's hold")
	if want := o.clk.Now().Sub(frontier).Seconds(); math.Abs(first-want) > 1e-6 {
		t.Fatalf("the ends lag is %v, want the clock less the frontier, %v", first, want)
	}
	o.clk.Advance(10 * time.Minute)
	if risen := endsLag(t, o.p, "ten minutes on"); math.Abs(risen-first-600) > 1e-6 {
		t.Fatalf("ten minutes on the fake clock the ends lag is %v, want %v", risen, first+600)
	}
	o.p.PostRestore("", scan.RestoreChange{Listed: true})
	o.p.DrainMarks(ctx)
	if _, set := o.p.EndsFrontier(); set {
		t.Fatal("the frontier is still set once the activation's hold ended")
	}
	if kept := endsLag(t, o.p, "once the hold ended, before a commit without the field"); kept <= first {
		t.Fatalf("before a commit without the field landed the ends lag is %v, want it still counted from the stored frontier", kept)
	}
	if err := o.p.CommitStep(ctx); err != nil {
		t.Fatalf("the commit step: %v", err)
	}
	if zero := endsLag(t, o.p, "once a commit without the field landed"); zero != 0 {
		t.Fatalf("once a commit without the field landed the ends lag is %v, want 0", zero)
	}
}

// A takeover while the deposed owner's frontier is stored: the new owner's record keeps that
// frontier; the deposed owner, which then holds nothing, has its commit without the field refused
// by the owner-key condition, so the record keeps the frontier, and keeps exporting the stored
// frontier's lag.
func TestADeposedOwnersCommitLeavesTheFrontier(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, shortLiveness)
	a := w.activateLagged(t, "fanout-a")
	ctx := testnats.Context(t)
	stored, set := a.p.EndsFrontier()
	if !set || !w.committedFrontier(t, 0).Equal(stored) {
		t.Fatalf("the first owner's frontier is %s (set %t) and its record carries %s, want it set and carried", stored, set, w.committedFrontier(t, 0))
	}
	a.p.Close()

	listing := newSeamHold(t)
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	b := w.stepped(t, cfg)
	if got, _ := b.EndsFrontier(); !got.Equal(stored) {
		t.Fatalf("the new owner's frontier is %s, want the record's %s", got, stored)
	}

	a.p.PostRestore("", scan.RestoreChange{Listed: true})
	a.p.DrainMarks(ctx)
	if _, set := a.p.EndsFrontier(); set {
		t.Fatal("the deposed owner still holds its frontier once its hold ended")
	}
	if err := a.p.CommitStep(ctx); err == nil {
		t.Fatal("the deposed owner's commit without the field landed, want it refused by the owner-key condition")
	}
	if got := w.committedFrontier(t, 0); !got.Equal(stored) {
		t.Fatalf("after the deposed owner's refused commit the record carries %s, want the frontier %s", got, stored)
	}
	a.clk.Advance(time.Hour)
	if lag, want := endsLag(t, a.p, "the deposed owner"), a.clk.Now().Sub(stored).Seconds(); math.Abs(lag-want) > 1e-6 {
		t.Fatalf("the deposed owner exports the ends lag %v, want the stored frontier's, %v", lag, want)
	}
}
