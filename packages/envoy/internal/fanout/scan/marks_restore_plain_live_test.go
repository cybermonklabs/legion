//go:build natslive

package scan_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// seamHold holds a test seam's caller the first time it reaches the seam, until the test releases
// it; reached is closed once it is held.
type seamHold struct {
	reached, released chan struct{}
	reach, release    sync.Once
}

// newSeamHold is a hold the test releases, at the latest when it ends.
func newSeamHold(t *testing.T) *seamHold {
	h := &seamHold{reached: make(chan struct{}), released: make(chan struct{})}
	t.Cleanup(h.Release)
	return h
}

// wait holds its caller until the release.
func (h *seamHold) wait() {
	h.reach.Do(func() { close(h.reached) })
	<-h.released
}

// Release lets every held caller go on.
func (h *seamHold) Release() { h.release.Do(func() { close(h.released) }) }

// await waits until a caller reached h.
func (h *seamHold) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, h.reached)
}

// refusingStore is a marks store whose first writes of session sid, left of them, are refused for
// room; tries counts its writes of sid.
type refusingStore struct {
	scan.MarkStore
	sid         string
	left, tries *atomic.Int32
}

func (s refusingStore) Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
	if w.Session == s.sid {
		s.tries.Add(1)
		if s.left.Add(-1) >= 0 {
			return store.Refused{Reason: store.Reason{Code: 10077, Description: "maximum bytes exceeded"}}, nil
		}
	}
	return s.MarkStore.Write(ctx, owner, w)
}

// listedRecord plants sid's standing record of N 1 and its equal copy, as a mark applied before the
// start leaves them.
func (w *marksWorld) listedRecord(t *testing.T, sid string) native.MarkRecord {
	t.Helper()
	rec := standingRecord(w.notifications, 1, 1)
	w.putMarkRecord(t, sid, rec)
	w.putCopy(t, sid, native.MarkCopy{Record: &rec})
	return rec
}

// stepUntil steps p by hand, a copy step and a commit step at a time, until done holds. A copy step
// that finds no source within a second ends, and the next step first puts a direct mail of
// sentinel, so the partition's hand-off is served without a backlog of sentinels ahead of the
// test's own sources.
func (w *marksWorld) stepUntil(t *testing.T, p *scan.Partition, sentinel, what string, done func() bool) {
	t.Helper()
	idle := false
	for range 60 {
		for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if done() {
				return
			}
		}
		if idle {
			w.directMail(t, sentinel)
		}
		ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
		err := p.CopyStep(ctx)
		idle = ctx.Err() != nil
		cancel()
		if err != nil && !idle {
			t.Fatalf("partition 0's copy step: %v", err)
		}
		if err := p.CommitStep(testnats.Context(t)); err != nil {
			t.Fatalf("partition 0's commit step: %v", err)
		}
	}
	t.Fatalf("stepping partition 0 by hand: gave up waiting for %s", what)
}

// requireHeldWithin fails the test unless the put held reaches its hold within ten seconds.
func requireHeldWithin(t *testing.T, held *testnats.Withheld, what string) {
	t.Helper()
	select {
	case <-held.Held():
	case <-time.After(10 * time.Second):
		t.Fatalf("within 10 s %s reached no hold", what)
	}
}

