//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// shortLiveness is a world whose liveness keys age out in three seconds, so a successor takes over
// soon after its predecessor's last renewal.
var shortLiveness = fanouttest.Options{LivenessAge: 3 * time.Second}

// markedAndRetired starts owner holder, applies sid's mark at N 1 of binding 1, has an owner's
// request retire c, and stops the owner once its checkpoint has passed every source, so its
// successor replays neither the mark nor the retirement.
func (w *marksWorld) markedAndRetired(t *testing.T, holder, sid string, c *fanouttest.HeadContext) {
	t.Helper()
	a := w.activate(t, 0, w.marksConfig(holder, marksOn()), 0)
	awaitGate(t, a.Partition)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
	}
	w.retireByRequest(t, c)
	w.stopPastMarks(t, a)
}

// retiringConfig is holder's configuration with marks, with a retire step.
func (w *marksWorld) retiringConfig(holder string, marks *scan.MarksLoopConfig) (scan.Config, *fanouttest.RetireStep) {
	cfg := w.marksConfig(holder, marks)
	return cfg, fanouttest.NewRetireStep(&cfg)
}

// deposedPut puts rec as sid's record in envoy_session_marks as a deposed owner's put lands, by
// compare-and-set at expected, the record's revision it read, 0 for a create; it answers the
// revision stored, or the stream's refusal.
func (w *marksWorld) deposedPut(t *testing.T, sid string, rec native.MarkRecord, expected uint64) (uint64, error) {
	t.Helper()
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the deposed record of %s: %v", sid, err)
	}
	msg := &natsgo.Msg{Subject: "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid, Data: value, Header: natsgo.Header{}}
	ack, err := w.ops.JetStream("KV_"+native.MarksBucket).PublishMsg(testnats.Context(t), msg, jetstream.WithExpectLastSequencePerSubject(expected))
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// requireRefused fails the test unless err is the stream's refusal of a put whose expected last
// sequence of its subject no longer holds.
func requireRefused(t *testing.T, what string, err error) {
	t.Helper()
	var api *jetstream.APIError
	if !errors.As(err, &api) || api.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		t.Errorf("%s: the deposed put answered %v, want refused for the subject's last sequence", what, err)
	}
}

// A new owner's retire-end hook reports not done while its start's reconcile has not settled the
// session: before the reconcile's markcopy.* listing returns, and after it while the reconcile holds
// the listed session before its read; once the reconcile settles the session the hook decides from
// the record and the pending form the reconcile left. In a restart with no takeover while the old
// process's create is held, the reconcile writes that create back, the hook decides the
// written-back view at once with case (m) at revision 0, and the released create is refused.
func TestRetireWaitsForAnUnsettledSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		listing bool
	}{
		{"the markcopy listing held", true},
		{"the listed session held before its read", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, shortLiveness)
			sid := w.sessionIn(t, "ses_moveback_unsettled", 0)
			c := w.owned(t, sid, ctxN(1), 1)
			w.markedAndRetired(t, "fanout-a", sid, c)
			hold := newSeamHold(t)
			cfg, step := w.retiringConfig("fanout-b", marksOn())
			if row.listing {
				cfg.MarksHooks.BeforeMarkcopyListing = hold.wait
			} else {
				cfg.MarksHooks.BeforeReconcileSession = func(s string) {
					if s == sid {
						hold.wait()
					}
				}
			}
			b := w.activate(t, 0, cfg, 0)
			hold.await(t, "the reconcile to be held")
			awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
			if _, unsettled := b.MarkPending(sid).(marks.ReconcileUnsettled); !unsettled {
				t.Fatalf("with the reconcile held MarkPending answers %T, want ReconcileUnsettled", b.MarkPending(sid))
			}
			step.RequireNotDone(t, "while the reconcile is held", sid, 2*time.Second)
			w.requireStanding(t, "while the reconcile is held", sid, 1)
			hold.Release()
			step.AwaitDone(t, "once the reconcile settled the session", sid)
			w.requireEndedM(t, "once the reconcile settled the session", sid, 1, 1)
		})
	}

	t.Run("a restart while the old process's create is held", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_moveback_restart", 0)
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

		listing, session := newSeamHold(t), newSeamHold(t)
		cfg, step := w.retiringConfig("fanout-a", marksOn())
		cfg.MarksHooks.BeforeMarkcopyListing = listing.wait
		cfg.MarksHooks.BeforeReconcileSession = func(s string) {
			if s == sid {
				session.wait()
			}
		}
		b := w.activate(t, 0, cfg, 0)
		listing.await(t, "the restart's markcopy.* listing to be held")
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
		step.RequireNotDone(t, "before the listing returns", sid, 1500*time.Millisecond)
		listing.Release()
		session.await(t, "the restart's reconcile to hold the listed session")
		step.RequireNotDone(t, "after the listing, before the session is settled", sid, 1500*time.Millisecond)
		session.Release()
		awaitWrittenBack(t, b.Partition, sid, 1)
		step.AwaitDone(t, "once the reconcile wrote the old create back", sid)
		w.requireEndedM(t, "once the reconcile wrote the old create back", sid, 1, 1)
		ended, revision, _ := w.record(t, sid)
		if ended.Version != 1 {
			t.Errorf("the hook's record is %+v, want the written-back create ended (m), created at version 1", ended)
		}
		create.Release()
		time.Sleep(time.Second)
		if rec, now, ok := w.record(t, sid); !ok || now != revision || rec.Ended == nil {
			t.Errorf("after the old process's create was released the record is %+v at %d (found %t), want the hook's ended record at %d: the create refused", rec, now, ok, revision)
		}
	})
}

