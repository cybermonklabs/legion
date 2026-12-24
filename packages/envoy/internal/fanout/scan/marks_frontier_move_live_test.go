//go:build natslive

package scan_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptMove is a routed owner of partition 0 the test steps, whose stored-time reads fail from its
// acquisition on and whose reconcile holds its activation's listing, so the activation's hold
// stands with no owed read answered: on a fake clock clk, or, where clk is nil, on the real clock
// with R7's reads every lag; reads counts its stored-time reads by sequence.
type keptMove struct {
	w       *marksWorld
	p       *scan.Partition
	clk     *clocktest.Fake
	lag     time.Duration
	r       *owedReads
	answer  func()
	listing *seamHold
	mu      sync.Mutex
	reads   map[uint64]int
}

func startKeptMove(t *testing.T, w *marksWorld) *keptMove {
	t.Helper()
	return startKeptMoveOn(t, w, clocktest.New(time.Now()), time.Minute)
}

// startKeptMoveOn is startKeptMove on clk, the real clock where nil, with R7's reads every lag; on
// the real clock the copy fence is refreshed each second, for a stream whose age is short.
func startKeptMoveOn(t *testing.T, w *marksWorld, clk *clocktest.Fake, lag time.Duration) *keptMove {
	t.Helper()
	k := &keptMove{w: w, clk: clk, lag: lag, r: &owedReads{}, listing: newSeamHold(t), reads: map[uint64]int{}}
	k.answer = fanouttest.FailStoredTimeReads(t, &k.r.faults, "fanout-a")
	cfg := k.r.config(w, "fanout-a", k.listing)
	fail := cfg.MarksHooks.BeforeStoredTime
	cfg.MarksHooks.BeforeStoredTime = func(ctx context.Context, partition uint32, seq uint64) error {
		k.mu.Lock()
		k.reads[seq]++
		k.mu.Unlock()
		return fail(ctx, partition, seq)
	}
	cfg.LagReadEvery = lag
	if clk != nil {
		cfg.Clock = clk
	} else {
		cfg.FenceRefreshEvery = time.Second
	}
	conn, proxy := w.rig.ConnectFanout(t, 0)
	p, err := scan.ActivateRouted(testnats.Context(t), conn, w.pinnedThrough(t, proxy, cfg), 0)
	if err != nil {
		t.Fatalf("activate partition 0 routed: %v", err)
	}
	t.Cleanup(p.Close)
	k.p = p
	k.listing.await(t, "the activation's markcopy.* listing to be held")
	return k
}

// readsOf is how many stored-time reads of seq the owner made.
func (k *keptMove) readsOf(seq uint64) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.reads[seq]
}

// turns takes n of the owner's turns.
func (k *keptMove) turns(t *testing.T, n int) {
	t.Helper()
	for range n {
		if err := k.p.Turn(testnats.Context(t)); err != nil {
			t.Fatalf("a turn: %v", err)
		}
	}
}

// minute moves the clock on past R7's interval and takes a turn, at which R7's read is due.
func (k *keptMove) minute(t *testing.T) {
	t.Helper()
	if k.clk != nil {
		k.clk.Advance(k.lag)
	} else {
		time.Sleep(k.lag)
	}
	k.turns(t, 1)
}

// requireFrontier fails the test unless the owner's frontier is at and a commit now carries it.
func (k *keptMove) requireFrontier(t *testing.T, what string, at time.Time) {
	t.Helper()
	if got, set := k.p.EndsFrontier(); !set || !got.Equal(at) {
		t.Fatalf("%s: the frontier is %s (set %t), want %s", what, got, set, at)
	}
	if err := k.p.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("%s: the commit step: %v", what, err)
	}
	if got := k.w.committedFrontier(t, 0); !got.Equal(at) {
		t.Fatalf("%s: the commit carries %s, want %s", what, got, at)
	}
}

