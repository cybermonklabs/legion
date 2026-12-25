//go:build natslive

// The rows that need part (2) itself: each binds the partition's own session hold and pending seam
// as the service binds them (MarksLoopConfig.Bind) and routes part (2)'s batch bound back to the
// partition (Config.BatchBoundReached), so every checkpoint the partition commits is part (2)'s.

package scan_test

import (
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// boundConfig is holder's configuration with marks, part (2) bound as the service binds it: the
// marks loop's Bind answers the partition itself as its session hold and pending seam, and part
// (2)'s batch bound, at batch sources above the checkpoint (0 for scan.DefaultBatch), reaches that
// partition's BatchBoundReached.
func (w *marksWorld) boundConfig(holder string, cfg *scan.MarksLoopConfig, batch int) scan.Config {
	var bound atomic.Pointer[scan.Partition]
	cfg.Bind = func(_ uint32, p *scan.Partition) (scan.HoldPositions, scan.PendingSeam) {
		bound.Store(p)
		return p, p
	}
	config := w.marksConfig(holder, cfg)
	config.Batch = batch
	config.BatchBoundReached = func(sid string) { bound.Load().BatchBoundReached(sid) }
	return config
}

// heldMarks is marksOn with a test's holds of the marks store adapter's writes.
func heldMarks() (*scan.MarksLoopConfig, *fanouttest.MarkHooks) {
	hooks := fanouttest.NewMarkHooks()
	cfg := marksOn()
	cfg.StoreHooks = hooks.Hooks()
	return cfg, hooks
}

// requireBelowFor fails the test where a checkpoint at or past seq lands within d.
func (cw *checkpointWatch) requireBelowFor(t *testing.T, what string, seq uint64, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		for _, c := range cw.all() {
			if c.SourceSeq >= seq {
				t.Fatalf("%s: a checkpoint at %d landed, at or past the mark's source %d", what, c.SourceSeq, seq)
			}
		}
	}
}

// boundOwner activates owner holder with part (2) bound as the service binds it and its marks store
// adapter's writes held through the hooks it answers, and waits until its gate answers On.
func (w *marksWorld) boundOwner(t *testing.T, holder string) (*activated, *fanouttest.MarkHooks) {
	t.Helper()
	cfg, hooks := heldMarks()
	a := w.activate(t, 0, w.boundConfig(holder, cfg, 0), 0)
	awaitGate(t, a.Partition)
	return a, hooks
}

// crashedHeldBelow runs owner holder with part (2) bound as the service binds it and, once each of
// the contexts cs of one session is registered, stores below sources of the session; it holds the
// record put of its mark of the session at N n of binding after the mark's copy, has a later source
// of the session copied into each context's mailbox while part (2) alone keeps the checkpoint below
// the mark, and crashes the owner with the put never sent. It answers the mark's publication id and
// its P.
func (w *marksWorld) crashedHeldBelow(t *testing.T, holder string, binding, n uint64, below int, cs ...*fanouttest.HeadContext) (string, uint64) {
	t.Helper()
	sid := cs[0].SID
	a, hooks := w.boundOwner(t, holder)
	for _, c := range cs {
		w.awaitRegistered(t, c)
	}
	for range below {
		w.directMail(t, sid)
	}
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	watch := w.watchCheckpoints(t, 0)
	put := hooks.HoldRecordWrite(sid)
	t.Cleanup(put.Release)
	id, at := w.mark(t, sid, binding, n)
	testwait.Receive(t, "the crashing owner's record put of "+sid+" to be held", put.Held())
	before := make([]int, len(cs))
	for i, c := range cs {
		before[i] = len(w.mailboxCopies(t, c))
	}
	w.directMail(t, sid)
	for i, c := range cs {
		w.awaitMailboxCopies(t, c, before[i]+1)
	}
	watch.requireBelowFor(t, "while the crashing owner's record put is held", at, 1500*time.Millisecond)
	a.crash()
	if rec, _, ok := w.record(t, sid); ok && rec.N == n {
		t.Fatalf("the crashed owner's record put of %s landed as %+v, want it never sent", sid, rec)
	}
	return id, at
}