// A takeover or restart with no new identity gates nothing: marks apply at once, copies and
// checkpoints go on, and a refused forward write of an end is retried in the background. Only the
// ends wait: every session's while the reconcile's markcopy.* listing has not returned, and after
// it each listed session's until the reconcile settles it, MarkPending answering
// ReconcileUnsettled meanwhile, while a session with no markcopy.* key is not held. A written-back
// view reaches the pending seam only through the views hand-off, on the partition's goroutine; and
// a copy this activation's own mark wrote while its listed session waited is left as written. At a
// restart while the old process's create is held, the owner's end (a) of its N, put before or after
// the listing returns, waits until the reconcile writes the copy back, then lands ended (a) at the
// revision read, and the released create is refused (CR42).
func TestAPlainRestartGatesNothing(t *testing.T) {
	t.Parallel()
	t.Run("a takeover with no new identity", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		first, fresh, ended := w.sessionIn(t, "ses_plain_first", 0), w.sessionIn(t, "ses_plain_fresh", 0), w.sessionIn(t, "ses_plain_ended", 0)
		c := w.owned(t, first, ctxN(1), 1)
		w.owned(t, fresh, ctxN(1), 1)
		w.owned(t, ended, ctxN(1), 1)

		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		if answer := w.markAnswered(t, first, 1, 1); answer.Applied == nil {
			t.Fatalf("the first owner's mark is answered %+v, want applied", answer)
		}
		a.crash()

		rec := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, ended, rec)
		endedCopy := rec
		endedCopy.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: 1, Applied: rec.Source, At: rec.MarkedAt.Add(time.Hour), Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
		endedCopy.Version, endedCopy.Term = 2, earlierTerm
		w.putCopy(t, ended, native.MarkCopy{Record: &endedCopy})
		var left, tries atomic.Int32
		left.Store(2)
		cfg := w.marksConfig("fanout-b", marksOn())
		cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
			return refusingStore{MarkStore: s, sid: ended, left: &left, tries: &tries}
		}
		b := w.activate(t, 0, cfg, 0)
		awaitGate(t, b.Partition)
		if answer := w.markAnswered(t, fresh, 1, 1); answer.Applied == nil {
			t.Fatalf("after the takeover a first mark is answered %+v, want applied at once", answer)
		}
		mail := w.directMail(t, first)
		testwait.Until(t, "the new owner to copy the marked session's mail and commit past it", func() (uint64, bool) {
			copies := w.mailboxCopies(t, c)
			cp := w.fullCheckpoint(t, 0)
			return cp.SourceSeq, len(copies) > 0 && cp.SourceSeq >= mail
		})
		got := testwait.Until(t, "the refused forward write of the end to land", func() (native.MarkRecord, bool) {
			got, _, ok := w.record(t, ended)
			return got, ok && got.Ended != nil
		})
		if got.Ended.Case != native.MarkEndCaseA || got.Ended.N != 1 || tries.Load() < 3 {
			t.Errorf("the end's forward write landed as %+v after %d tries, want ended (a) at N 1 after two refusals for room", got, tries.Load())
		}
	})

	t.Run("the markcopy listing held", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		listed, unlisted := w.sessionIn(t, "ses_plain_listed", 0), w.sessionIn(t, "ses_plain_unlisted", 0)
		w.owned(t, listed, ctxN(1), 1)
		w.owned(t, unlisted, ctxN(1), 1)
		w.listedRecord(t, listed)
		hold := newSeamHold(t)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeMarkcopyListing = hold.wait
		p := w.startMarked(t, cfg)
		hold.await(t, "the reconcile's markcopy.* listing to be held")
		for _, sid := range []string{listed, unlisted} {
			if pending := p.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
				t.Errorf("before the listing returns MarkPending(%s) answers %T, want ReconcileUnsettled", sid, pending)
			}
		}
		w.putOwnerEnd(t, listed, native.MarkEndCaseA, 1, 1)
		w.putOwnerEnd(t, unlisted, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "before the listing returns", listed, ownerEndKey(t, listed), 2*time.Second)
		w.requireNoEndAnswer(t, "before the listing returns", unlisted, ownerEndKey(t, unlisted), 0)
		hold.Release()
		if answer := w.awaitEndAnswer(t, listed, ownerEndKey(t, listed)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the listing returned the end is answered %+v, want ended (a) at N 1", answer)
		}
		w.awaitEndAnswer(t, unlisted, ownerEndKey(t, unlisted))
	})
}

