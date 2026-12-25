//go:build natslive

package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// absenceSlack is how far from its due time a check of the absence bound lets a retirement request
// be stored: the partition's tick that finds the bound passed, and the stream time it counts in.
const absenceSlack = 10 * time.Second

// keepPresent stores sid's presence now and again each heartbeat, as a running session's library
// renews it, until the returned stop, which the case calls before it ends.
func keepPresent(t *testing.T, r *Rig, sid string) (stop func()) {
	t.Helper()
	p := native.Presence{SessionID: sid, ClientInstanceID: "instance-a", Plugin: "envoy-test", PluginVersion: "1.0.0", Host: "host-a", Dir: "/work", Title: "a test session"}
	key, err := p.Key()
	if err != nil {
		t.Fatalf("the presence key of %s: %v", sid, err)
	}
	raw, err := native.EncodePresence(p)
	if err != nil {
		t.Fatalf("encode a presence of %s: %v", sid, err)
	}
	kv, err := r.Ops.JetStream("KV_"+native.PresenceBucket).KeyValue(testnats.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PresenceBucket, err)
	}
	put := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := kv.Put(ctx, key, raw)
		return err
	}
	if err := put(); err != nil {
		t.Fatalf("store a presence of %s: %v", sid, err)
	}
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		beat := time.NewTicker(r.Settings.Heartbeat)
		defer beat.Stop()
		for {
			select {
			case <-done:
				return
			case <-beat.C:
				if err := put(); err != nil {
					t.Errorf("renew the presence of %s: %v", sid, err)
				}
			}
		}
	}()
	var once sync.Once
	stop = func() { once.Do(func() { close(done); <-exited }) }
	t.Cleanup(stop)
	return stop
}

// headRevision is c's head key's revision in envoy_context_records, read as its operator.
func headRevision(t *testing.T, r *Rig, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	kv, err := r.Ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read the head of %s/%s: %v", c.SID, c.Ctx, err)
	}
	return entry.Revision()
}

// lossMarked commits a loss mark over c's head, as catch-up marks a context whose state it lost,
// and waits until fan-out holds the context unknown.
func lossMarked(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	head := c.Head()
	head.Lost = listenerwire.CatchupLostKept
	c.Write(head)
	awaitStatus(t, r, "the loss mark", c, listenerwire.FanoutContextStatusUnknown)
}

// awaitStatus waits until fan-out's value of c reads status.
func awaitStatus(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext, status listenerwire.FanoutContextStatus) {
	t.Helper()
	testwait.Until(t, what+": fan-out's value of "+c.SID+"/"+c.Ctx+" to read "+string(status), func() (listenerwire.FanoutContextState, bool) {
		v, ok := r.ContextValue(t, c)
		return v, ok && v.Status == status
	})
}

// requireNoRetirement fails the test where fan-out has requested the retirement of any of sid's
// contexts ctxs.
func requireNoRetirement(t *testing.T, r *Rig, what, sid string, ctxs ...string) {
	t.Helper()
	got := retirementsOf(t, r, sid)
	for _, ctx := range ctxs {
		if len(got[ctx]) > 0 {
			t.Errorf("%s: fan-out requested the retirement of %s/%s at the revisions %v, want none", what, sid, ctx, got[ctx])
		}
	}
}

// requireStands fails the test unless sid's record stands at N n.
func requireStands(t *testing.T, r *Rig, what, sid string, n uint64) {
	t.Helper()
	if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil || rec.N != n {
		t.Errorf("%s: %s's record reads %+v (present %t), want its mark standing at N %d", what, sid, rec, ok, n)
	}
}