// deposedBelow has a later source of c's session copied while part (2) alone keeps a's checkpoint
// below at, then closes a's storage connection, so a stops and is deposed while its pinned
// connection stays open and a held put can still land, and has an owner's request retire c.
func (w *marksWorld) deposedBelow(t *testing.T, a *activated, c *fanouttest.HeadContext, at uint64) {
	t.Helper()
	watch := w.watchCheckpoints(t, 0)
	before := len(w.mailboxCopies(t, c))
	w.directMail(t, c.SID)
	w.awaitMailboxCopies(t, c, before+1)
	watch.requireBelowFor(t, "while the deposed owner's mark write is unsettled", at, 1500*time.Millisecond)
	a.conn.Close()
	w.retireByRequest(t, c)
}

// startHoldingReplay activates owner holder with part (2) bound as the service binds it, its mark
// decisions of session sid held until its start's reconcile has settled sid, and waits for that
// settle, so the replay at P is decided after the reconcile's write-back. It answers the release of
// the held decisions.
func (w *marksWorld) startHoldingReplay(t *testing.T, holder, sid string) func() {
	t.Helper()
	settled := make(chan struct{})
	var once sync.Once
	replay := newSeamHold(t)
	config := w.boundConfig(holder, marksOn(), 0)
	config.MarksHooks.BeforeMarkDecision = func(s string) {
		if s == sid {
			replay.wait()
		}
	}
	config.MarksHooks.ReconcileSettled = func(s string) {
		if s == sid {
			once.Do(func() { close(settled) })
		}
	}
	w.activate(t, 0, config, 0)
	testwait.Receive(t, "the start's reconcile to settle "+sid, settled)
	return replay.Release
}

// requireReplayed fails the test unless the replay at at of sid's mark of publication id id wrote
// the record of N n and is the mark's one answer, applied, and the checkpoint passed at.
func (w *marksWorld) requireReplayed(t *testing.T, sid, id string, n, at uint64) native.MarkAnswer {
	t.Helper()
	if rec := w.awaitRecord(t, sid, n); rec.PublicationID != id {
		t.Errorf("the record of %s is %+v, want the replay's write of the mark %s", sid, rec, id)
	}
	answer := w.awaitAnswer(t, sid, id)
	if answer.Applied == nil {
		t.Fatalf("the replay of the mark %s of %s is answered %+v, want applied", id, sid, answer)
	}
	w.awaitCheckpoint(t, 0, at)
	time.Sleep(time.Second)
	if answers := w.markAnswers(t, sid); len(answers) != 1 {
		t.Errorf("the owner's lane holds %d answers to marks of %s, want the replay's alone: %+v", len(answers), sid, answers)
	}
	return answer
}

// With part (2) bound as the service binds it, the checkpoint never passes a mark's source before
// the mark's record is written: while the record's put is held after the mark's copy is written,
// the marked session's later sources are copied and still no checkpoint at or past the mark's
// source lands; once the put lands, the record stands, the checkpoint passes the source and the
// mark is answered applied.
func TestTheCheckpointNeverPassesAnUnwrittenMark(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unwritten", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	cfg, hooks := heldMarks()
	w.startMarked(t, w.boundConfig("fanout-a", cfg, 0))
	w.awaitRegistered(t, c)
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	watch := w.watchCheckpoints(t, 0)

	put := hooks.HoldRecordWrite(sid)
	id, at := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the mark's record put to be held", put.Held())
	if cp, ok := w.copyOf(t, sid); !ok || cp.Record == nil || cp.Record.N != 1 {
		t.Fatalf("with the record's put held the copy of %s is %+v (found %t), want the mark of N 1 written", sid, cp, ok)
	}
	w.directMail(t, sid)
	last := w.directMail(t, sid)
	w.awaitMailboxCopies(t, c, 2)
	watch.requireBelowFor(t, "while the mark's record put is held", at, 2*time.Second)
	if rec, _, ok := w.record(t, sid); ok {
		t.Fatalf("while its put is held the record of %s stands: %+v", sid, rec)
	}

	put.Release()
	w.awaitCheckpoint(t, 0, last)
	if rec, _, ok := w.record(t, sid); !ok || rec.N != 1 {
		t.Fatalf("the checkpoint passed the mark's source %d with the record %+v (found %t), want the mark of N 1 written", at, rec, ok)
	}
	if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
}