func TestAPlainRestartGatesNothingForAListedSessionHeldBeforeItsRead(t *testing.T) {
	t.Parallel()
	t.Run("a listed session held before its read", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		listed, unlisted := w.sessionIn(t, "ses_plain_listed", 0), w.sessionIn(t, "ses_plain_unlisted", 0)
		w.owned(t, listed, ctxN(1), 1)
		w.owned(t, unlisted, ctxN(1), 1)
		w.listedRecord(t, listed)
		hold := newSeamHold(t)
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeReconcileSession = func(sid string) {
			if sid == listed {
				hold.wait()
			}
		}
		p := w.startMarked(t, cfg)
		hold.await(t, "the reconcile to hold the listed session before its read")
		testwait.Until(t, "the session with no markcopy.* key to be held no longer", func() (marks.Pending, bool) {
			pending := p.MarkPending(unlisted)
			return pending, pending == (marks.NotPending{})
		})
		if pending := p.MarkPending(listed); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("before its read MarkPending of the listed session answers %T, want ReconcileUnsettled", pending)
		}
		w.putOwnerEnd(t, listed, native.MarkEndCaseA, 1, 1)
		w.putOwnerEnd(t, unlisted, native.MarkEndCaseA, 1, 1)
		w.awaitEndAnswer(t, unlisted, ownerEndKey(t, unlisted))
		w.requireNoEndAnswer(t, "while the listed session is unsettled", listed, ownerEndKey(t, listed), 2*time.Second)
		hold.Release()
		if answer := w.awaitEndAnswer(t, listed, ownerEndKey(t, listed)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the session settled its end is answered %+v, want ended (a) at N 1", answer)
		}
	})
}

func TestAPlainRestartGatesNothingForAListedCopyWhoseReadFails(t *testing.T) {
	t.Parallel()
	t.Run("a listed copy whose read fails", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_plain_unread", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.listedRecord(t, sid)
		var unread *testnats.ReplacedAnswers
		a := w.activateVia(t, w.marksConfig("fanout-a", marksOn()), func(proxy *testnats.Proxy) {
			unread = proxy.NoMessageAnswers(t, "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket, native.MarkCopyKeyPrefix+sid, 1<<20)
		})
		awaitGate(t, a.Partition)
		testwait.Until(t, "the reconcile to hold the unread session under reconcile_put", func() ([]scan.ReconcileHold, bool) {
			held := a.MarkStats().ReconcileHeld
			return held, slices.Contains(held, scan.ReconcileHold{Step: "reconcile_put"})
		})
		if pending := a.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("while its copy cannot be read MarkPending answers %T, want ReconcileUnsettled", pending)
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "while the listed copy cannot be read", sid, ownerEndKey(t, sid), 3*time.Second)
		if _, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid); ok {
			t.Errorf("at a plain start the reconcile wrote %s%s, want the session held in memory alone", native.MarkHeldKeyPrefix, sid)
		}
		if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
			t.Errorf("at a plain start the reconcile wrote %s%s, want the session held in memory alone", native.HeldKeyPrefix, sid)
		}
		unread.Release()
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the copy reads the end is answered %+v, want ended (a) at N 1", answer)
		}
		testwait.Until(t, "the reconcile_put hold to clear once the session settles", func() ([]scan.ReconcileHold, bool) {
			held := a.MarkStats().ReconcileHeld
			return held, !slices.Contains(held, scan.ReconcileHold{Step: "reconcile_put"})
		})
	})
}

