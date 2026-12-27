//go:build natslive

package scan_test

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// frontierSteps takes a stepped partition through holds of its ends, one drain of the views
// hand-off and one checkpoint commit at each step.
type frontierSteps struct {
	t   *testing.T
	w   *marksWorld
	p   *scan.Partition
	ctx context.Context
}

// step drains p's views hand-off and fails the test unless holdsEnds answers holding, the frontier
// is set exactly while it does, and the commit that follows carries the frontier, or leaves the
// field out while nothing holds; it answers the frontier.
func (s frontierSteps) step(what string, holding bool) time.Time {
	s.t.Helper()
	s.p.DrainMarks(s.ctx)
	return s.check(what, holding)
}

// check is step with no drain.
func (s frontierSteps) check(what string, holding bool) time.Time {
	s.t.Helper()
	if got := s.p.HoldsEnds(); got != holding {
		s.t.Fatalf("%s: holdsEnds answers %t, want %t", what, got, holding)
	}
	at, set := s.p.EndsFrontier()
	if set != holding {
		s.t.Fatalf("%s: the frontier is %s (set %t) while holdsEnds answers %t", what, at, set, holding)
	}
	if err := s.p.CommitStep(s.ctx); err != nil {
		s.t.Fatalf("%s: the commit step: %v", what, err)
	}
	if got := s.w.committedFrontier(s.t, 0); !got.Equal(at) {
		s.t.Fatalf("%s: the committed checkpoint carries the frontier %s, want %s", what, got, at)
	}
	return at
}

// same fails the test where the frontier moved from was while a hold stood.
func (s frontierSteps) same(what string, at, was time.Time) {
	s.t.Helper()
	if !at.Equal(was) {
		s.t.Fatalf("%s: the frontier moved from %s to %s while a hold stood", what, was, at)
	}
}

// writtenBackView is a view a reconcile's write-back left pending on a mark at seq of streamID.
func writtenBackView(streamID string, seq uint64) protocol.PendingView {
	mark := native.MarkPending{Owner: "legion", Actor: "actor", N: 1, BindingGeneration: 1, Source: native.MarkPosition{StreamID: streamID, Seq: seq}}
	return protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: mark}, Owner: "legion", P: protocol.Position{StreamID: streamID, Seq: seq}}
}