// A mark whose record put is held holds the checkpoint below its source and no copy: another
// session's mail, decided after the mark, is stored in its mailbox meanwhile, the marked session's
// view stays pending on its own put, and the checkpoint stays below the mark's source until the
// put's outcome, then passes the other session's mail too.
func TestAPendingMarkHoldsTheCheckpointNotTheCopies(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_pending_held", 0), w.sessionIn(t, "ses_pending_other", 0)
	c, o := w.owned(t, held, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
	cfg, hooks := heldMarks()
	p := w.startMarked(t, w.boundConfig("fanout-a", cfg, 0))
	w.awaitRegistered(t, c)
	w.awaitRegistered(t, o)
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	watch := w.watchCheckpoints(t, 0)

	put := hooks.HoldRecordWrite(held)
	id, at := w.mark(t, held, 1, 1)
	testwait.Receive(t, "the mark's record put to be held", put.Held())
	theirs := w.directMail(t, other)
	if copies := w.awaitMailboxCopies(t, o, 1); sourceSeq(t, copies[0].Header) != theirs {
		t.Fatalf("the other session's mailbox holds a copy of %d, want its mail at %d", sourceSeq(t, copies[0].Header), theirs)
	}
	if pending := p.MarkPending(held); pending != (marks.PendingOwnPut{}) {
		t.Fatalf("while its put is held %s's view is pending on %T, want its own put", held, pending)
	}
	watch.requireBelowFor(t, "with the other session's copy stored", at, 2*time.Second)

	put.Release()
	w.awaitCheckpoint(t, 0, theirs)
	if answer := w.awaitAnswer(t, held, id); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
}

// A mark whose record put is held with no outcome stops only its own session's acts: another
// session's mark, whose write lands, waits for its answer no longer than part (2)'s batch bound,
// here 4 sources above the checkpoint. Once the window fills and the checkpoint passes the bound,
// the other session is answered applied, naming its copy below its mark, while the held session
// stays pending on its put with no record.
func TestAPendingMarkHoldsNoOtherSessionPastTheBatchBound(t *testing.T) {
	t.Parallel()
	const batch = 4
	w := startMarksWorld(t, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_bound_held", 0), w.sessionIn(t, "ses_bound_answered", 0)
	c, o := w.owned(t, held, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
	cfg, hooks := heldMarks()
	config := w.boundConfig("fanout-a", cfg, batch)
	config.Authority.PassEvery = time.Hour
	p := w.startMarked(t, config)
	w.awaitRegistered(t, c)
	w.awaitRegistered(t, o)
	w.awaitCheckpoint(t, 0, w.lastSeq(t))

	put := hooks.HoldRecordWrite(held)
	t.Cleanup(put.Release)
	w.mark(t, held, 1, 1)
	testwait.Receive(t, "the held session's record put to be held", put.Held())
	w.directMail(t, other)
	want := []native.MarkAppliedContext{{Context: o.Ctx, LastBelowP: w.awaitMailboxCopies(t, o, 1)[0].Sequence}}
	id, _ := w.mark(t, other, 1, 1)
	w.awaitRecord(t, other, 1)
	w.awaitCheckpoint(t, 0, w.directMail(t, other))
	var answer native.MarkAnswer
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		a, _, ok := w.answerTo(t, other, id)
		if ok {
			answer = a
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("3 s after the checkpoint passed the batch bound of %d sources the mark %s of %s has no answer, want it answered while %s stays pending", batch, id, other, held)
		}
	}
	if answer.Applied == nil || !slices.Equal(answer.Applied.Contexts, want) {
		t.Fatalf("the other session's mark is answered %+v (applied %+v), want applied with %+v", answer, answer.Applied, want)
	}
	if pending := p.MarkPending(held); pending != (marks.PendingOwnPut{}) {
		t.Fatalf("past the batch bound %s's view is pending on %T, want its own put", held, pending)
	}
	if rec, _, ok := w.record(t, held); ok {
		t.Fatalf("with its put held the record of %s stands: %+v", held, rec)
	}
}

// A mark whose record put is held keeps the checkpoint below its source only until part (2)'s
// batch bound: with the window short of the bound the checkpoint stays below it while another
// session's later copies are stored; at the bound it passes the source, the mark is settled with no
// answer and the session stays pending on its put; and the owner's retry of the same N decides it.
// The same holds for a mark decided before a new identity's gate shuts (CR36): past the bound the
// checkpoint passes the mark's source under the shut gate; a retry gets no answer while the gate is
// shut, and once it opens the owner's retry of the same N is decided.
func TestTheCheckpointStaysBelowAPendingMark(t *testing.T) {
	t.Parallel()
	const batch = 4
	// quiet keeps partition 0's authority pass, which stores a source each interval, out of the
	// window the batch bound counts.
	quiet := func(config scan.Config) scan.Config {
		config.Authority.PassEvery = time.Hour
		return config
	}
	// belowThenPast stores batch-2 sources of o's session after the mark at at, the window's first,
	// requires the checkpoint below at meanwhile, then stores the source that fills the window and
	// waits until the checkpoint passes it.
	belowThenPast := func(t *testing.T, w *marksWorld, watch *checkpointWatch, o *fanouttest.HeadContext, at uint64) {
		t.Helper()
		for range batch - 2 {
			w.directMail(t, o.SID)
		}
		w.awaitMailboxCopies(t, o, batch-2)
		watch.requireBelowFor(t, "with the window short of the batch bound", at, 1500*time.Millisecond)
		w.awaitCheckpoint(t, 0, w.directMail(t, o.SID))
	}

	t.Run("at the batch bound", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid, other := w.sessionIn(t, "ses_below_bound", 0), w.sessionIn(t, "ses_below_bound_other", 0)
		c, o := w.owned(t, sid, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
		cfg, hooks := heldMarks()
		p := w.startMarked(t, quiet(w.boundConfig("fanout-a", cfg, batch)))
		w.awaitRegistered(t, c)
		w.awaitRegistered(t, o)
		w.awaitCheckpoint(t, 0, w.lastSeq(t))
		watch := w.watchCheckpoints(t, 0)

		put := hooks.HoldRecordWrite(sid)
		id, at := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the mark's record put to be held", put.Held())
		belowThenPast(t, w, watch, o, at)
		if pending := p.MarkPending(sid); pending != (marks.PendingOwnPut{}) {
			t.Fatalf("past the batch bound %s's view is pending on %T, want its own put", sid, pending)
		}
		put.Release()
		w.awaitRecord(t, sid, 1)
		w.requireNoAnswer(t, "a mark the batch bound settled", sid, id, 2*time.Second)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the owner's retry of N 1 is answered %+v, want applied", answer)
		}
	})

	t.Run("a mark decided before a new identity's gate shuts", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid, other := w.sessionIn(t, "ses_below_gate", 0), w.sessionIn(t, "ses_below_gate_other", 0)
		c, o := w.owned(t, sid, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
		cfg, hooks := heldMarks()
		var gating atomic.Bool
		listing := newSeamHold(t)
		config := quiet(w.boundConfig("fanout-a", cfg, batch))
		config.MarksHooks.BeforeMarkcopyListing = func() {
			if gating.Load() {
				listing.wait()
			}
		}
		p := w.startMarked(t, config)
		w.awaitRegistered(t, c)
		w.awaitRegistered(t, o)
		w.awaitCheckpoint(t, 0, w.lastSeq(t))
		watch := w.watchCheckpoints(t, 0)

		put := hooks.HoldRecordWrite(sid)
		id, at := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the mark's record put to be held", put.Held())
		gating.Store(true)
		w.plantIdentities(t, "MARKSold", w.streamIdentity(t, "KV_"+native.FanoutBucket), 0)
		listing.await(t, "the reconcile under the new identity to reach its markcopy.* listing")
		testwait.Until(t, "the new identity's gate to shut", func() (scan.GateAnswer, bool) {
			answer := p.MarksGate().MarksOn(testnats.Context(t))
			_, held := answer.(scan.Held)
			return answer, held
		})
		belowThenPast(t, w, watch, o, at)
		put.Release()
		w.requireNoAnswer(t, "a mark the batch bound settled under the gate", sid, id, 2*time.Second)
		retry, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "the owner's retry while the gate is shut", sid, retry, time.Second)
		listing.Release()
		awaitGate(t, p)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("once the gate opened the owner's retry of N 1 is answered %+v, want applied", answer)
		}
		w.awaitRecord(t, sid, 1)
	})
}