func TestAPlainRestartGatesNothingForListedKeysThatDoNotDecode(t *testing.T) {
	t.Parallel()
	t.Run("a listed record and copy that do not decode", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_plain_undecodable", 0)
		w.owned(t, sid, ctxN(1), 1)
		older := w.listedRecord(t, sid)
		snap := fanouttest.SnapshotBucket(t, w.ops, native.MarksBucket)
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, undecodable)
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, undecodable)
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		markheld := func(want string) {
			t.Helper()
			testwait.Until(t, "markheld."+sid+" under the change "+want, func() (native.MarkHeld, bool) {
				value, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
				if !ok {
					return native.MarkHeld{}, false
				}
				h, err := native.DecodeMarkHeld(value)
				return h, err == nil && h.Changed == want
			})
			testwait.Until(t, "held."+sid, func() (bool, bool) {
				_, ok := w.marksKey(t, native.HeldKeyPrefix+sid)
				return ok, ok
			})
		}
		markheld(native.MarkHeldChangeNone)
		testwait.Until(t, "the held series to count the session", func() (int, bool) {
			n := a.MarkStats().Held
			return n, n == 1
		})
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		w.requireNoEndAnswer(t, "while the session's record does not decode", sid, ownerEndKey(t, sid), 3*time.Second)

		w.repairMarks(t, a.Partition, a.proxy, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
		markheld(native.MarkHeldChangeMarks)
		time.Sleep(2 * time.Second)
		if value, ok := w.fanoutKey(t, native.MarkCopyKeyPrefix+sid); !ok || string(value) != string(undecodable) {
			t.Errorf("after the repair the copy reads %q (found %t), want it left as it stood, never written from the older record", value, ok)
		}
		if got, _, ok := w.record(t, sid); !ok || got.Version != older.Version {
			t.Errorf("after the repair the record reads %+v (found %t), want the older record the repair restored", got, ok)
		}
		if pending := a.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("after the repair MarkPending answers %T, want the session still held", pending)
		}
		w.requireNoEndAnswer(t, "after the repair, while the copy does not decode", sid, ownerEndKey(t, sid), 0)
	})
}

func TestAPlainRestartGatesNothingWithTheViewsHandOffHeld(t *testing.T) {
	t.Parallel()
	t.Run("the views hand-off held", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_plain_handoff", 0)
		w.owned(t, sid, ctxN(1), 1)
		held := standingRecord(w.notifications, 1, 1)
		w.putMarkRecord(t, sid, held)
		raise := standingRecord(w.notifications, 2, 3)
		raise.Version, raise.Term = 2, earlierTerm
		w.putCopy(t, sid, native.MarkCopy{Record: &raise})
		listing, views := newSeamHold(t), newSeamHold(t)
		var armed atomic.Bool
		seam := &scan.RecordingPendingSeam{}
		marksCfg := marksOn()
		marksCfg.Pending = seam
		cfg := w.marksConfig("fanout-a", marksCfg)
		cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
		cfg.MarksHooks.HoldViews = func(uint32) {
			if armed.Load() {
				views.wait()
			}
		}
		p := w.startMarked(t, cfg)
		listing.await(t, "the reconcile's listing to be held")
		armed.Store(true)
		views.await(t, "the partition to hold its views hand-off")
		listing.Release()
		testwait.Until(t, "the reconcile to write the raise's copy back", func() (native.MarkCopy, bool) {
			c, ok := w.copyOf(t, sid)
			return c, ok && c.Pending != nil && c.Record != nil && c.Record.N == 1
		})
		time.Sleep(500 * time.Millisecond)
		if calls := seam.Calls(); len(calls) != 0 {
			t.Errorf("while the hand-off is held the pending seam took %+v, want no call", calls)
		}
		if pending := p.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("while the hand-off is held MarkPending answers %T, want ReconcileUnsettled", pending)
		}
		views.Release()
		awaitWrittenBack(t, p, sid, 2)
		testwait.Until(t, "SetPending at the written-back mark's source", func() ([]scan.PendingCall, bool) {
			return seam.Calls(), slices.Contains(seam.Calls(), scan.PendingCall{Sid: sid, Pos: positionOf(raise.Source)})
		})
	})
}