// Retire's end (m) refused for room, then a takeover, then room freed: the record ends by case (m),
// written forward from its ended copy and answered by the new owner's hook, never by (c), since
// the requested retirement of its context is no own retirement of the session.
func TestAnOwnersRetirementNeverEndsAMarkByCAfterATakeover(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_moveback_takeover_c", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	a, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	filler := w.fillMarks(t)
	w.retireRequested(t, step, sid, c)
	awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
	w.requireStandsFor(t, "once its requested retirement landed", sid, 2*time.Second)
	if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.Ended != nil {
		t.Fatalf("once its requested retirement landed the copy is %+v (found %t), want the standing mark's copy", got, ok)
	}
	step.RequireNotDone(t, "while envoy_session_marks is full", sid, 2*time.Second)
	if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.Ended == nil || got.Record.Ended.Case != native.MarkEndCaseM {
		t.Fatalf("with retire's end refused for room the copy is %+v (found %t), want it ended (m)", got, ok)
	}
	w.stopPastMarks(t, a)

	_, next := w.startRetiring(t, "fanout-b", marksOn())
	w.freeMarks(t, filler)
	next.AwaitDone(t, "on the new owner once room returns", sid)
	w.requireEndedM(t, "on the new owner once room returns", sid, 1, 1)
	if answer, ok := w.endCAnswer(t, sid); ok {
		t.Errorf("the owner's lane holds the end (c) answer %+v, want none", answer)
	}
}

// retireUntilHeld takes retire steps of sid until its hook's record put reaches hold.
func retireUntilHeld(t *testing.T, step *fanouttest.RetireStep, sid string, hold *fanouttest.Hold) {
	t.Helper()
	testwait.Until(t, "the hook's record put of "+sid+" to be held", func() (bool, bool) {
		if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
			t.Fatalf("retire of %s before its hook's put landed answered %t, %v, want not done", sid, done, err)
		}
		select {
		case <-hold.Held():
			return true, true
		case <-time.After(100 * time.Millisecond):
			return false, false
		}
	})
}

// requireEndedAt fails the test unless sid's record is ended (m) at n, written at version, at the
// revision want; where want is 0, at any revision. It answers the record's revision.
func (w *marksWorld) requireEndedAt(t *testing.T, what, sid string, n, version, want uint64) uint64 {
	t.Helper()
	rec, revision, ok := w.record(t, sid)
	if !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.Ended.N != n || rec.Version != version || want != 0 && revision != want {
		t.Errorf("%s: the record of %s is %+v at %d (found %t), want it ended (m) at N %d, version %d", what, sid, rec, revision, ok, n, version)
	}
	return revision
}

// requireUnchanged fails the test unless sid's record still stands at revision, a deposed put
// refused.
func (w *marksWorld) requireUnchanged(t *testing.T, what, sid string, revision uint64) {
	t.Helper()
	if rec, now, ok := w.record(t, sid); !ok || now != revision || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM {
		t.Errorf("%s: the record of %s is %+v at %d (found %t), want the hook's ended (m) record at %d", what, sid, rec, now, ok, revision)
	}
}

// tombstoneOf is a tombstone of the rig's owner's binding 1 that an end (a) of N 1 left.
func tombstoneOf() native.MarkTombstone {
	return native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1,
		DeletedAt: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), Version: 2, Term: earlierTerm,
	}
}

