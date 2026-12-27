//go:build natslive

// End (c): a marked session's own stored retirement of its binding's contexts ends its mark, as
// derived from leader reads of its stored heads at each activation and takeover, at each accepted
// head and when a pending mark's write settles; a retirement an owner requested, a head catch-up
// collected and a head that does not decode never end it.

package scan_test

import (
	"crypto/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// retireByRequest commits c's retirement as an owner's requested retirement commits it: retired,
// with a retirement member naming the owner's term and the head's revision.
func (w *marksWorld) retireByRequest(t *testing.T, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	head := c.Head()
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: 1, Revision: w.headRevision(t, c.SID, c.Ctx)}
	head.Change = listenerwire.CatchupHeadChange{ID: hexOf(make([]byte, 16)), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	return c.Write(head)
}

// contextRecords is envoy_context_records as its operator reads and writes it.
func (w *marksWorld) contextRecords(t *testing.T) jetstream.KeyValue {
	t.Helper()
	kv, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	return kv
}

// collectHead deletes c's head key at its revision as catch-up's collector does: a deletion marker
// conditional on the revision it read.
func (w *marksWorld) collectHead(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.contextRecords(t).Delete(testnats.Context(t), key, jetstream.LastRevision(w.headRevision(t, c.SID, c.Ctx))); err != nil {
		t.Fatalf("collect the head of %s/%s: %v", c.SID, c.Ctx, err)
	}
}

// garbleHead replaces c's head with bytes that do not decode as a head, at its revision.
func (w *marksWorld) garbleHead(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.contextRecords(t).Update(testnats.Context(t), key, []byte("no head"), w.headRevision(t, c.SID, c.Ctx)); err != nil {
		t.Fatalf("garble the head of %s/%s: %v", c.SID, c.Ctx, err)
	}
}

// endCAnswer is fan-out's end (c) answer to sid's mark, false for none: an end answer with no key
// echoing case (c).
func (w *marksWorld) endCAnswer(t *testing.T, sid string) (native.EndAnswer, bool) {
	t.Helper()
	for _, m := range w.lane(t) {
		if a := m.msg.EndAnswer; a != nil && a.Session == sid && a.Echo.Key == "" && a.Echo.Case == native.MarkEndCaseC {
			return *a, true
		}
	}
	return native.EndAnswer{}, false
}

// awaitEndC waits until sid's record is ended (c) at n and its end (c) is answered ended.
func (w *marksWorld) awaitEndC(t *testing.T, sid string, n uint64) {
	t.Helper()
	w.awaitEnded(t, sid, native.MarkEndCaseC, n)
	answer := testwait.Until(t, "the end (c) answer of "+sid, func() (native.EndAnswer, bool) { return w.endCAnswer(t, sid) })
	if !endedBy(answer, native.MarkEndCaseC, n) {
		t.Errorf("the end (c) of %s is answered %+v, want ended (c) at N %d", sid, answer, n)
	}
}

// requireStandsFor fails the test where sid's record is ended within wait.
func (w *marksWorld) requireStandsFor(t *testing.T, what, sid string, wait time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if rec, _, ok := w.record(t, sid); !ok || rec.Ended != nil {
			t.Fatalf("%s: the record of %s is %+v (found %t), want it standing", what, sid, rec, ok)
		}
	}
}

// stopPastMarks stops a once its checkpoint has passed every source ENVOY_NOTIFICATIONS holds now,
// so its successor replays no mark and a successor's end (c) comes from its own derivation alone.
func (w *marksWorld) stopPastMarks(t *testing.T, a *activated) {
	t.Helper()
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", bus.Stream, err)
	}
	w.awaitCheckpoint(t, 0, status.LastSequence)
	a.stop()
}