func TestAPlainRestartGatesNothingForACopyOfThisActivationsTerm(t *testing.T) {
	t.Parallel()
	t.Run("a copy of this activation's term", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		before, raised := w.sessionIn(t, "ses_plain_before", 0), w.sessionIn(t, "ses_plain_raised", 0)
		w.owned(t, before, ctxN(1), 1)
		w.owned(t, raised, ctxN(1), 1)
		w.listedRecord(t, before)
		w.listedRecord(t, raised)
		hooks := fanouttest.NewMarkHooks()
		hold := newSeamHold(t)
		settled := make(chan string, 8)
		seam := &scan.RecordingPendingSeam{}
		marksCfg := marksOn()
		marksCfg.Pending, marksCfg.StoreHooks = seam, hooks.Hooks()
		cfg := w.marksConfig("fanout-a", marksCfg)
		cfg.MarksHooks.BeforeReconcileSession = func(sid string) {
			if sid == raised {
				hold.wait()
			}
		}
		cfg.MarksHooks.ReconcileSettled = func(sid string) { settled <- sid }
		w.startMarked(t, cfg)
		hold.await(t, "the reconcile to hold the second listed session before its read")
		record := hooks.HoldRecordWrite(raised)
		id, at := w.mark(t, raised, 1, 2)
		testwait.Receive(t, "the raise's record write to be held", record.Held())
		hold.Release()
		testwait.Until(t, "the reconcile to settle the raised session", func() (string, bool) {
			for {
				select {
				case sid := <-settled:
					if sid == raised {
						return sid, true
					}
				default:
					return "", false
				}
			}
		})
		if c, ok := w.copyOf(t, raised); !ok || c.Record == nil || c.Record.N != 2 || c.Pending != nil {
			t.Errorf("with the raise's record write held the copy is %+v (found %t), want the raise of N 2 left as this activation wrote it", c, ok)
		}
		for _, call := range seam.Calls() {
			if call.Sid == raised && !call.End && call.Pos.Seq != at {
				t.Errorf("the pending seam took %+v, want SetPending of the raised session only at its mark's source %d", call, at)
			}
		}
		record.Release()
		if answer := w.awaitAnswer(t, raised, id); answer.Applied == nil {
			t.Errorf("the raise is answered %+v, want applied", answer)
		}
		w.awaitRecord(t, raised, 2)
		time.Sleep(time.Second)
		if n := len(w.answersTo(t, raised, id)); n != 1 {
			t.Errorf("the raise is answered %d times, want once", n)
		}
	})
}

func TestAPlainRestartGatesNothingForAnEndOfTheOldProcesssHeldCreate(t *testing.T) {
	t.Parallel()
	endOfTheOldProcesssHeldCreate(t, heldCreateRow{name: "before the listing returns"})
}

func TestAPlainRestartGatesNothingForAnEndOfTheOldProcesssHeldCreateAfterTheListing(t *testing.T) {
	t.Parallel()
	endOfTheOldProcesssHeldCreate(t, heldCreateRow{name: "after the listing returns", after: true})
}

// heldCreateRow is an end of the old process's held create, put after the restart's markcopy.*
// listing returns where after, and before it otherwise.
type heldCreateRow struct {
	name  string
	after bool
}