// A mark whose record put is held past part (2)'s batch bound, the batch filled within a minute of
// the mark's source so that R7's last read came before it and found nothing owed: the checkpoint
// passes the mark's source, each commit from then carries ends_frontier_at at that read's server
// time less twice contracts.ClockSkewBound, at or before the source's stored time, and once the
// put lands, the first commit with nothing else held leaves it out. The owner runs on a clock the
// test moves, so R7's periodic read comes when the test says.
func TestAMarkWritePendingPastTheBoundHoldsEnds(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid, other := w.sessionIn(t, "ses_bound_ends", 0), w.sessionIn(t, "ses_bound_ends_other", 0)
	c, o := w.owned(t, sid, ctxN(1), 1), w.owned(t, other, ctxN(1), 1)
	fake := clocktest.New(time.Now())
	cfg, hooks := heldMarks()
	config := w.boundConfig("fanout-a", cfg, 3)
	config.Clock, config.CheckpointEvery, config.Authority.PassEvery = fake, 100*time.Millisecond, time.Hour
	p := w.activate(t, 0, config, 0).Partition
	awaitGate(t, p)
	w.awaitRegistered(t, c)
	w.awaitRegistered(t, o)
	last := w.lastSeq(t)
	advanceUntil(t, fake, 100*time.Millisecond, "the checkpoint to pass every source, leaving the frontier out", func() (listenerwire.FanoutCheckpoint, bool) {
		got, _ := w.checkpointRecord(t, 0)
		return got, got.SourceSeq >= last && got.EndsFrontierAt.IsZero()
	})
	read := advanceUntil(t, fake, 10*time.Second, "R7's periodic read to find nothing owed", func() (scan.OwedRead, bool) {
		read, ok := p.LastOwedRead()
		return read, ok && read.Outcome == scan.OwedNothing
	})
	watch := w.watchCheckpoints(t, 0)

	put := hooks.HoldRecordWrite(sid)
	_, at := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the mark's record put to be held", put.Held())
	w.directMail(t, other)
	w.directMail(t, other)
	passed := watch.firstPast(t, at)
	if now, _ := p.LastOwedRead(); now != read {
		t.Fatalf("the owner read its oldest owed source again before the bound: %+v, after %+v", now, read)
	}
	stored, want := w.storedAt(t, at), read.NothingOwedAt.Add(-2*contracts.ClockSkewBound)
	if !passed.EndsFrontierAt.Equal(want) || passed.EndsFrontierAt.After(stored) {
		t.Fatalf("the commit past the mark's source %d with its put held carries the frontier %s, want the nothing-owed read's server time %s less twice the bound, %s, at or before the source's stored time %s", at, passed.EndsFrontierAt, read.NothingOwedAt, want, stored)
	}
	later := w.directMail(t, other)
	next := advanceUntil(t, fake, 100*time.Millisecond, "a commit past the later source", func() (listenerwire.FanoutCheckpoint, bool) {
		got, _ := w.checkpointRecord(t, 0)
		return got, got.SourceSeq >= later
	})
	if !next.EndsFrontierAt.Equal(passed.EndsFrontierAt) {
		t.Fatalf("the commit past %d with the put still held carries the frontier %s, want %s", later, next.EndsFrontierAt, passed.EndsFrontierAt)
	}
	for _, c := range watch.all() {
		if c.SourceSeq >= at && !c.EndsFrontierAt.Equal(passed.EndsFrontierAt) {
			t.Fatalf("a commit past the mark's source with its put held carries the frontier %s, want %s", c.EndsFrontierAt, passed.EndsFrontierAt)
		}
	}

	put.Release()
	w.awaitRecord(t, sid, 1)
	advanceUntil(t, fake, 100*time.Millisecond, "the first commit after the put's outcome to leave the frontier out", func() (time.Time, bool) {
		got := w.committedFrontier(t, 0)
		return got, got.IsZero()
	})
}
