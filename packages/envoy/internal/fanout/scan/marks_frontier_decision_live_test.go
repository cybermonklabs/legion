//go:build natslive

package scan_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// memoryOf is the time a frontier taken from memory would take from p's last answered read.
func memoryOf(t *testing.T, p *scan.Partition) time.Time {
	t.Helper()
	read, ok := p.LastOwedRead()
	if !ok {
		t.Fatal("no owed read answered yet")
	}
	reading, identity := marks.OwedReading(marks.OwedAnswer{StoredTime: read.StoredAt, Identity: read.StreamID}), read.StreamID
	if read.Answered == scan.OwedNothing {
		reading, identity = marks.NothingOwedAnswer{ServerTime: read.NothingOwedAt, Identity: read.NothingOwedStreamID}, read.NothingOwedStreamID
	}
	at, _ := marks.OwedTime(reading, identity, 2*contracts.ClockSkewBound)
	return at
}

// A hold that begins in a decision on its owner's goroutine reads the owed time at once, from a
// fresh read, never the last answered read's value. In this tree a mark's decision, and an end (c)
// derivation, run off the partition's goroutine and hand their hold to it through the views
// hand-off: the drain that takes the hold reads the oldest owed source then (ReadOwedNow), one
// stored-time read with no R7 read between.
func TestAHoldBegunInADecisionReadsTheOwedTimeAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("a mark's decision meets a record that does not decode", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_decision_hold", 0)
		w.owned(t, sid, ctxN(1), 1)
		var reads atomic.Int64
		decision := newSeamHold(t)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.LagReadEvery = time.Hour
		cfg.MarksHooks.BeforeStoredTime = func(context.Context, uint32, uint64) error { reads.Add(1); return nil }
		cfg.MarksHooks.BeforeMarkDecision = func(s string) {
			if s == sid {
				decision.wait()
			}
		}
		p := w.stepped(t, cfg)
		ctx := testnats.Context(t)
		stepThrough(t, p, w.lastSeq(t))
		drainUntil(t, p, "the activation's hold to end", false)
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		readOwed(t, p, "with every source committed", scan.OwedNothing)
		memory := memoryOf(t, p)
		oldestOwed := w.lastSeq(t) + 1
		before := reads.Load()

		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
		w.mark(t, sid, 1, 2)
		w.directMail(t, sid)
		stepThrough(t, p, w.lastSeq(t))
		decision.await(t, "the mark's decision to be held")
		decision.Release()
		drainUntil(t, p, "the decision's hold of the session to reach the partition", true)
		frontier, _ := p.EndsFrontier()
		if want := w.storedAt(t, oldestOwed); !frontier.Equal(want) || frontier.Equal(memory) {
			t.Fatalf("the decision's hold set the frontier %s, want the stored time %s of the oldest owed source %d from a fresh read, not the last answered read's %s", frontier, want, oldestOwed, memory)
		}
		if got := reads.Load() - before; got != 1 {
			t.Fatalf("the replica made %d stored-time reads after the sources arrived, want the one read the hold made", got)
		}
		if err := p.CommitStep(ctx); err != nil {
			t.Fatalf("the commit step: %v", err)
		}
		if got := w.committedFrontier(t, 0); !got.Equal(frontier) {
			t.Fatalf("the commit after the decision carries %s, want %s", got, frontier)
		}
	})

	t.Run("an end (c) derivation starts to wait on a live head's unanswered authority read", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_decision_endc", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		auth := authorityOf(t, ctxN(2), "another-owner", 1)
		lost, err := native.ContextID(sid, auth)
		if err != nil {
			t.Fatal(err)
		}
		lostSubject, err := native.ContextSubject(sid, lost)
		if err != nil {
			t.Fatal(err)
		}
		var holdNext atomic.Bool
		var heldOnce, releasedOnce sync.Once
		held, released := make(chan struct{}), make(chan struct{})
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.CheckpointEvery, cfg.LagReadEvery = 200*time.Millisecond, time.Hour
		cfg.OnDecided = func(d scan.Decision) {
			if d.Subject == lostSubject {
				holdNext.Store(true)
			}
		}
		cfg.MarksHooks.HoldViews = func(uint32) {
			if holdNext.CompareAndSwap(true, false) {
				heldOnce.Do(func() { close(held) })
				<-released
			}
		}
		p, proxy := w.startVia(t, cfg, nil)
		release := func() { releasedOnce.Do(func() { close(released) }) }
		t.Cleanup(release)
		awaitGate(t, p)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		w.awaitCommittedFrontier(t, 0, "the frontier to be clear before the loss-mark head", clearedFrontier)
		memory := memoryOf(t, p)
		_, answerParts := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, auth)
		t.Cleanup(answerParts)
		testwait.Receive(t, "the views hand-off held after the loss-mark head", held)
		c.Retire()
		release()
		frontier := w.awaitCommittedFrontier(t, 0, "a commit carrying the frontier while the authority read is withheld", setFrontier).EndsFrontierAt
		if !frontier.After(memory) {
			t.Fatalf("the derivation's hold set the frontier %s, want a fresh read's, after the last answered read's %s", frontier, memory)
		}
	})
}