func endOfTheOldProcesssHeldCreate(t *testing.T, row heldCreateRow) {
	t.Run("an end of the old process's held create put "+row.name, func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_plain_held_create", 0)
		w.owned(t, sid, ctxN(1), 1)
		// The restart stops the old process, whose store then sends nothing, so its create is held in
		// transit rather than at the store.
		a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
		awaitGate(t, a.Partition)
		create := a.proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, "")
		_, p := w.mark(t, sid, 1, 1)
		requireHeldWithin(t, create, "the old process's record put of "+sid)
		w.awaitCheckpoint(t, 0, p)
		deposed, ok := w.copyOf(t, sid)
		if !ok || deposed.Record == nil || deposed.Record.N != 1 {
			t.Fatalf("with its record put held the old process's copy is %+v (found %t), want its create of N 1", deposed, ok)
		}
		a.conn.Close()

		listing, session := newSeamHold(t), newSeamHold(t)
		seam := &scan.RecordingPendingSeam{}
		marksCfg := marksOn()
		marksCfg.Pending = seam
		cfg := w.marksConfig("fanout-a", marksCfg)
		cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
		cfg.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				session.wait()
			}
		}
		restarted := w.startMarked(t, cfg)
		listing.await(t, "the restart's markcopy.* listing to be held")
		if !row.after {
			w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
			w.requireNoEndAnswer(t, "before the listing returns", sid, ownerEndKey(t, sid), 2*time.Second)
		}
		listing.Release()
		session.await(t, "the reconcile to hold the listed session before its read")
		if row.after {
			w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		}
		w.requireNoEndAnswer(t, "after the listing returns, before the session settles", sid, ownerEndKey(t, sid), 2*time.Second)
		if pending := restarted.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("before the session settles MarkPending answers %T, want ReconcileUnsettled", pending)
		}
		session.Release()
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("once the session settled the end is answered %+v, want ended (a) at N 1", answer)
		}
		rec := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		_, endedAt, _ := w.record(t, sid)
		if rec.N != 1 || rec.PublicationID != deposed.Record.PublicationID || rec.Source != deposed.Record.Source {
			t.Errorf("the ended record is %+v, want the written-back create of N 1 ended (a)", rec)
		}
		requireCallWithin(t, "the restart's write-back", seam, scan.PendingCall{Sid: sid, Pos: positionOf(deposed.Record.Source)}, 2*time.Second)
		create.Release()
		time.Sleep(time.Second)
		if got, revision, ok := w.record(t, sid); !ok || revision != endedAt || !sameMark(got, rec) {
			t.Errorf("after the old process's create was released the record is %+v at %d (found %t), want the ended record at %d: the create refused", got, revision, ok, endedAt)
		}
	})
}

func TestAPlainRestartGatesNothingForAReplayBeforeTheReconcileReachesItsSession(t *testing.T) {
	t.Parallel()
	replayBeforeTheReconcileReachesItsSession(t, replayRow{name: "answered not_owner"})
}

func TestAPlainRestartGatesNothingForAReplayBeforeTheReconcileReachesItsSessionAnsweredEnded(t *testing.T) {
	t.Parallel()
	replayBeforeTheReconcileReachesItsSession(t, replayRow{name: "answered ended under the owner's stored end", ended: true})
}

// replayRow is a replay stepped by hand before the reconcile reaches its session, under the owner's
// stored end where ended, and with the session's context retired by request otherwise.
type replayRow struct {
	name  string
	ended bool
}