// A start's reconcile writes back each copy an earlier term wrote newer than its record, the
// view pending on its mark, and once the heads view holds the retirement retire's hook decides
// each at once, its deposed write released as the hook is called: the hook writes the record
// ended (m), copy first, by compare-and-set at the revision the reconcile read, 0 where absent,
// ends the pending view, stores the answer and reports done; where the hook's write lands first
// the deposed write is refused, and where the deposed create lands first the hook's write is
// refused and the hook writes the record that create stored ended (m) at the revision its leader
// read shows. A takeover's written-back create, its deposed owner's create held, is decided the
// same, in both orders; a hook whose put is answered Unknown reports done only once the resend
// settles, other sessions' copies stored meanwhile; and a view set again from pending after a
// restart, a raise and a create over an older tombstone after a second, is decided the same.
func TestRetireDecidesAWriteBacksPendingViewAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("a start's written-back views", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		first, late, raised := w.sessionIn(t, "ses_wb_first", 0), w.sessionIn(t, "ses_wb_late", 0), w.sessionIn(t, "ses_wb_raised", 0)
		tomb, unknown, other := w.sessionIn(t, "ses_wb_tomb", 0), w.sessionIn(t, "ses_wb_unknown", 0), w.sessionIn(t, "ses_wb_other", 0)
		cs := map[string]*fanouttest.HeadContext{}
		for _, sid := range []string{first, late, raised, tomb, unknown, other} {
			cs[sid] = w.owned(t, sid, ctxN(1), 1)
		}
		create := standingRecord(w.notifications, 1, 1)
		create.Term = earlierTerm
		for _, sid := range []string{first, late, unknown} {
			w.putCopy(t, sid, native.MarkCopy{Record: &create})
		}
		held := standingRecord(w.notifications, 1, 1)
		heldAt := w.putMarkRecord(t, raised, held)
		raise := standingRecord(w.notifications, 2, 2)
		raise.Version, raise.Term = 2, earlierTerm
		w.putCopy(t, raised, native.MarkCopy{Record: &raise})
		prior := tombstoneOf()
		over := standingRecord(w.notifications, 2, 3)
		over.Version, over.Term = 3, earlierTerm
		w.putCopy(t, tomb, native.MarkCopy{Record: &over, Prior: &prior})

		hooks := fanouttest.NewMarkHooks()
		cfg := marksOn()
		cfg.StoreHooks = hooks.Hooks()
		b, step := w.startRetiring(t, "fanout-b", cfg)
		for sid, n := range map[string]uint64{first: 1, late: 1, unknown: 1, raised: 2, tomb: 2} {
			awaitWrittenBack(t, b.Partition, sid, n)
			w.retireRequested(t, step, sid, cs[sid])
			awaitHeadsView(t, step, cs[sid], listenerwire.FanoutContextStatusRetired)
		}

		hold := hooks.HoldRecordWrite(first)
		retireUntilHeld(t, step, first, hold)
		hold.Release()
		step.AwaitDone(t, "the hook's create first", first)
		w.requireEndedM(t, "the hook's create first", first, 1, 1)
		ended := w.requireEndedAt(t, "the hook's create first", first, 1, 1, 0)
		_, err := w.deposedPut(t, first, create, 0)
		requireRefused(t, "the deposed create after the hook's", err)
		w.requireUnchanged(t, "the deposed create after the hook's", first, ended)

		hold = hooks.HoldRecordWrite(late)
		retireUntilHeld(t, step, late, hold)
		landed, err := w.deposedPut(t, late, create, 0)
		if err != nil {
			t.Fatalf("the deposed create while the hook's put is held: %v", err)
		}
		hold.Release()
		step.AwaitDone(t, "the deposed create first", late)
		w.requireEndedM(t, "the deposed create first", late, 1, 1)
		if got := w.requireEndedAt(t, "the deposed create first", late, 1, create.Version+1, 0); got <= landed {
			t.Errorf("the deposed create first: the record of %s is at %d, want the hook's write past the deposed create's %d", late, got, landed)
		}

		step.AwaitDone(t, "a written-back raise", raised)
		w.requireEndedM(t, "a written-back raise", raised, 1, 1)
		ended = w.requireEndedAt(t, "a written-back raise", raised, 1, held.Version+1, 0)
		_, err = w.deposedPut(t, raised, raise, heldAt)
		requireRefused(t, "the deposed raise after the hook's write", err)
		w.requireUnchanged(t, "the deposed raise after the hook's write", raised, ended)

		step.AwaitDone(t, "a create over an older tombstone", tomb)
		w.requireEndedM(t, "a create over an older tombstone", tomb, 1, 2)
		ended = w.requireEndedAt(t, "a create over an older tombstone", tomb, 2, prior.Version+1, 0)
		_, err = w.deposedPut(t, tomb, over, 0)
		requireRefused(t, "the deposed create over the tombstone after the hook's write", err)
		w.requireUnchanged(t, "the deposed create over the tombstone after the hook's write", tomb, ended)

		hooks.DropRecordAnswers(unknown, 3)
		if done, err := step.Retire(testwait.Context(t), unknown); err != nil || done {
			t.Fatalf("retire whose hook's put is answered Unknown answered %t, %v, want not done", done, err)
		}
		w.directMail(t, other)
		w.awaitMailboxCopies(t, cs[other], 1)
		step.RequireNotDone(t, "while the hook's put is unsettled", unknown, 2*time.Second)
		step.AwaitDone(t, "once the resend settles", unknown)
		w.requireEndedM(t, "once the resend settles", unknown, 1, 1)
		w.requireEndedAt(t, "once the resend settles", unknown, 1, 1, 0)
	})
}

