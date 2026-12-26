//go:build natslive

package scan_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// steppedHeldAs is steppedHeld as holder, with cfg's hooks.
func (w *marksWorld) steppedHeldAs(t *testing.T, holder string, hooks func(*scan.Config)) *scan.Partition {
	t.Helper()
	listing := newSeamHold(t)
	cfg := w.marksConfig(holder, marksOn())
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	if hooks != nil {
		hooks(&cfg)
	}
	p := w.stepped(t, cfg)
	listing.await(t, "the activation's markcopy.* listing to be held")
	return p
}

// requireFrontierIs fails the test unless p's frontier is at.
func requireFrontierIs(t *testing.T, p *scan.Partition, what string, at time.Time) {
	t.Helper()
	if got, set := p.EndsFrontier(); !set || !got.Equal(at) {
		t.Fatalf("%s: the frontier is %s (set %t), want %s", what, got, set, at)
	}
}

// activateUnstarted takes holder's acquisition of partition 0 through its activation, which reads
// the checkpoint record, and starts nothing, so no commit follows; it answers the owner's frontier.
func (w *marksWorld) activateUnstarted(t *testing.T, holder string) time.Time {
	t.Helper()
	listing := newSeamHold(t)
	cfg := w.marksConfig(holder, marksOn())
	cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
	conn, proxy := w.rig.ConnectFanout(t, 0)
	ctx := testnats.Context(t)
	a, err := scan.Contend(ctx, conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("contend for partition 0 as %s: %v", holder, err)
	}
	defer a.Close()
	for _, step := range []func(context.Context) error{a.TakeOwnerKey, a.InstallCopyFence, a.InstallMailboxFence, a.InstallControlFence} {
		if err := step(ctx); err != nil {
			t.Fatalf("an acquisition step of %s: %v", holder, err)
		}
	}
	p, err := a.Activate(ctx)
	if err != nil {
		t.Fatalf("activate partition 0 as %s: %v", holder, err)
	}
	at, set := p.EndsFrontier()
	if !set {
		t.Fatalf("%s's activation set no frontier during its hold", holder)
	}
	return at
}

// The ends frontier survives restarts and takeovers while a hold stands: each activation reads the
// record's time again, never a time taken anew; an activation before the first commit that carries
// it sets the same time from the same checkpoint; an activation whose reconcile is held while the
// checkpoint passes a marked session's retirement source sets the frontier before it takes a source,
// at or before that source, every commit carries it across two restarts, and it keeps that time
// until the session settles; a takeover's commits carry it until its reconcile reports the listed
// session settled; and a restore of envoy_fanout rolls it back with its checkpoint, never later.
func TestTheEndsFrontierSurvivesARestartAndATakeover(t *testing.T) {
	t.Parallel()
	t.Run("a restart and a takeover during a markheld hold", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_survives_held", 0)
		w.owned(t, sid, ctxN(1), 1)
		a := w.steppedHeldAs(t, "fanout-a", nil)
		frontier, _ := a.EndsFrontier()
		a.PostRestore("", scan.RestoreChange{Listed: true})
		a.PostRestore(sid, scan.RestoreChange{Hold: true})
		a.DrainMarks(testnats.Context(t))
		requireFrontierIs(t, a, "the markheld hold after the activation's", frontier)
		w.directMail(t, sid)
		stepThrough(t, a, w.lastSeq(t))
		if got := w.committedFrontier(t, 0); !got.Equal(frontier) {
			t.Fatalf("the commit past the sources carries %s, want %s", got, frontier)
		}
		a.Close()
		restarted := w.steppedHeldAs(t, "fanout-a", nil)
		requireFrontierIs(t, restarted, "a restart during the hold", frontier)
		restarted.Close()
		taken := w.steppedHeldAs(t, "fanout-b", nil)
		requireFrontierIs(t, taken, "a takeover during the hold", frontier)
	})

	t.Run("a restart while a write-back's view is pending", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_survives_pending", 0)
		m := writtenBack(w.notifications, 1)
		w.putCopy(t, sid, native.MarkCopy{Pending: &m, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"}})
		a := w.steppedHeldAs(t, "fanout-a", nil)
		frontier, _ := a.EndsFrontier()
		a.PostRestore("", scan.RestoreChange{Listed: true})
		w.directMail(t, w.sessionIn(t, "ses_survives_pending_mail", 0))
		stepThrough(t, a, w.lastSeq(t))
		requireFrontierIs(t, a, "the write-back's pending view", frontier)
		a.Close()
		restarted := w.steppedHeldAs(t, "fanout-a", nil)
		restarted.PostRestore("", scan.RestoreChange{Listed: true})
		restarted.DrainMarks(testnats.Context(t))
		requireFrontierIs(t, restarted, "a restart while the write-back's view is pending", frontier)
	})
}

func TestTheEndsFrontierSurvivesARestartAndATakeoverBeforeItsFirstCommit(t *testing.T) {
	t.Parallel()
	t.Run("a restart before the first commit that carries it", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		first := w.stepped(t, w.marksConfig("fanout-a", marksOn()))
		stepThrough(t, first, w.lastSeq(t))
		drainUntil(t, first, "the first activation's hold to end", false)
		if err := first.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		first.Close()
		owed := w.directMail(t, w.sessionIn(t, "ses_survives_unstarted", 0))
		set := w.activateUnstarted(t, "fanout-b")
		if want := w.storedAt(t, owed); !set.Equal(want) {
			t.Fatalf("an activation set the frontier %s, want the stored time %s of the source owed above its checkpoint", set, want)
		}
		if again := w.activateUnstarted(t, "fanout-c"); !again.Equal(set) {
			t.Fatalf("a restart before the first commit that carries it set the frontier %s, want the same %s from the same checkpoint", again, set)
		}
	})
}