// A hold whose owed read fails with no read answered since the acquisition takes the earliest time,
// keeping the oldest owed source at its start, here the first source the stream holds: every commit
// carries it, copies go on, the kept move's read runs at most once a minute on the fake clock, and
// once a read under the same identity answers the frontier moves once to that source's stored time,
// though nothing is owed any more, and never again. Where retention has passed the kept source the
// move goes to the first retained source's; where a read answers under another identity of
// ENVOY_NOTIFICATIONS first, the frontier stays the earliest time; and a restart once a commit has
// carried the earliest time keeps it, the record carrying it across.
func TestAFailedOwedReadWithNoAnsweredReadMovesOnce(t *testing.T) {
	t.Parallel()
	t.Run("the reads fail from the acquisition on, then answer", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_kept_move", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		first := w.firstSeq(t)
		k := startKeptMove(t, w)
		k.requireFrontier(t, "with no owed read answered", marks.EarliestFrontierAt)

		w.directMail(t, sid)
		w.routeThrough(t, k.p, w.lastSeq(t))
		w.awaitMailboxCopies(t, c, 1)
		k.requireFrontier(t, "once copies were stored while the reads fail", marks.EarliestFrontierAt)

		before := k.readsOf(1)
		k.turns(t, 3)
		if got := k.readsOf(1); got != before {
			t.Fatalf("with the fake clock held the owner read the kept source %d times, want none", got-before)
		}
		k.minute(t)
		k.turns(t, 3)
		if got := k.readsOf(1); got > before+1 {
			t.Fatalf("within one minute of the fake clock the owner read the kept source %d times, want at most once", got-before)
		}
		k.requireFrontier(t, "while the reads fail", marks.EarliestFrontierAt)

		k.answer()
		k.minute(t)
		moved := w.storedAt(t, first)
		k.requireFrontier(t, "once a read under the same identity answered", moved)
		k.minute(t)
		k.minute(t)
		k.requireFrontier(t, "after later reads", moved)
	})

	t.Run("retention passed the kept source", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{NotificationsAge: 8 * time.Second})
		w.owned(t, w.sessionIn(t, "ses_kept_aged", 0), ctxN(1), 1)
		kept := w.firstSeq(t)
		keptAt := w.storedAt(t, kept)
		k := startKeptMoveOn(t, w, nil, 500*time.Millisecond)
		k.requireFrontier(t, "with no owed read answered", marks.EarliestFrontierAt)
		testwait.Until(t, "retention to pass the kept source", func() (uint64, bool) {
			first := w.firstSeq(t)
			return first, first > kept
		})
		k.answer()
		testwait.Until(t, "the frontier to move once a read answered", func() (time.Time, bool) {
			k.minute(t)
			at, _ := k.p.EndsFrontier()
			return at, !at.Equal(marks.EarliestFrontierAt)
		})
		moved, _ := k.p.EndsFrontier()
		retained := false
		client := w.ops.Leader(bus.Stream)
		for seq := kept + 1; seq <= w.lastSeq(t) && !retained; seq++ {
			if msg, err := client.NextBySubject(testnats.Context(t), bus.Stream, ">", seq); err == nil && msg.Sequence == seq {
				retained = msg.Time.Equal(moved)
			}
		}
		if !moved.After(keptAt) || !retained {
			t.Fatalf("once a read answered after retention passed the kept source %d, stored at %s, the frontier is %s, want the stored time of a source retained after it", kept, keptAt, moved)
		}
		k.requireFrontier(t, "once the frontier moved to the first retained source", moved)
	})

	t.Run("a read answers under another identity first", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		w.owned(t, w.sessionIn(t, "ses_kept_identity", 0), ctxN(1), 1)
		k := startKeptMove(t, w)
		k.requireFrontier(t, "with no owed read answered", marks.EarliestFrontierAt)
		k.r.other.Store(&bus.StreamStatus{ID: "notifications-restored", FirstSequence: 1, LastSequence: 0, ServerTime: time.Now()})
		k.answer()
		k.minute(t)
		k.requireFrontier(t, "once a read answered under another identity", marks.EarliestFrontierAt)
		k.r.other.Store(nil)
		k.minute(t)
		k.requireFrontier(t, "once a read answered under the kept identity again", marks.EarliestFrontierAt)
	})

	t.Run("a restart before the move", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, shortLiveness)
		w.owned(t, w.sessionIn(t, "ses_kept_restart", 0), ctxN(1), 1)
		k := startKeptMove(t, w)
		k.requireFrontier(t, "with no owed read answered", marks.EarliestFrontierAt)
		k.p.Close()
		listing := newSeamHold(t)
		var r owedReads
		b := w.stepped(t, r.config(w, "fanout-b", listing))
		if read, ok := b.LastOwedRead(); !ok {
			t.Fatalf("the restarted owner's acquisition read did not answer: %+v", read)
		}
		if at, set := b.EndsFrontier(); !set || !at.Equal(marks.EarliestFrontierAt) {
			t.Fatalf("the restarted owner's frontier is %s (set %t), want the earliest time the record carries", at, set)
		}
		if err := b.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("the restarted owner's commit step: %v", err)
		}
		if got := w.committedFrontier(t, 0); !got.Equal(marks.EarliestFrontierAt) {
			t.Fatalf("the restarted owner's commit carries %s, want the earliest time", got)
		}
	})
}