func TestRetireDecidesAWriteBacksPendingViewAtOnceAtATakeover(t *testing.T) {
	t.Parallel()
	t.Run("a takeover's written-back create", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		first, late := w.sessionIn(t, "ses_wb_takeover_first", 0), w.sessionIn(t, "ses_wb_takeover_late", 0)
		cs := map[string]*fanouttest.HeadContext{first: w.owned(t, first, ctxN(1), 1), late: w.owned(t, late, ctxN(1), 1)}
		deposed := fanouttest.NewMarkHooks()
		old := marksOn()
		old.StoreHooks = deposed.Hooks()
		a := w.activate(t, 0, w.marksConfig("fanout-a", old), 0)
		awaitGate(t, a.Partition)
		creates := map[string]*fanouttest.Hold{}
		var last uint64
		for _, sid := range []string{first, late} {
			creates[sid] = deposed.HoldRecordWrite(sid)
			_, p := w.mark(t, sid, 1, 1)
			testwait.Receive(t, "the deposed owner's create of "+sid+" to be held", creates[sid].Held())
			last = max(p, w.retireByRequest(t, cs[sid]))
		}
		w.awaitCheckpoint(t, 0, last)
		a.conn.Close()

		hooks := fanouttest.NewMarkHooks()
		cfg := marksOn()
		cfg.StoreHooks = hooks.Hooks()
		b, step := w.startRetiring(t, "fanout-b", cfg)
		for _, sid := range []string{first, late} {
			awaitWrittenBack(t, b.Partition, sid, 1)
			awaitHeadsView(t, step, cs[sid], listenerwire.FanoutContextStatusRetired)
		}

		hold := hooks.HoldRecordWrite(first)
		retireUntilHeld(t, step, first, hold)
		hold.Release()
		step.AwaitDone(t, "the hook's write first", first)
		w.requireEndedM(t, "the hook's write first", first, 1, 1)
		ended := w.requireEndedAt(t, "the hook's write first", first, 1, 1, 0)
		creates[first].Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed create released after the hook's write", first, ended)

		hold = hooks.HoldRecordWrite(late)
		retireUntilHeld(t, step, late, hold)
		creates[late].Release()
		landed := testwait.Until(t, "the deposed create to land while the hook's put is held", func() (uint64, bool) {
			_, revision, ok := w.record(t, late)
			return revision, ok
		})
		hold.Release()
		step.AwaitDone(t, "the deposed create first", late)
		w.requireEndedM(t, "the deposed create first", late, 1, 1)
		if got := w.requireEndedAt(t, "the deposed create first", late, 1, 2, 0); got <= landed {
			t.Errorf("the deposed create first: the record of %s is at %d, want the hook's write past the deposed create's %d", late, got, landed)
		}
	})
}