// A mark whose session retires its binding's contexts by its own retirement while the mark's record
// write is in flight ends by (c) at its first check, when that write settles, and is answered
// ended; where they retire for absence, a retirement an owner requested, the mark stands.
func TestAnEndCWhenTheSessionRetiresItsContexts(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		name := map[bool]string{true: "its own retirement", false: "an owner's requested retirement"}[own]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_endc_retires", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			hooks := fanouttest.NewMarkHooks()
			cfg := marksOn()
			cfg.StoreHooks = hooks.Hooks()
			w.startMarked(t, w.marksConfig("fanout-a", cfg))
			hold := hooks.HoldRecordWrite(sid)
			id, _ := w.mark(t, sid, 1, 1)
			testwait.Receive(t, "the mark's record put to be held", hold.Held())
			if own {
				c.Retire()
			} else {
				w.retireByRequest(t, c)
			}
			hold.Release()
			if answer := w.awaitAnswer(t, sid, id); answer.Applied == nil {
				t.Fatalf("the mark is answered %+v, want applied", answer)
			}
			if own {
				w.awaitEndC(t, sid, 1)
				return
			}
			w.requireStandsFor(t, "its contexts retired by an owner's request", sid, 3*time.Second)
		})
	}
}

// End (c) is derived again at each start and takeover from leader reads of the stored heads: a
// session whose contexts all retire by its own retirement while the marks are stopped, their heads
// decided and passed by an owner that does no mark work, as a release from before it does, so the new
// owner never takes them as sources, ends (c) at the start; one whose contexts retire after the deposed owner stopped and
// before the new owner's takeover derives its ends, held there by BeforeTakeoverEndC, ends (c) at
// the takeover; a mark of binding 1 over contexts all of binding 0 and live stands at the start,
// and one whose binding-0 contexts all retired during the stop ends (c).
func TestEndCIsDerivedAgainAtStartAndTakeover(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	stopped, between := w.sessionIn(t, "ses_endc_stopped", 0), w.sessionIn(t, "ses_endc_between", 0)
	live0, retired0 := w.sessionIn(t, "ses_endc_live0", 0), w.sessionIn(t, "ses_endc_retired0", 0)
	s1, s2 := w.owned(t, stopped, ctxN(1), 1), w.owned(t, stopped, ctxN(2), 1)
	b1 := w.owned(t, between, ctxN(3), 1)
	w.owned(t, live0, ctxN(4), 0)
	r0 := w.owned(t, retired0, ctxN(5), 0)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, sid := range []string{stopped, between, live0, retired0} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	w.stopPastMarks(t, a)
	s1.Retire()
	s2.Retire()
	last := r0.Retire()
	markless := w.activate(t, 0, w.config("fanout-markless"), 0)
	w.awaitCheckpoint(t, 0, last)
	markless.stop()
	reached, released := make(chan struct{}), make(chan struct{})
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.MarksHooks.BeforeTakeoverEndC = func(uint32) {
		close(reached)
		<-released
	}
	w.startMarked(t, cfg)
	testwait.Receive(t, "the new owner's derivation of its ends to be held", reached)
	b1.Retire()
	close(released)
	w.awaitEndC(t, stopped, 1)
	w.awaitEndC(t, between, 1)
	w.awaitEndC(t, retired0, 1)
	w.requireStanding(t, "a binding-1 mark over live binding-0 contexts", live0, 1)
}

// No end (c) comes from a head catch-up collected or one that does not decode: a marked session
// whose binding's contexts all retired by their own retirement while fan-out was stopped ends (c)
// at start while their heads are stored; with each retired head deleted at the leader by a deletion
// marker conditional on its revision, as catch-up's collector deletes a head, no end (c) applies at
// the start or at a takeover; and with one of them replaced by bytes that do not decode beside the
// retired ones, none applies.
func TestNoEndCFromACollectedOrUndecodableHead(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	stored, collected, garbled := w.sessionIn(t, "ses_endc_stored", 0), w.sessionIn(t, "ses_endc_collected", 0), w.sessionIn(t, "ses_endc_garbled", 0)
	st := w.owned(t, stored, ctxN(1), 1)
	co1, co2 := w.owned(t, collected, ctxN(2), 1), w.owned(t, collected, ctxN(3), 1)
	ga1, ga2 := w.owned(t, garbled, ctxN(4), 1), w.owned(t, garbled, ctxN(5), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, sid := range []string{stored, collected, garbled} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	w.stopPastMarks(t, a)
	for _, c := range []*fanouttest.HeadContext{st, co1, co2, ga1, ga2} {
		c.Retire()
	}
	w.collectHead(t, co1)
	w.collectHead(t, co2)
	w.garbleHead(t, ga2)
	b := w.activate(t, 0, w.marksConfig("fanout-b", marksOn()), 0)
	awaitGate(t, b.Partition)
	w.awaitEndC(t, stored, 1)
	w.requireStandsFor(t, "at the start, its retired heads collected", collected, 2*time.Second)
	w.requireStanding(t, "at the start, a head that does not decode beside the retired one", garbled, 1)
	b.stop()
	w.startMarked(t, w.marksConfig("fanout-c", marksOn()))
	w.requireStandsFor(t, "at the takeover, its retired heads collected", collected, 3*time.Second)
	w.requireStanding(t, "at the takeover, a head that does not decode beside the retired one", garbled, 1)
}

// authorityOf is an authority of a session's context n naming owner at binding.
func authorityOf(t *testing.T, n, owner string, binding uint64) native.ContextAuthority {
	t.Helper()
	return native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, n), owner, binding)
}

