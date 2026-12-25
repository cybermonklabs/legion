//go:build natslive

package scan_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// gateAfterNewMarks repairs envoy_session_marks under a new identity while p, stepped through proxy,
// has its own steps taken by the test, with partition 0's write of marks-reconciled held at reconciled
// so the reconcile's gate stays shut, and waits until p's gate answers Held.
func (w *marksWorld) gateAfterNewMarks(t *testing.T, p *scan.Partition, proxy *testnats.Proxy) {
	t.Helper()
	snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
	fanouttest.RestoreMarks(t, w.ops, snap, fanouttest.RestoreMarksOptions{Proxies: []*testnats.Proxy{proxy}}).Lift()
	testwait.Until(t, "the marks gate to answer Held after the new identity of envoy_session_marks", func() (scan.GateAnswer, bool) {
		answer := p.MarksGate().MarksOn(testnats.Context(t))
		_, held := answer.(scan.Held)
		return answer, held
	})
}

// heldReconciled is an AtZeroStep hook that holds partition 0's write of marks-reconciled at hold
// once armed.
func heldReconciled(hold *seamHold, armed func() bool) func(string) {
	return func(step string) {
		if step == "marks-reconciled" && armed() {
			hold.wait()
		}
	}
}

// Every checkpoint commit carries the ends frontier while a hold stands. A gate after a new identity
// of envoy_session_marks: the frontier is the stored time of the oldest source the partition owes
// when the gate shuts, the first source the gate deferred, never the hold's start nor the process's;
// every commit while the gate holds carries it while copies go on and INFRA-8633's lag gauge reads
// 0; the first commit after the gate opens and every session settles leaves the field out. The same
// with ENVOY_FANOUT_MARKS off: the gate's frontier is still carried. A rebuild in place while a hold
// stands: its commit of the kept checkpoint carries the frontier.
func TestTheEndsFrontierRidesEveryCheckpointCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		setting bool
	}{
		{"a gate after a new identity of envoy_session_marks", true},
		{"a gate after a new identity of envoy_session_marks, ENVOY_FANOUT_MARKS off", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_frontier_rides", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			hold := newSeamHold(t)
			var armed atomic.Bool
			cfg := marksOn()
			cfg.Setting = row.setting
			config := w.marksConfig("fanout-a", cfg)
			config.MarksHooks.AtZeroStep = heldReconciled(hold, armed.Load)
			p, proxy := w.steppedVia(t, config)
			ctx := testnats.Context(t)
			stepThrough(t, p, w.lastSeq(t))
			drainUntil(t, p, "the activation's hold to end", false)
			if err := p.CommitStep(ctx); err != nil {
				t.Fatalf("the commit step: %v", err)
			}
			watch := w.watchCheckpoints(t, 0)

			deferred := w.directMail(t, sid)
			armed.Store(true)
			w.gateAfterNewMarks(t, p, proxy)
			p.DrainMarks(ctx)
			frontier, set := p.EndsFrontier()
			if want := w.storedAt(t, deferred); !set || !frontier.Equal(want) {
				t.Fatalf("the gate's frontier is %s (set %t), want the stored time %s of the first source it deferred, %d", frontier, set, want, deferred)
			}
			if err := p.CommitStep(ctx); err != nil {
				t.Fatalf("the commit step once the gate shut: %v", err)
			}
			for range 2 {
				w.directMail(t, sid)
			}
			stepThrough(t, p, w.lastSeq(t))
			w.awaitMailboxCopies(t, c, 3)
			read, err := p.ReadOwedNow(ctx)
			if lag, exported := read.Lag(time.Now()); err != nil || !exported || lag != 0 {
				t.Fatalf("with the copies committed the lag gauge reads %v (exported %t, %v), want 0", lag, exported, err)
			}
			landed := watch.all()
			if len(landed) < 2 {
				t.Fatalf("the gate saw %d commits, want at least the gate's and one past the sources", len(landed))
			}
			for _, checkpoint := range landed[1:] {
				if !checkpoint.EndsFrontierAt.Equal(frontier) {
					t.Fatalf("a commit while the gate held, through %d, carries the frontier %s, want %s", checkpoint.SourceSeq, checkpoint.EndsFrontierAt, frontier)
				}
			}

			before := len(watch.all())
			hold.Release()
			testwait.Until(t, "the marks gate to open", func() (bool, bool) {
				_, held := p.MarksGate().MarksOn(ctx).(scan.Held)
				return held, !held
			})
			stepThrough(t, p, w.lastSeq(t))
			drainUntil(t, p, "every session to settle once the gate opened", false)
			if err := p.CommitStep(ctx); err != nil {
				t.Fatalf("the commit step: %v", err)
			}
			after := watch.all()[before:]
			for i, checkpoint := range after {
				if checkpoint.EndsFrontierAt.IsZero() {
					break
				}
				if i == len(after)-1 {
					t.Fatalf("no commit after the gate opened left the field out: %+v", after)
				}
			}
		})
	}

	t.Run("a rebuild in place while a hold stands", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_frontier_kept", 0)
		w.owned(t, sid, ctxN(1), 1)
		p, conn, proxy := w.recoveringOwner(t, w.marksConfig("fanout-a", marksOn()))
		ctx := testnats.Context(t)
		stepThrough(t, p, w.lastSeq(t))
		drainUntil(t, p, "the activation's hold to end", false)
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		w.directMail(t, sid)
		stepThrough(t, p, w.lastSeq(t))
		committed := p.Committed()

		snapshot, err := testnats.SnapshotStream(ctx, w.ops.Conn(native.MailboxStream), native.MailboxStream)
		if err != nil {
			t.Fatalf("snapshot %s: %v", native.MailboxStream, err)
		}
		term, reconnects := p.Term(), conn.Stats().Reconnects
		proxy.Cut()
		testwait.Until(t, "the owner's storage connection to drop", func() (bool, bool) { return conn.IsConnected(), !conn.IsConnected() })
		fanouttest.RestoreMailbox(t, w.ops, snapshot, "mailboxes-frontier-kept")
		fanouttest.RequireRenewal(t, w.ops, 0, "fanout-a", term)
		proxy.Restore()
		testwait.Until(t, "the owner's storage connection to reconnect", func() (uint64, bool) {
			return conn.Stats().Reconnects, conn.IsConnected() && conn.Stats().Reconnects > reconnects
		})
		recoverCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if began, err := p.RecoverAfterHold(recoverCtx); err != nil || !began {
			t.Fatalf("the owner's recovery after the mailbox restore: began %t, %v; want a recovery in place", began, err)
		}
		p.ShutGate(true)
		p.DrainMarks(ctx)
		frontier, set := p.EndsFrontier()
		if !set {
			t.Fatal("no frontier while the gate holds during the rebuild in place")
		}
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step during the rebuild in place: %v", err)
		}
		kept, _ := w.checkpointRecord(t, 0)
		if kept.SourceSeq != committed || !kept.EndsFrontierAt.Equal(frontier) {
			t.Fatalf("the rebuild's kept-branch commit is %+v, want the kept checkpoint through %d carrying the frontier %s", kept, committed, frontier)
		}
		for done := false; !done; {
			if done, err = p.RebuildStep(recoverCtx); err != nil {
				t.Fatalf("the rebuild after the recovery in place: %v", err)
			}
		}
	})
}