func TestRetireDecidesAWriteBacksPendingViewAtOnceSetAgainFromPending(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		restarts int
	}{
		{"set again from pending after a restart", 1},
		{"set again from pending after a second restart", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, shortLiveness)
			created, raised, tomb := w.sessionIn(t, "ses_wb_again_create", 0), w.sessionIn(t, "ses_wb_again_raised", 0), w.sessionIn(t, "ses_wb_again_tomb", 0)
			cs := map[string]*fanouttest.HeadContext{}
			for _, sid := range []string{created, raised, tomb} {
				cs[sid] = w.owned(t, sid, ctxN(1), 1)
			}
			create := standingRecord(w.notifications, 1, 1)
			create.Term = earlierTerm
			w.putCopy(t, created, native.MarkCopy{Record: &create})
			held := standingRecord(w.notifications, 1, 1)
			heldAt := w.putMarkRecord(t, raised, held)
			raise := standingRecord(w.notifications, 2, 2)
			raise.Version, raise.Term = 2, earlierTerm
			w.putCopy(t, raised, native.MarkCopy{Record: &raise})
			prior := tombstoneOf()
			over := standingRecord(w.notifications, 2, 3)
			over.Version, over.Term = 3, earlierTerm
			w.putCopy(t, tomb, native.MarkCopy{Record: &over, Prior: &prior})
			// Each activation is a restart of the same replica, fanout-a, so none is a takeover.
			for range row.restarts {
				a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
				for sid, n := range map[string]uint64{created: 1, raised: 2, tomb: 2} {
					awaitWrittenBack(t, a.Partition, sid, n)
				}
				a.stop()
			}
			b, step := w.startRetiring(t, "fanout-a", marksOn())
			for sid, n := range map[string]uint64{created: 1, raised: 2, tomb: 2} {
				awaitWrittenBack(t, b.Partition, sid, n)
				w.retireRequested(t, step, sid, cs[sid])
			}

			step.AwaitDone(t, "a create set again from pending", created)
			w.requireEndedM(t, "a create set again from pending", created, 1, 1)
			ended := w.requireEndedAt(t, "a create set again from pending", created, 1, 1, 0)
			_, err := w.deposedPut(t, created, create, 0)
			requireRefused(t, "the deposed create after the hook's write", err)
			w.requireUnchanged(t, "the deposed create after the hook's write", created, ended)

			step.AwaitDone(t, "a raise set again from pending", raised)
			w.requireEndedM(t, "a raise set again from pending", raised, 1, 1)
			ended = w.requireEndedAt(t, "a raise set again from pending", raised, 1, held.Version+1, 0)
			_, err = w.deposedPut(t, raised, raise, heldAt)
			requireRefused(t, "the deposed raise after the hook's write", err)
			w.requireUnchanged(t, "the deposed raise after the hook's write", raised, ended)

			step.AwaitDone(t, "a create over an older tombstone set again from pending", tomb)
			w.requireEndedM(t, "a create over an older tombstone set again from pending", tomb, 1, 2)
			ended = w.requireEndedAt(t, "a create over an older tombstone set again from pending", tomb, 2, prior.Version+1, 0)
			_, err = w.deposedPut(t, tomb, over, 0)
			requireRefused(t, "the deposed create over the tombstone after the hook's write", err)
			w.requireUnchanged(t, "the deposed create over the tombstone after the hook's write", tomb, ended)
		})
	}
}

// requireNotOwner fails the test unless fan-out answers sid's mark of publication id id refused:
// not_owner.
func (w *marksWorld) requireNotOwner(t *testing.T, what, sid, id string) {
	t.Helper()
	if answer := w.awaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Errorf("%s: the owner's retry is answered %+v, want refused: not_owner", what, answer)
	}
}

// A takeover during a move back fences the deposed owner's write: retire's requested retirements
// landed, the deposed owner's create held, the takeover writes the create back, and before the
// hook is called the owner's retry, which finds no live head, writes the record ended (m) at
// revision 0, answers not_owner, and the released deposed create is refused; a standing record with
// no live head is ended (m) first, then the retry answered not_owner; and a deposed retake of a kept
// ended record is fenced the same, the record ended (m) at the revision the reconcile read. In each
// row retire's hook, called last, stores the end's answer under the same id and is done. With part
// (2) bound as the service binds it, the deposed owner's checkpoint stays below the mark's source,
// so the new owner's replay at P decides the mark the same, after its reconcile settled the
// session and with no retire step, each answered not_owner: a deposed create, a standing record
// whose answers the deposed owner never read, ended (m) first, and a deposed retake of a kept ended
// record, ended (m) at the revision read, each deposed put released after the replay passed the
// source refused.
func TestATakeoverDuringAMoveBackFencesTheDeposedWrite(t *testing.T) {
	t.Parallel()
	t.Run("a deposed create", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_create", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		deposed := fanouttest.NewMarkHooks()
		old := marksOn()
		old.StoreHooks = deposed.Hooks()
		a := w.activate(t, 0, w.marksConfig("fanout-a", old), 0)
		awaitGate(t, a.Partition)
		create := deposed.HoldRecordWrite(sid)
		_, p := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the deposed owner's create to be held", create.Held())
		w.awaitCheckpoint(t, 0, max(p, w.retireByRequest(t, c)))
		a.conn.Close()

		b, step := w.startRetiring(t, "fanout-b", marksOn())
		awaitWrittenBack(t, b.Partition, sid, 1)
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
		retry, _ := w.mark(t, sid, 1, 1)
		w.requireNotOwner(t, "a written-back create with no live head", sid, retry)
		ended := w.requireEndedAt(t, "a written-back create with no live head", sid, 1, 1, 0)
		w.requireEndedM(t, "before the hook after the retry", sid, 1, 1)
		create.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed create released after the retry", sid, ended)
		step.AwaitDone(t, "after the retry", sid)
		w.requireEndedM(t, "after the retry", sid, 1, 1)
	})

	t.Run("a standing record", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_standing", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		w.markedAndRetired(t, "fanout-a", sid, c)
		_, standingAt, _ := w.record(t, sid)
		_, step := w.startRetiring(t, "fanout-b", marksOn())
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
		retry, _ := w.mark(t, sid, 1, 1)
		w.requireNotOwner(t, "a standing record with no live head", sid, retry)
		if got := w.requireEndedAt(t, "a standing record with no live head", sid, 1, 2, 0); got <= standingAt {
			t.Errorf("a standing record with no live head: the record is at %d, want ended past the standing record's %d", got, standingAt)
		}
		w.requireEndedM(t, "before the hook after the retry", sid, 1, 1)
		step.AwaitDone(t, "after the retry", sid)
		w.requireEndedM(t, "after the retry", sid, 1, 1)
	})
}