// The ends frontier follows holdsEnds: after every step the frontier is set exactly while
// holdsEnds answers true, and each commit carries it; ending one of two holds leaves it, and its
// time never moves while any hold stands. Each hold is set through the state the partition reads:
// the activation's hold while the reconcile's markcopy.* listing is held, the reconcile's gate (shut
// after a new identity, by an unreadable identity record and by a wake-key lost with
// envoy_fanout), a listed session the reconcile has not settled, a markheld.<sid> session, a view a
// write-back left pending, an end (c) waiting on an authority read, and each state of the copy rules'
// table "What each state allows an end" that lets no end apply: a mark store wake-key's stack cannot
// read, and a failed marks-on read with no wake-key. In a state in which no mark can stand nothing
// holds, once the partition has read it. The gate holds whatever the setting and the start guard
// answer; the setting off with no gate holds nothing.
func TestTheFrontierFollowsTheHoldPredicate(t *testing.T) {
	t.Parallel()
	t.Run("a scripted run through each hold, one after another and two at once", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		object := newObjectStandIn(t, 403)
		cfg := marksOn()
		cfg.MarksOnObject = object.reader(t, "gs://marks/on")
		listing := newSeamHold(t)
		config := w.marksConfig("fanout-a", cfg)
		config.MarksHooks.BeforeMarkcopyListing = listing.wait
		p := w.stepped(t, config)
		s := frontierSteps{t: t, w: w, p: p, ctx: testnats.Context(t)}
		listing.await(t, "the activation's markcopy.* listing to be held")

		activation := s.check("the activation's hold, its listing held", true)
		s.same("the activation's hold after a drain", s.step("the activation's hold after a drain", true), activation)
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.step("the listing returned with no session listed", false)

		p.ShutGate(true)
		gate := s.step("the reconcile's gate shut after a new identity", true)
		p.PostRestore("", scan.RestoreChange{Listed: true, Listing: []string{"ses_unsettled_0"}})
		s.same("the gate and a listed session not settled", s.step("the gate and a listed session not settled", true), gate)
		p.ShutGate(false)
		s.same("the gate opened, the listed session not settled", s.step("the gate opened, the listed session not settled", true), gate)
		p.PostRestore("ses_unsettled_0", scan.RestoreChange{Settle: true})
		s.step("the listed session settled", false)

		p.PostRestore("ses_held_0", scan.RestoreChange{Hold: true})
		held := s.step("a session held in markheld.<sid>", true)
		p.SetMarkView("ses_writtenback_0", writtenBackView(w.notifications, 1), nil)
		s.same("a markheld session and a write-back's pending view", s.step("a markheld session and a write-back's pending view", true), held)
		stepThrough(t, p, w.lastSeq(t))
		s.same("both holds once every source was taken", s.check("both holds once every source was taken", true), held)
		p.PostRestore("ses_held_0", scan.RestoreChange{Unhold: true})
		s.same("the write-back's pending view alone", s.step("the write-back's pending view alone", true), held)
		p.SetMarkView("ses_writtenback_0", nil, nil)
		s.step("the write-back's pending view decided", false)

		p.ShutGate(true)
		unreadable := s.step("an unreadable identity record's hold, the gate shut", true)
		p.NoteEndCWait("ses_endc_0", true)
		s.same("the gate and an end (c) waiting", s.step("the gate and an end (c) waiting", true), unreadable)
		p.ShutGate(false)
		s.same("an end (c) waiting alone", s.step("an end (c) waiting alone", true), unreadable)
		p.NoteEndCWait("ses_endc_0", false)
		s.step("the end (c) no longer waiting", false)

		p.ShutGate(true)
		s.step("a wake-key lost with envoy_fanout, the gate shut", true)
		p.ShutGate(false)
		s.step("the gate opened again", false)

		fanouttest.HeldPurge(t, w.ops, "$KV."+native.FanoutBucket+"."+native.WakeKeyKey)
		testwait.Until(t, "the marks gate to answer Held on a failed marks-on read", func() (scan.GateAnswer, bool) {
			answer := p.MarksGate().MarksOn(s.ctx)
			_, held := answer.(scan.Held)
			return answer, held
		})
		failed := s.step("a failed marks-on read", true)
		p.ShutGate(true)
		s.same("a failed marks-on read and the gate", s.step("a failed marks-on read and the gate", true), failed)
		p.ShutGate(false)
		w.plantWakeKey(t)
		testwait.Until(t, "the marks gate to answer On once wake-key reads again", func() (scan.GateAnswer, bool) {
			answer := p.MarksGate().MarksOn(s.ctx)
			_, on := answer.(scan.On)
			return answer, on
		})
		s.step("wake-key read again", false)
	})

	t.Run("the gate shut with the setting off, and the setting off with no gate", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		cfg := marksOn()
		cfg.Setting = false
		listing := newSeamHold(t)
		config := w.marksConfig("fanout-a", cfg)
		config.MarksHooks.BeforeMarkcopyListing = listing.wait
		p := w.stepped(t, config)
		s := frontierSteps{t: t, w: w, p: p, ctx: testnats.Context(t)}
		listing.await(t, "the activation's markcopy.* listing to be held")
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.step("the setting off with no gate", false)
		p.ShutGate(true)
		s.step("the gate shut with the setting off", true)
		p.ShutGate(false)
		s.step("the gate opened with the setting off", false)
	})

	t.Run("the gate shut with the start guard refused", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		// The guard probes on the storage connection; the marks store adapter reads on the pinned one.
		conn, proxy := w.rig.ConnectFanout(t, 0)
		proxy.RefuseRequests("$JS.API.STREAM.INFO.KV_"+native.MarksBucket, "")
		_, pinned := w.rig.ConnectFanout(t, 0)
		p, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, pinned, w.marksConfig("fanout-a", marksOn())), 0)
		if err != nil {
			t.Fatalf("activate partition 0: %v", err)
		}
		t.Cleanup(p.Close)
		s := frontierSteps{t: t, w: w, p: p, ctx: testnats.Context(t)}
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.step("the start guard refused with no gate", false)
		if _, off := p.MarksGate().MarksOn(s.ctx).(scan.Off); !off {
			t.Fatal("the marks gate does not answer off while the start guard's probe is refused")
		}
		p.ShutGate(true)
		s.step("the gate shut with the start guard refused", true)
		p.ShutGate(false)
		s.step("the gate opened with the start guard refused", false)
	})

	t.Run("a mark store that wake-key's stack cannot read", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		logs := &logtest.Buffer{}
		config := w.marksConfig("fanout-a", marksOn())
		config.Logger = slog.New(slog.NewTextHandler(logs, nil))
		p := w.stepped(t, config)
		s := frontierSteps{t: t, w: w, p: p, ctx: testnats.Context(t)}
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.step("both mark stores, the end durable and both ends-identity records read", false)
		record, ok := w.marksKey(t, native.EndsIdentityKey)
		if !ok {
			t.Fatal("envoy_session_marks holds no ends-identity")
		}
		for _, lost := range []struct {
			what, waitsOn string
			lose, restore func()
		}{
			{"envoy_session_marks' ends-identity that does not decode", "an ends-identity record",
				func() { w.put(t, native.MarksBucket, native.EndsIdentityKey, []byte("not an identity record")) },
				func() { w.put(t, native.MarksBucket, native.EndsIdentityKey, record) }},
			{"the end durable missing", "the partition's end durable",
				func() { w.deleteEndDurable(t, 0) },
				func() { w.provisionEndDurable(t, 0) }},
		} {
			lost.lose()
			held := s.step(lost.what, true)
			logtest.AwaitLogged(t, logs, lost.what+" named in the log", "the partition's state holds every end", lost.waitsOn)
			s.same(lost.what+", read again", s.step(lost.what+", read again", true), held)
			lost.restore()
			s.step(lost.what+", repaired", false)
		}
	})

	t.Run("both mark buckets missing at a start while wake-key stands", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{wake: true, object: http.StatusOK})
		p := w.stepped(t, w.marksConfig("fanout-a", w.marks(t, true)))
		s := frontierSteps{t: t, w: w.marksWorld, p: p, ctx: testnats.Context(t)}
		p.PostRestore("", scan.RestoreChange{Listed: true})
		p.ShutGate(false)
		s.step("the state alone, the reconcile listed and its gate open", true)
	})

	t.Run("a stack on which no mark can stand holds nothing, whatever else holds", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name   string
			object int
		}{
			{"the marks-on object absent", http.StatusNotFound},
			{"the object present before the first turn-on", http.StatusOK},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				w := startZeroWorld(t, zeroOptions{marks: true, object: row.object})
				listing := newSeamHold(t)
				config := w.marksConfig("fanout-a", w.marks(t, false))
				config.MarksHooks.BeforeMarkcopyListing = listing.wait
				p := w.stepped(t, config)
				s := frontierSteps{t: t, w: w.marksWorld, p: p, ctx: testnats.Context(t)}
				listing.await(t, "the activation's markcopy.* listing to be held")
				s.check("the activation's hold before the partition has read that state", true)
				s.step("the activation's hold once it has", false)
				p.ShutGate(true)
				s.step("a shut gate", false)
			})
		}
	})

	t.Run("a marks-on read that fails with no wake-key", func(t *testing.T) {
		t.Parallel()
		w := startZeroWorld(t, zeroOptions{marks: true, object: http.StatusForbidden})
		p := w.stepped(t, w.marksConfig("fanout-a", w.marks(t, false)))
		s := frontierSteps{t: t, w: w.marksWorld, p: p, ctx: testnats.Context(t)}
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.step("the failed marks-on read", true)
		w.object.status.Store(http.StatusNotFound)
		s.step("the object read absent", false)
	})

	t.Run("a view set again from pending at a restart", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_pending_again", 0)
		m := writtenBack(w.notifications, 1)
		w.putCopy(t, sid, native.MarkCopy{Pending: &m, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"}})
		listing := newSeamHold(t)
		config := w.marksConfig("fanout-a", marksOn())
		config.MarksHooks.BeforeMarkcopyListing = listing.wait
		p := w.stepped(t, config)
		s := frontierSteps{t: t, w: w, p: p, ctx: testnats.Context(t)}
		listing.await(t, "the activation's markcopy.* listing to be held")
		activation := s.check("the activation's hold and a view set again from pending", true)
		p.PostRestore("", scan.RestoreChange{Listed: true})
		s.same("the view set again from pending alone", s.step("the view set again from pending alone", true), activation)
		p.SetMarkView(sid, nil, nil)
		s.step("the view set again from pending decided", false)
	})

	t.Run("a mark write pending past the batch bound, committed through commitDue", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_bound", 0)
		w.owned(t, sid, ctxN(1), 1)
		hooks := fanouttest.NewMarkHooks()
		cfg := marksOn()
		cfg.StoreHooks = hooks.Hooks()
		config := w.marksConfig("fanout-a", cfg)
		config.Batch = 1
		w.startMarked(t, config)
		w.awaitCommittedFrontier(t, 0, "the activation's frontier to clear", clearedFrontier)
		watch := w.watchCheckpoints(t, 0)
		put := hooks.HoldRecordWrite(sid)
		_, at := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the mark's record put to be held", put.Held())
		if c := watch.firstPast(t, at); c.EndsFrontierAt.IsZero() {
			t.Fatalf("the commit that passed the mark's source %d with its write unsettled, %+v, carries no ends frontier", at, c)
		}
		put.Release()
		w.awaitCommittedFrontier(t, 0, "the frontier to clear once the mark's write settled", clearedFrontier)
	})

	t.Run("a mark write pending past the batch bound, committed through the routed arm's CommitIfFull", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_bound_routed", 0)
		hooks := fanouttest.NewMarkHooks()
		cfg := marksOn()
		cfg.StoreHooks = hooks.Hooks()
		config := w.marksConfig("fanout-a", cfg)
		config.Batch = 1
		conn, proxy := w.rig.ConnectFanout(t, 0)
		p, err := scan.ActivateRouted(testnats.Context(t), conn, w.pinnedThrough(t, proxy, config), 0)
		if err != nil {
			t.Fatalf("activate partition 0 routed: %v", err)
		}
		t.Cleanup(p.Close)
		ctx := testnats.Context(t)
		awaitGate(t, p)
		w.owned(t, sid, ctxN(1), 1)
		w.routeThrough(t, p, w.lastSeq(t))
		testwait.Until(t, "the activation's hold to end", func() (bool, bool) {
			if err := p.Turn(ctx); err != nil {
				t.Fatalf("a turn: %v", err)
			}
			_, set := p.EndsFrontier()
			return set, !set
		})
		put := hooks.HoldRecordWrite(sid)
		_, at := w.mark(t, sid, 1, 1)
		if err := p.Offer(w.sourceAt(t, p.Identity(), at)); err != nil {
			t.Fatalf("offer the mark: %v", err)
		}
		if err := p.Turn(ctx); err != nil {
			t.Fatalf("the turn that decides the mark: %v", err)
		}
		testwait.Receive(t, "the mark's record put to be held", put.Held())
		if err := p.CommitIfFull(ctx); err != nil {
			t.Fatalf("CommitIfFull: %v", err)
		}
		frontier, set := p.EndsFrontier()
		committed, _ := w.checkpointRecord(t, 0)
		if !set || committed.SourceSeq != at || !committed.EndsFrontierAt.Equal(frontier) {
			t.Fatalf("CommitIfFull past the mark's source %d with its write unsettled committed %+v; want the frontier %s (set %t) at %d", at, committed, frontier, set, at)
		}
		put.Release()
		testwait.Until(t, "the frontier to clear once the mark's write settled", func() (bool, bool) {
			if err := p.Turn(ctx); err != nil {
				t.Fatalf("a turn: %v", err)
			}
			_, set := p.EndsFrontier()
			return set, !set
		})
	})

	t.Run("a write-back's pending view that retire's hook decides", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_frontier_retire", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		hooks := fanouttest.NewMarkHooks()
		old := marksOn()
		old.StoreHooks = hooks.Hooks()
		a := w.activate(t, 0, w.marksConfig("fanout-a", old), 0)
		awaitGate(t, a.Partition)
		create := hooks.HoldRecordWrite(sid)
		_, p := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the old process's create to be held", create.Held())
		w.awaitCheckpoint(t, 0, p)
		w.awaitCheckpoint(t, 0, w.retireByRequest(t, c))
		a.conn.Close()

		cfg, step := w.retiringConfig("fanout-a", marksOn())
		cfg.CheckpointEvery = 200 * time.Millisecond
		b := w.activate(t, 0, cfg, 0)
		awaitWrittenBack(t, b.Partition, sid, 1)
		frontier := w.awaitCommittedFrontier(t, 0, "a commit carrying the frontier while the written-back view stands", setFrontier).EndsFrontierAt
		w.requireFrontierFor(t, 0, "the written-back view alone", frontier, time.Second)
		step.AwaitDone(t, "retire's hook deciding the written-back view", sid)
		w.awaitCommittedFrontier(t, 0, "the frontier to clear once retire's hook decided the view", clearedFrontier)
		create.Release()
	})

	t.Run("a live loss-mark head whose authority read is withheld beside own-retired heads", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_frontier_unanswered", 0)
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
		cfg.CheckpointEvery = 200 * time.Millisecond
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
		_, answerParts := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, auth)
		t.Cleanup(answerParts)
		testwait.Receive(t, "the views hand-off held after the loss-mark head", held)
		c.Retire()
		release()
		frontier := w.awaitCommittedFrontier(t, 0, "a commit carrying the frontier while the authority read is withheld", setFrontier).EndsFrontierAt
		w.requireStandsFor(t, "while the loss-mark head's authority read does not answer", sid, 2*time.Second)
		if got := w.committedFrontier(t, 0); !got.Equal(frontier) {
			t.Fatalf("while the authority read is withheld the committed frontier moved from %s to %s", frontier, got)
		}
		answerParts()
		w.awaitEndC(t, sid, 1)
		w.awaitCommittedFrontier(t, 0, "the frontier to clear once end (c) applied", clearedFrontier)
	})
}