func TestTheEndsFrontierSurvivesARestartAndATakeoverPastARetirementWhileTheReconcileIsHeld(t *testing.T) {
	t.Parallel()
	t.Run("the checkpoint passes a marked session's retirement while the reconcile is held, two restarts", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_survives_retired", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		first := w.stepped(t, w.marksConfig("fanout-a", marksOn()))
		stepThrough(t, first, w.lastSeq(t))
		drainUntil(t, first, "the first activation's hold to end", false)
		if err := first.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		first.Close()
		w.listedRecord(t, sid)

		watch := w.watchCheckpoints(t, 0)
		landed := len(watch.all())
		retired := c.Retire()
		for range 5 {
			w.directMail(t, w.sessionIn(t, "ses_survives_traffic", 0))
		}
		a := w.steppedHeldAs(t, "fanout-b", nil)
		frontier, _ := a.EndsFrontier()
		if retiredAt := w.storedAt(t, retired); frontier.After(retiredAt) {
			t.Fatalf("the activation's frontier %s is after the session's retirement source stored at %s", frontier, retiredAt)
		}
		stepThrough(t, a, w.lastSeq(t))
		for range 2 {
			a.Close()
			a = w.steppedHeldAs(t, "fanout-b", nil)
			requireFrontierIs(t, a, "a restart with the reconcile held", frontier)
			w.directMail(t, w.sessionIn(t, "ses_survives_traffic", 0))
			stepThrough(t, a, w.lastSeq(t))
		}
		for _, checkpoint := range watch.all()[landed:] {
			if !checkpoint.EndsFrontierAt.Equal(frontier) {
				t.Fatalf("a commit while the reconcile was held, through %d, carries %s, want %s", checkpoint.SourceSeq, checkpoint.EndsFrontierAt, frontier)
			}
		}
	})
}

func TestTheEndsFrontierSurvivesARestartAndATakeoverWhoseReconcileHoldsASession(t *testing.T) {
	t.Parallel()
	t.Run("a takeover whose reconcile holds a listed session", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_survives_takeover", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		held := newSeamHold(t)
		settled := make(chan struct{}, 1)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				held.wait()
			}
		}
		cfg.MarksHooks.ReconcileSettled = func(s string) {
			if s == sid {
				settled <- struct{}{}
			}
		}
		p := w.stepped(t, cfg)
		held.await(t, "the reconcile to hold the listed session")
		frontier, set := p.EndsFrontier()
		if !set {
			t.Fatal("no frontier while the reconcile holds the listed session")
		}
		w.directMail(t, sid)
		stepThrough(t, p, w.lastSeq(t))
		drainUntil(t, p, "the listed session to hold the ends", true)
		if err := p.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		if got := w.committedFrontier(t, 0); !got.Equal(frontier) {
			t.Fatalf("a commit while the listed session is unsettled carries %s, want %s", got, frontier)
		}
		held.Release()
		testwait.Receive(t, "the reconcile to report the listed session settled", settled)
		drainUntil(t, p, "the ends to be held by nothing once the session settled", false)
		if err := p.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		if got := w.committedFrontier(t, 0); !got.IsZero() {
			t.Fatalf("the first commit after the session settled carries %s, want the field left out", got)
		}
	})
}

func TestTheEndsFrontierSurvivesARestartAndATakeoverAndARestoreOfEnvoyFanout(t *testing.T) {
	t.Parallel()
	t.Run("a restore of envoy_fanout from a snapshot taken while a hold stood", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		a := w.steppedHeldAs(t, "fanout-a", nil)
		ctx := testnats.Context(t)
		snapshotted, _ := a.EndsFrontier()
		snap := fanouttest.SnapshotBucket(t, w.ops, native.FanoutBucket)
		a.PostRestore("", scan.RestoreChange{Listed: true})
		w.directMail(t, w.sessionIn(t, "ses_survives_restore", 0))
		stepThrough(t, a, w.lastSeq(t))
		drainUntil(t, a, "the activation's hold to end", false)
		if err := a.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		w.directMail(t, w.sessionIn(t, "ses_survives_restore_later", 0))
		a.ShutGate(true)
		a.DrainMarks(ctx)
		later, _ := a.EndsFrontier()
		if err := a.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step under the later hold: %v", err)
		}
		if !later.After(snapshotted) || !w.committedFrontier(t, 0).Equal(later) {
			t.Fatalf("the later hold's frontier %s, committed %s, is not after the snapshot's %s", later, w.committedFrontier(t, 0), snapshotted)
		}
		a.Close()
		identity := id.New()
		fanouttest.RestoreBucket(t, w.ops, native.FanoutBucket, snap, 1, identity, "restore-fanout-"+identity)
		b := w.steppedHeldAs(t, "fanout-b", nil)
		if got, set := b.EndsFrontier(); !set || got.After(later) || !got.Equal(snapshotted) {
			t.Fatalf("after the restore the frontier is %s (set %t), want the snapshot's %s, never the later %s", got, set, snapshotted, later)
		}
	})
}