func TestATakeoverDuringAMoveBackFencesTheDeposedWriteOfARetakeOfAKeptEndedRecord(t *testing.T) {
	t.Parallel()
	t.Run("a deposed retake of a kept ended record", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_retake", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		deposed := fanouttest.NewMarkHooks()
		old := marksOn()
		old.StoreHooks = deposed.Hooks()
		a := w.activate(t, 0, w.marksConfig("fanout-a", old), 0)
		awaitGate(t, a.Partition)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the first mark is answered %+v, want applied", answer)
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		kept := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		_, keptAt, _ := w.record(t, sid)
		retake := deposed.HoldRecordWrite(sid)
		_, p := w.mark(t, sid, 1, 2)
		testwait.Receive(t, "the deposed owner's retake to be held", retake.Held())
		w.awaitCheckpoint(t, 0, max(p, w.retireByRequest(t, c)))
		a.conn.Close()

		b, step := w.startRetiring(t, "fanout-b", marksOn())
		if wb := awaitWrittenBack(t, b.Partition, sid, 2); wb.Revision != keptAt {
			t.Fatalf("the retake's written-back view names revision %d, want the kept record's %d", wb.Revision, keptAt)
		}
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
		retry, _ := w.mark(t, sid, 1, 2)
		w.requireNotOwner(t, "a written-back retake with no live head", sid, retry)
		ended := w.requireEndedAt(t, "a written-back retake with no live head", sid, 2, kept.Version+1, 0)
		w.requireEndedM(t, "before the hook after the retry", sid, 1, 2)
		retake.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed retake released after the retry", sid, ended)
		step.AwaitDone(t, "after the retry", sid)
		w.requireEndedM(t, "after the retry", sid, 1, 2)
	})
}