// answerRetirement waits up to endWithin for fan-out's retirement request of c and commits it as
// catch-up does: retired, with the request's term and revision as its retirement member; then waits
// until fan-out holds c retired.
func answerRetirement(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext) {
	t.Helper()
	subject := native.RetirementRequestSubject(uint64(native.FanoutPartition(c.SID, r.partitions)))
	var req *listenerwire.CatchupOwnerRetirementRequest
	for until := time.Now().Add(endWithin); req == nil; time.Sleep(250 * time.Millisecond) {
		for _, msg := range r.Messages(t, bus.Stream, subject) {
			got, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
			if err != nil {
				t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
			}
			if got.SessionID == c.SID && got.ContextID == c.Ctx {
				req = &got
				break
			}
		}
		if req == nil && time.Now().After(until) {
			t.Fatalf("%s: fan-out requested no retirement of %s/%s within %s", what, c.SID, c.Ctx, endWithin)
		}
	}
	head := c.Head()
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: req.Term, Revision: req.Revision}
	head.Change = listenerwire.CatchupHeadChange{ID: freshID(t), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	c.Write(head)
	awaitStatus(t, r, what, c, listenerwire.FanoutContextStatusRetired)
}

// retiredLost commits the retirement of c, a loss-mark context, keeping Lost and with its status
// before unknown: by the session's own retirement, with no retirement member, or, with requested,
// as an owner's retirement request has catch-up commit it, naming a term and the head key's
// revision it read. It returns the sequence its sourced head landed at.
func retiredLost(t *testing.T, r *Rig, c *fanouttest.HeadContext, requested bool) uint64 {
	t.Helper()
	head := c.Head()
	head.StatusBefore = listenerwire.CatchupStatusUnknown
	head.Status = listenerwire.CatchupStatusRetired
	if requested {
		head.Retirement = &listenerwire.CatchupHeadRetirement{Term: 1, Revision: headRevision(t, r, c)}
	}
	head.Change = listenerwire.CatchupHeadChange{ID: freshID(t), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	return c.Write(head)
}

// freshID is 128 fresh random bits as 32 lowercase hexadecimal characters, the form of a change id.
func freshID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw an id: %v", err)
	}
	return hex.EncodeToString(b[:])
}

// firstRetirement is the stored time of fan-out's first retirement request of c, false for none.
func firstRetirement(t *testing.T, r *Rig, c *fanouttest.HeadContext) (time.Time, bool) {
	t.Helper()
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(uint64(native.FanoutPartition(c.SID, r.partitions)))) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if req.SessionID == c.SID && req.ContextID == c.Ctx {
			return msg.Time, true
		}
	}
	return time.Time{}, false
}

// requireRetiredAtBound fails the test unless fan-out's first retirement request of c is stored
// once the absence bound has passed since from, and not before, reading until absenceSlack past
// that bound.
func requireRetiredAtBound(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext, from time.Time) {
	t.Helper()
	due := from.Add(r.Settings.AbsenceBound)
	for {
		stored, ok := firstRetirement(t, r, c)
		switch {
		case ok && (stored.Before(due.Add(-absenceSlack)) || stored.After(due.Add(absenceSlack))):
			t.Errorf("%s: fan-out requested the retirement of %s/%s at %s, %s after %s; want it once fan-out's absence bound %s has passed since then, within %s",
				what, c.SID, c.Ctx, stored.Format(time.RFC3339Nano), stored.Sub(from), from.Format(time.RFC3339Nano), r.Settings.AbsenceBound, absenceSlack)
			return
		case ok:
			return
		case time.Now().After(due.Add(absenceSlack)):
			t.Errorf("%s: fan-out requested no retirement of %s/%s by %s, fan-out's absence bound %s and %s past %s", what, c.SID, c.Ctx, time.Now().Format(time.RFC3339Nano), r.Settings.AbsenceBound, absenceSlack, from.Format(time.RFC3339Nano))
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// endedAt waits until sid's record reads ended by endCase at n, and answers it.
func endedAt(t *testing.T, r *Rig, what, sid, endCase string, n uint64) native.MarkRecord {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s: %s's record ended (%s) at N %d", what, sid, endCase, n), func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.Ended != nil && rec.Ended.Case == endCase && rec.Ended.N == n
	})
}

// endWithin bounds the wait for an end's answer: fan-out reads an end key or a stored head within
// a pass, and after a start within its reconcile's first pass.
const endWithin = 2 * time.Minute

// endAnswered waits up to endWithin for the rig owner's lane to answer sid's end of endCase at n,
// the end key key echoes ("" for an end (c)).
func endAnswered(t *testing.T, r *Rig, what, sid, key, endCase string, n uint64) LaneEnd {
	t.Helper()
	for until := time.Now().Add(endWithin); ; time.Sleep(250 * time.Millisecond) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
		for _, a := range answers {
			if a.Echo.Key == key && a.Echo.Case == endCase && a.Echo.N == n {
				return a
			}
		}
		if time.Now().After(until) {
			t.Fatalf("%s: within %s the owner's lane holds the end answers %+v of %s, none to its end (%s) at N %d", what, endWithin, answers, sid, endCase, n)
		}
	}
}