// loseHead commits a loss mark over c's head, as catch-up marks a context whose state it lost: the
// head it holds, keeping Lost. It returns the sequence its sourced head landed at.
func loseHead(c *fanouttest.HeadContext) uint64 {
	head := c.Head()
	head.Lost = listenerwire.CatchupLostKept
	return c.Write(head)
}

// retireLost commits c's own retirement over its loss mark: retired with no retirement member, its
// status before unknown, keeping Lost. It returns the sequence its sourced head landed at.
func retireLost(t *testing.T, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	head := c.Head()
	head.StatusBefore = listenerwire.CatchupStatusUnknown
	head.Status = listenerwire.CatchupStatusRetired
	head.Change = listenerwire.CatchupHeadChange{ID: hexOf(id[:]), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	return c.Write(head)
}

// requireUnknown fails the test unless partition 0's committed state holds c's status unknown, as a
// loss mark leaves it.
func (w *marksWorld) requireUnknown(t *testing.T, what string, c *fanouttest.HeadContext) {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(0)+c.SID+"."+c.Ctx
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if err != nil {
		t.Fatalf("%s: read the committed state of %s/%s: %v", what, c.SID, c.Ctx, err)
	}
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("%s: decode the committed state of %s/%s: %v", what, c.SID, c.Ctx, err)
	}
	if state.Status != listenerwire.FanoutContextStatusUnknown {
		t.Errorf("%s: the committed status of %s/%s is %s, want unknown", what, c.SID, c.Ctx, state.Status)
	}
}

// awaitEndCWithin waits up to d for sid's record ended (c) at n, and fails the test past it.
func (w *marksWorld) awaitEndCWithin(t *testing.T, what, sid string, n uint64, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		rec, _, ok := w.record(t, sid)
		if ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseC && rec.Ended.N == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s on, the record of %s is %+v (found %t), want it ended (c) at N %d", what, d, sid, rec, ok, n)
		}
	}
}