func TestATakeoverDuringAMoveBackFencesTheDeposedWriteAtAReplayBeforeTheReconcileReachesTheSession(t *testing.T) {
	t.Parallel()
	t.Run("a replay below the mark's source before the reconcile reaches the session", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_replay", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		create, id, _ := w.deposedCreate(t, sid)
		retired := w.retireByRequest(t, c)
		b, reconcile := w.handStepped(t, sid)
		copyMailboxThrough(t, b, retired)
		w.requireNotOwner(t, "the replay of the mark before the reconcile reached the session", sid, id)
		if rec, _, ok := w.record(t, sid); ok {
			t.Fatalf("after the replay's not_owner the record is %+v, want none", rec)
		}
		reconcile.Release()
		awaitWrittenBackByHand(t, b, sid)
		retireByHand(t, b, sid)
		w.requireEndedM(t, "the hook over the written-back create", sid, 1, 1)
		ended := w.requireEndedAt(t, "the hook over the written-back create", sid, 1, 1, 0)
		create.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed create released after the hook answered done", sid, ended)
	})

	t.Run("a replay ended under the owner's stored end before the reconcile reaches the session", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_replay_ended", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		create, id, p := w.deposedCreate(t, sid)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		b, reconcile := w.handStepped(t, sid)
		copyMailboxThrough(t, b, p)
		if answer := w.awaitAnswer(t, sid, id); answer.Ended == nil || answer.Ended.Case != native.MarkEndCaseA || answer.Ended.N != 1 {
			t.Errorf("the replay of the mark before the reconcile reached the session is answered %+v, want ended (a) at N 1", answer)
		}
		if rec, _, ok := w.record(t, sid); ok {
			t.Fatalf("after the replay's answer the record is %+v, want none", rec)
		}
		copyMailboxThrough(t, b, w.retireByRequest(t, c))
		reconcile.Release()
		rec := turnUntil(t, b, "the owner's stored end (a) to end the written-back create", func() (native.MarkRecord, bool) {
			rec, _, ok := w.record(t, sid)
			return rec, ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseA && rec.Ended.N == 1
		})
		_, endedAt, _ := w.record(t, sid)
		if rec.Version != 1 {
			t.Errorf("the stored end (a) wrote %+v, want the written-back create ended (a), created at version 1", rec)
		}
		retireByHand(t, b, sid)
		if answers := w.endMAnswers(t, sid); len(answers) != 0 {
			t.Errorf("retire over the record the end (a) left stored the end (m) answers %+v, want none", answers)
		}
		create.Release()
		time.Sleep(time.Second)
		if got, now, ok := w.record(t, sid); !ok || now != endedAt || got.Ended == nil || got.Ended.Case != native.MarkEndCaseA {
			t.Errorf("the deposed create released after the hook answered done: the record is %+v at %d (found %t), want the ended (a) record at %d", got, now, ok, endedAt)
		}
	})
}

func TestATakeoverDuringAMoveBackFencesTheDeposedWriteThatLandsAfterTheReplay(t *testing.T) {
	t.Parallel()
	t.Run("a deposed create landing only after the replay passed the mark's source", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_after_replay", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		create, _, p := w.deposedCreate(t, sid)
		w.retireByRequest(t, c)
		_, step := w.startRetiring(t, "fanout-b", marksOn())
		w.awaitCheckpoint(t, 0, p)
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
		retry, _ := w.mark(t, sid, 1, 1)
		w.requireNotOwner(t, "the owner's retry once the replay passed the mark's source", sid, retry)
		ended := w.requireEndedAt(t, "the owner's retry once the replay passed the mark's source", sid, 1, 1, 0)
		create.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed create released after the replay passed its source", sid, ended)
		step.AwaitDone(t, "after the retry", sid)
		w.requireEndedM(t, "after the retry", sid, 1, 1)
	})
}

func TestATakeoverDuringAMoveBackFencesTheDeposedWriteAtAReplayAtPWithPartTwoBound(t *testing.T) {
	t.Parallel()
	t.Run("the replay at P decides a deposed create, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_bound_create", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		a, deposed := w.boundOwner(t, "fanout-a")
		w.awaitRegistered(t, c)
		create := deposed.HoldRecordWrite(sid)
		t.Cleanup(create.Release)
		id, p := w.mark(t, sid, 1, 1)
		testwait.Receive(t, "the deposed owner's create to be held", create.Held())
		w.deposedBelow(t, a, c, p)
		w.startHoldingReplay(t, "fanout-b", sid)()
		w.requireNotOwner(t, "the replay at P of a written-back create with no live head", sid, id)
		ended := w.requireEndedAt(t, "the replay at P of a written-back create with no live head", sid, 1, 1, 0)
		w.awaitCheckpoint(t, 0, p)
		create.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed create released after the replay passed its source", sid, ended)
	})

	t.Run("the replay at P decides a standing record, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_bound_standing", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		a, deposed := w.boundOwner(t, "fanout-a")
		w.awaitRegistered(t, c)
		deposed.DropRecordAnswers(sid, 1<<20)
		id, p := w.mark(t, sid, 1, 1)
		w.awaitRecord(t, sid, 1)
		_, standingAt, _ := w.record(t, sid)
		w.deposedBelow(t, a, c, p)
		w.startHoldingReplay(t, "fanout-b", sid)()
		w.requireNotOwner(t, "the replay at P of a standing record with no live head", sid, id)
		if got := w.requireEndedAt(t, "the replay at P of a standing record with no live head", sid, 1, 2, 0); got <= standingAt {
			t.Errorf("the replay at P of a standing record with no live head: the record is at %d, want ended past the standing record's %d", got, standingAt)
		}
	})
}