// endKey is the owner's end key of sid, or with operator its .op key.
func endKey(t *testing.T, sid string, operator bool) string {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, operator)
	if err != nil {
		t.Fatalf("the end key of %s: %v", sid, err)
	}
	return key
}

// requireEnded fails the test unless a, an end's answer, reports the record ended by endCase at n.
func requireEnded(t *testing.T, what string, a LaneEnd, endCase string, n uint64) {
	t.Helper()
	if a.Ended == nil || a.Ended.Case != endCase || a.Ended.N != n {
		t.Errorf("%s: the end of %s is answered %+v, want ended (%s) at N %d", what, a.Session, a.EndAnswer, endCase, n)
	}
}

// marks-v-mail (5): end marks in each of the four ways: the owner's removal (a); the agent's
// deletion by its owner and by an operator's end (b); the session's own retirement of its contexts
// (c); and a move back (m), case (8). For (a), resume the session, which registers and stays
// present; keep each other session without presence past the presence key's age after its end
// takes effect. For (c), repeat with every selected context carrying a loss mark and then the
// session's own retirement, with no re-registration, once while fan-out runs and once while it is
// stopped before a restart. In separate control sessions, retire those loss-mark contexts through
// an owner's retirement request instead of the session's own retirement, without writing an end of
// their marks. Pass: each end takes effect and its writer learns that it did, the loss-mark
// sessions' marks end with case c without re-registration while fan-out runs and after the
// restart, and the separate sessions retired by an owner's requests stay marked; each end touches
// only its own binding's contexts, and once the mark ends, a context's absence counts from the
// later of the end's application and its last presence.
func TestMarksVMail5(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	ctx := testnats.Context(t)

	const (
		removed        = "ses_end_a"
		ownerDeleted   = "ses_end_b_owner"
		opDeleted      = "ses_end_b_operator"
		ownRetired     = "ses_end_c"
		lostRunning    = "ses_end_c_lost_running"
		lostStopped    = "ses_end_c_lost_stopped"
		askedRunning   = "ses_end_requested_running"
		askedStopped   = "ses_end_requested_stopped"
		markedBinding  = 1
		newerBinding   = 2
		markN          = 1
		operatorEndsAt = 2
	)
	removedCtx := r.Context(removed, 1, markedBinding)
	ownerOwn, ownerNewer := r.Context(ownerDeleted, 1, markedBinding), r.Context(ownerDeleted, 2, newerBinding)
	opOwn, opNewer := r.Context(opDeleted, 1, markedBinding), r.Context(opDeleted, 2, newerBinding)
	ownCtxs := []*fanouttest.HeadContext{r.Context(ownRetired, 1, markedBinding), r.Context(ownRetired, 2, markedBinding)}
	lost := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{lostRunning, lostStopped, askedRunning, askedStopped} {
		lost[sid] = r.Context(sid, 1, markedBinding)
	}
	all := append([]*fanouttest.HeadContext{removedCtx, ownerOwn, ownerNewer, opOwn, opNewer}, ownCtxs...)
	for _, sid := range []string{lostRunning, lostStopped, askedRunning, askedStopped} {
		all = append(all, lost[sid])
	}
	presentAt := map[string]time.Time{}
	for _, c := range all {
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		if _, ok := presentAt[c.SID]; !ok {
			fanouttest.PutPresence(t, r.Ops, c.SID, "instance-a")
			presentAt[c.SID] = time.Now()
		}
	}
	for _, sid := range []string{removed, ownerDeleted, opDeleted, ownRetired, lostRunning, lostStopped, askedRunning, askedStopped} {
		if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, markedBinding, markN))); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
		}
	}

	for _, sid := range []string{lostRunning, lostStopped, askedRunning, askedStopped} {
		lossMarked(t, r, lost[sid])
	}
	retiredLost(t, r, lost[lostRunning], false)
	requireEnded(t, "the own retirement of a loss-mark context while fan-out runs", endAnswered(t, r, "while fan-out runs", lostRunning, "", native.MarkEndCaseC, markN), native.MarkEndCaseC, markN)
	endedAt(t, r, "the own retirement of a loss-mark context while fan-out runs", lostRunning, native.MarkEndCaseC, markN)
	passed := func(what string, seq uint64) {
		t.Helper()
		testwait.Until(t, what+": partition 0's checkpoint to pass the retired head at "+fmt.Sprint(seq), func() (uint64, bool) {
			got := r.Checkpoint(t, 0)
			return got, got >= seq
		})
	}
	passed("an owner's requested retirement while fan-out runs", retiredLost(t, r, lost[askedRunning], true))

	a.Stop(t)
	retiredLost(t, r, lost[lostStopped], false)
	askedSeq := retiredLost(t, r, lost[askedStopped], true)
	b := r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	r.AwaitMarksOn(t, b)
	requireEnded(t, "the own retirement of a loss-mark context while fan-out was stopped", endAnswered(t, r, "after the restart", lostStopped, "", native.MarkEndCaseC, markN), native.MarkEndCaseC, markN)
	endedAt(t, r, "the own retirement of a loss-mark context while fan-out was stopped", lostStopped, native.MarkEndCaseC, markN)
	passed("an owner's requested retirement while fan-out was stopped", askedSeq)

	for _, c := range ownCtxs {
		c.Retire()
	}
	requireEnded(t, "the session's own retirement of its contexts", endAnswered(t, r, "the own retirement", ownRetired, "", native.MarkEndCaseC, markN), native.MarkEndCaseC, markN)
	endedAt(t, r, "the session's own retirement of its contexts", ownRetired, native.MarkEndCaseC, markN)

	if _, err := r.Owner.End(ctx, removed, native.MarkEndCaseA, markedBinding, markN); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", removed, err)
	}
	requireEnded(t, "the owner's removal", endAnswered(t, r, "the owner's removal", removed, endKey(t, removed, false), native.MarkEndCaseA, markN), native.MarkEndCaseA, markN)
	removedEnd := endedAt(t, r, "the owner's removal", removed, native.MarkEndCaseA, markN)
	removedCtx.Register()
	defer keepPresent(t, r, removed)()

	if _, err := r.Owner.End(ctx, ownerDeleted, native.MarkEndCaseB, markedBinding, markN); err != nil {
		t.Fatalf("the owner's end (b) of %s: %v", ownerDeleted, err)
	}
	requireEnded(t, "the agent's deletion by its owner", endAnswered(t, r, "the owner's end (b)", ownerDeleted, endKey(t, ownerDeleted, false), native.MarkEndCaseB, markN), native.MarkEndCaseB, markN)
	ownerEnd := endedAt(t, r, "the agent's deletion by its owner", ownerDeleted, native.MarkEndCaseB, markN)
	answerRetirement(t, r, "the owner's end (b) of the marked binding", ownerOwn)
	requireNoRetirement(t, r, "once the owner's end (b) of binding 1 applied", ownerDeleted, ownerNewer.Ctx)

	operator := fanouttest.NewOperator(t, r.Rig, 0, r.Ops)
	if _, err := operator.End(ctx, nativeaccounts.RigOwner, opDeleted, markN, fanouttest.OwnerActor, newerBinding); err != nil {
		t.Fatalf("the operator's end (b) of %s's newer binding: %v", opDeleted, err)
	}
	other := endAnswered(t, r, "the operator's end of another binding", opDeleted, endKey(t, opDeleted, true), native.MarkEndCaseB, markN)
	if other.Standing == nil || other.Standing.N != markN {
		t.Errorf("the operator's end (b) of binding %d beside the mark of binding %d is answered %+v, want standing at N %d", newerBinding, markedBinding, other.EndAnswer, markN)
	}
	if rec, ok := r.Record(t, opDeleted); !ok || rec.Ended != nil || rec.BindingGeneration != markedBinding {
		t.Fatalf("once the operator's end of binding %d is answered, %s's record reads %+v (present %t); want the mark of binding %d standing", newerBinding, opDeleted, rec, ok, markedBinding)
	}
	answerRetirement(t, r, "the operator's end (b) of the newer binding", opNewer)
	requireNoRetirement(t, r, "once the operator's end (b) of binding 2 applied", opDeleted, opOwn.Ctx)
	if _, err := operator.End(ctx, nativeaccounts.RigOwner, opDeleted, operatorEndsAt, fanouttest.OwnerActor, markedBinding); err != nil {
		t.Fatalf("the operator's end (b) of %s: %v", opDeleted, err)
	}
	requireEnded(t, "the operator's end", endAnswered(t, r, "the operator's end (b)", opDeleted, endKey(t, opDeleted, true), native.MarkEndCaseB, operatorEndsAt), native.MarkEndCaseB, operatorEndsAt)
	endedAt(t, r, "the operator's end", opDeleted, native.MarkEndCaseB, operatorEndsAt)
	answerRetirement(t, r, "the operator's end (b) of the marked binding", opOwn)

	requireRetiredAtBound(t, r, "the newer binding's context, which the owner's end (b) of binding 1 left registered", ownerNewer, laterOf(ownerEnd.Ended.At, presentAt[ownerDeleted]))
	if wait := time.Until(removedEnd.Ended.At.Add(r.Settings.AbsenceBound + absenceSlack)); wait > 0 {
		testwait.Span(t, wait, "the owner's removed session, present again, owes no retirement past fan-out's absence bound after its end")
	}
	requireNoRetirement(t, r, "the session whose owner removed its mark and which registered and stayed present", removed, removedCtx.Ctx)
	if value, kept := r.Kept(t, removedCtx); !kept {
		t.Errorf("%s, registered again and present after its end (a), has the value %+v; want it kept registered", removed, value)
	}
	for _, sid := range []string{askedRunning, askedStopped} {
		requireStands(t, r, "its loss-mark context retired by an owner's requested retirement", sid, markN)
		if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid); len(answers) != 0 {
			t.Errorf("%s, whose loss-mark context an owner's request retired, has the end answers %+v; want none", sid, answers)
		}
	}
	for _, sid := range []string{lostRunning, lostStopped} {
		if v, ok := r.ContextValue(t, lost[sid]); !ok || v.Status == listenerwire.FanoutContextStatusRegistered {
			t.Errorf("%s's loss-mark context reads %+v (present %t) after its end (c); want it never registered again", sid, v, ok)
		}
	}
}

// first is the first of two values.
func first[A, B any](a A, _ B) A { return a }

// laterOf is the later of a and b.
func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