// End (c) is checked after each accepted head of a marked session, also one that changes nothing in
// the core: a live loss-mark head whose authority read does not answer, beside the binding's
// own-retired head, holds the end (c) until the read answers naming another owner; a live loss-mark
// head whose authority is void names no owner and holds nothing; an own retirement that keeps Lost,
// which protocol.ApplyHead applies as no change with the forwarding status unknown, ends the mark;
// and a pending raise refused for room while the binding retires by its own retirement is checked
// at that refusal, its end (c) written once room frees.
func TestEndCIsCheckedAtEachAcceptedHead(t *testing.T) {
	t.Parallel()
	t.Run("a live loss-mark head whose authority read does not answer", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_endc_unanswered", 0)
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
		// The views hand-off is held once the loss-mark head is decided, so the end (c) check that
		// head queues reads the head's parts only once their read is withheld.
		var holdNext atomic.Bool
		var heldOnce, releasedOnce sync.Once
		held, released := make(chan struct{}), make(chan struct{})
		cfg := w.marksConfig("fanout-a", marksOn())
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
		_, answerParts := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, auth)
		t.Cleanup(answerParts)
		testwait.Receive(t, "the views hand-off held after the loss-mark head", held)
		c.Retire()
		release()
		w.requireStandsFor(t, "while the loss-mark head's authority read does not answer", sid, 13*time.Second)
		answerParts()
		w.awaitEndC(t, sid, 1)
	})
	for _, kind := range []fanouttest.AuthorityKind{fanouttest.Undecodable, fanouttest.FencedAbsent} {
		t.Run("a live loss-mark head whose authority is void, "+kind.String(), func(t *testing.T) {
			t.Parallel()
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_endc_void", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
			awaitGate(t, p)
			if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
				t.Fatalf("the mark is answered %+v, want applied", answer)
			}
			fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, kind, authorityOf(t, ctxN(2), nativeaccounts.RigOwner, 1))
			c.Retire()
			w.awaitEndCWithin(t, "beside a void loss-mark head", sid, 1, 5*time.Second)
			w.awaitEndC(t, sid, 1)
		})
	}
	t.Run("an own retirement that keeps Lost, which changes nothing in the core", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_endc_lost", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		w.awaitCheckpoint(t, 0, loseHead(c))
		w.requireUnknown(t, "after the loss mark", c)
		retired := retireLost(t, c)
		w.awaitEndC(t, sid, 1)
		w.awaitCheckpoint(t, 0, retired)
		w.requireUnknown(t, "after the own retirement that keeps Lost", c)
	})
	t.Run("a pending raise refused for room while the binding retires", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
		sid := w.sessionIn(t, "ses_endc_refused", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		hooks := fanouttest.NewMarkHooks()
		cfg := marksOn()
		cfg.StoreHooks = hooks.Hooks()
		w.startMarked(t, w.marksConfig("fanout-a", cfg))
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		hold := hooks.HoldRecordWrite(sid)
		id, _ := w.mark(t, sid, 1, 2)
		testwait.Receive(t, "the raise's record put to be held", hold.Held())
		c.Retire()
		filler := w.fillMarks(t)
		hold.Release()
		if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Fatalf("the raise is answered %+v, want refused: full", answer)
		}
		w.requireStanding(t, "while envoy_session_marks is full", sid, 1)
		w.freeMarks(t, filler)
		w.awaitEndC(t, sid, 1)
	})
}

// A marked session whose binding's contexts are loss-mark contexts, held unknown in the heads view,
// ends by (c) once it retires them by its own retirement, their stored heads retired with no
// retirement member and keeping Lost, while the core's forwarding status stays unknown: while
// fan-out runs, at a restart and at a takeover. A session whose loss-mark context an owner's
// requested retirement retired stays marked throughout.
func TestALossMarkSessionsOwnRetirementEndsItsMarkByC(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	running, restart := w.sessionIn(t, "ses_lossc_running", 0), w.sessionIn(t, "ses_lossc_restart", 0)
	takeover, requested := w.sessionIn(t, "ses_lossc_takeover", 0), w.sessionIn(t, "ses_lossc_requested", 0)
	sessions := []string{running, restart, takeover, requested}
	ctxs := map[string]*fanouttest.HeadContext{}
	for i, sid := range sessions {
		ctxs[sid] = w.owned(t, sid, ctxN(i+1), 1)
	}
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	var lost uint64
	for _, sid := range sessions {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
		lost = max(lost, loseHead(ctxs[sid]))
	}
	w.awaitCheckpoint(t, 0, lost)
	for _, sid := range sessions {
		w.requireUnknown(t, "after its loss mark", ctxs[sid])
	}

	retireLost(t, ctxs[running])
	w.awaitEndC(t, running, 1)
	w.retireByRequest(t, ctxs[requested])
	w.stopPastMarks(t, a)
	retireLost(t, ctxs[restart])
	b := w.activate(t, 0, w.marksConfig("fanout-b", marksOn()), 0)
	awaitGate(t, b.Partition)
	w.awaitEndC(t, restart, 1)
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s's last sequence: %v", bus.Stream, err)
	}
	w.awaitCheckpoint(t, 0, status.LastSequence)
	b.crash()
	last := retireLost(t, ctxs[takeover])
	w.startMarked(t, w.marksConfig("fanout-c", marksOn()))
	w.awaitEndC(t, takeover, 1)
	w.requireStandsFor(t, "its loss-mark context retired by an owner's request", requested, 2*time.Second)
	w.awaitCheckpoint(t, 0, last)
	for _, sid := range []string{running, restart, takeover} {
		w.requireUnknown(t, "after its own retirement that keeps Lost", ctxs[sid])
	}
}