func replayBeforeTheReconcileReachesItsSession(t *testing.T, row replayRow) {
	t.Run("a replay stepped by hand "+row.name+" before the reconcile reaches its session", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid, other := w.sessionIn(t, "ses_plain_stepped", 0), w.sessionIn(t, "ses_plain_stepped_other", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		w.owned(t, other, ctxN(1), 1)
		cfg := w.marksConfig("fanout-a", marksOn())
		fake := clocktest.New(time.Now())
		cfg.Clock = fake
		a := w.activate(t, 0, cfg, 0)
		awaitGate(t, a.Partition)
		w.awaitRegistered(t, c)
		create := a.proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, "")
		id, p := w.mark(t, sid, 1, 1)
		requireHeldWithin(t, create, "the deposed owner's record put of "+sid)
		deposed, ok := w.copyOf(t, sid)
		if !ok || deposed.Record == nil || deposed.Record.N != 1 {
			t.Fatalf("with its record put held the deposed copy is %+v (found %t), want its create of N 1", deposed, ok)
		}
		if row.ended {
			w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		} else {
			w.retireByRequest(t, c)
		}
		if got := w.checkpoint(t, 0); got >= p {
			t.Fatalf("the deposed owner's checkpoint is at %d, want it below the mark at %d", got, p)
		}

		reach := newSeamHold(t)
		seam := &scan.RecordingPendingSeam{}
		marksCfg := marksOn()
		marksCfg.Pending = seam
		next := w.marksConfig("fanout-b", marksCfg)
		next.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				reach.wait()
			}
		}
		conn, proxy := w.rig.ConnectFanout(t, 0)
		b, err := scan.Activate(testnats.Context(t), conn, w.pinnedThrough(t, proxy, next), 0)
		if err != nil {
			t.Fatalf("activate partition 0 as fanout-b: %v", err)
		}
		t.Cleanup(b.Close)
		// On its held clock the deposed owner's pass would never meet the takeover's fence, and the
		// deliveries it holds would reach the new owner only after the durable's acknowledgement wait.
		awaitWithin(t, 10*time.Second, fake, time.Minute, "the deposed owner to stop at the takeover's fence", func() (error, bool) {
			err := a.Err()
			return err, err != nil
		})
		reach.await(t, "the reconcile to hold the session before its read")
		w.stepUntil(t, b, other, "the replay's answer", func() bool {
			_, _, ok := w.answerTo(t, sid, id)
			return ok
		})
		answer, _, _ := w.answerTo(t, sid, id)
		if row.ended && !(answer.Ended != nil && answer.Ended.Case == native.MarkEndCaseA && answer.Ended.N == 1) {
			t.Errorf("the replay is answered %+v, want ended by the owner's end (a) at N 1", answer)
		}
		if !row.ended && (answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner) {
			t.Errorf("the replay is answered %+v, want refused: not_owner", answer)
		}
		if pending := b.MarkPending(sid); pending != (marks.ReconcileUnsettled{}) {
			t.Errorf("at the replay MarkPending answers %T, want ReconcileUnsettled", pending)
		}

		reach.Release()
		testwait.Until(t, "the reconcile to write the deposed copy back with pending", func() (native.MarkCopy, bool) {
			got, ok := w.copyOf(t, sid)
			return got, ok && got.Record == nil && got.Tombstone == nil && got.Pending != nil && got.Pending.N == 1
		})
		w.stepUntil(t, b, other, "the written-back view", func() bool {
			wb, ok := b.MarkPending(sid).(marks.PendingWrittenBack)
			return ok && wb.Mark.N == 1
		})
		requireCallWithin(t, "the views hand-off", seam, scan.PendingCall{Sid: sid, Pos: positionOf(deposed.Record.Source)}, 2*time.Second)
		endCase := native.MarkEndCaseA
		if row.ended {
			// The ends step reads the session's heads through the partition's hand-off, which only
			// the partition's steps serve.
			w.stepUntil(t, b, other, "the stored end's answer", func() bool {
				return len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))) > 0
			})
			if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
				t.Errorf("the stored end is answered %+v, want ended (a) at N 1", answer)
			}
		} else {
			endCase = native.MarkEndCaseM
			retry, _ := w.mark(t, sid, 1, 1)
			w.stepUntil(t, b, other, "the owner's retry's answer", func() bool {
				_, _, ok := w.answerTo(t, sid, retry)
				return ok
			})
			w.requireNotOwner(t, "the owner's retry with no live head", sid, retry)
		}
		rec := w.awaitEnded(t, sid, endCase, 1)
		_, endedAt, _ := w.record(t, sid)
		if rec.PublicationID != deposed.Record.PublicationID || rec.Source != deposed.Record.Source {
			t.Errorf("the ended record is %+v, want the written-back create of N 1 ended (%s) from pending", rec, endCase)
		}
		create.Release()
		time.Sleep(time.Second)
		if got, revision, ok := w.record(t, sid); !ok || revision != endedAt || !sameMark(got, rec) {
			t.Errorf("after the deposed create was released the record is %+v at %d (found %t), want the ended record at %d: the create refused", got, revision, ok, endedAt)
		}
	})
}