func TestATakeoverDuringAMoveBackFencesTheDeposedWriteOfARetakeAtAReplayAtPWithPartTwoBound(t *testing.T) {
	t.Parallel()
	t.Run("the replay at P decides a deposed retake of a kept ended record, part (2) bound as the service binds it", func(t *testing.T) {
		w := startMarksWorld(t, shortLiveness)
		sid := w.sessionIn(t, "ses_fence_bound_retake", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		a, deposed := w.boundOwner(t, "fanout-a")
		w.awaitRegistered(t, c)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the first mark is answered %+v, want applied", answer)
		}
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		kept := w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
		retake := deposed.HoldRecordWrite(sid)
		t.Cleanup(retake.Release)
		id, p := w.mark(t, sid, 1, 2)
		testwait.Receive(t, "the deposed owner's retake to be held", retake.Held())
		w.deposedBelow(t, a, c, p)
		w.startHoldingReplay(t, "fanout-b", sid)()
		testwait.Until(t, "the replay at P to end the written-back retake", func() (native.MarkRecord, bool) {
			rec, _, ok := w.record(t, sid)
			return rec, ok && rec.N == 2 && rec.Ended != nil
		})
		ended := w.requireEndedAt(t, "the replay at P of a written-back retake with no live head", sid, 2, kept.Version+1, 0)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if answer, _, ok := w.answerTo(t, sid, id); ok {
				if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
					t.Errorf("the replay at P of a written-back retake with no live head is answered %+v, want refused: not_owner", answer)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("5 s after the replay at P ended the written-back retake (m), its mark %s has no answer, want refused: not_owner", id)
			}
		}
		w.awaitCheckpoint(t, 0, p)
		retake.Release()
		time.Sleep(time.Second)
		w.requireUnchanged(t, "the deposed retake released after the replay passed its source", sid, ended)
	})
}

// deposedCreate starts owner fanout-a with part (2)'s pending seam and holds its create of sid's
// mark at N 1 of binding 1, which keeps its checkpoint below the mark's source P; then it closes the
// owner's storage connection, so the owner stops and is deposed while its pinned connection stays
// open and the held create can still land. It answers the hold, the mark's publication id and P.
func (w *marksWorld) deposedCreate(t *testing.T, sid string) (*fanouttest.Hold, string, uint64) {
	t.Helper()
	hooks := fanouttest.NewMarkHooks()
	seam := &ownerSeam{}
	cfg := marksOn()
	cfg.StoreHooks, cfg.Pending = hooks.Hooks(), seam
	a := w.activate(t, 0, w.marksConfig("fanout-a", cfg), 0)
	seam.owner.Store(a.Partition)
	awaitGate(t, a.Partition)
	create := hooks.HoldRecordWrite(sid)
	id, p := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the deposed owner's create to be held", create.Held())
	if got := w.checkpoint(t, 0); got >= p {
		t.Fatalf("with its create pending the deposed owner's checkpoint is at %d, want below the mark's source %d", got, p)
	}
	a.conn.Close()
	return create, id, p
}

// handStepped activates partition 0 as fanout-b, stepped by the test, with its retire-end hook
// routed to it and its reconcile held before it reads sid, once the reconcile reached that hold.
func (w *marksWorld) handStepped(t *testing.T, sid string) (*scan.Partition, *seamHold) {
	t.Helper()
	reconcile := newSeamHold(t)
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.MarksHooks.BeforeReconcileSession = func(s string) {
		if s == sid {
			reconcile.wait()
		}
	}
	var owner *scan.Partition
	cfg.RetireEnd = func(ctx context.Context, s string) (bool, error) { return owner.RetireEnd(ctx, s) }
	p, _, _ := w.recoveringOwner(t, cfg)
	owner = p
	reconcile.await(t, "the reconcile to hold the session before its read")
	return p, reconcile
}

// awaitWrittenBackByHand takes p's turns until sid's view stands pending on a write-back.
func awaitWrittenBackByHand(t *testing.T, p *scan.Partition, sid string) {
	t.Helper()
	turnUntil(t, p, "the reconcile to write the deposed create back", func() (marks.Pending, bool) {
		got := p.MarkPending(sid)
		_, ok := got.(marks.PendingWrittenBack)
		return got, ok
	})
}

// retireByHand takes p's turns and retire steps of sid, on the test's goroutine, until one answers
// done.
func retireByHand(t *testing.T, p *scan.Partition, sid string) {
	t.Helper()
	turnUntil(t, p, "retire of "+sid+" to answer done", func() (bool, bool) {
		ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
		defer cancel()
		done, err := p.Retire(ctx, sid)
		if err != nil {
			t.Fatalf("the retire step of %s: %v", sid, err)
		}
		return done, done
	})
}
