//go:build natslive

package markcheck

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// craEarlierTerm is the term of an earlier owner of a partition, under an envoy_fanout identity no
// rig's stream takes.
var craEarlierTerm = native.MarkTerm{Counter: 1, StreamID: "FANOUT-EARLIER"}

// craOlderTombstone is the tombstone of the rig owner's mark of N n at binding, ended (a), at
// version, as an earlier owner's delete left it.
func craOlderTombstone(binding, n, version uint64) native.MarkTombstone {
	return native.MarkTombstone{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, Case: native.MarkEndCaseA, N: n,
		DeletedAt: time.Now().UTC().Truncate(time.Second), Version: version, Term: craEarlierTerm,
	}
}

// craHeldCopy waits until put, the record put of sid's mark of N n, is held after the mark's first
// write, and answers that write: the copy of the mark, with no record of it standing.
func craHeldCopy(t *testing.T, r *Rig, put *fanouttest.Hold, sid string, n uint64) native.MarkRecord {
	t.Helper()
	testwait.Receive(t, "the record put of "+sid+"'s mark of N "+strconv.FormatUint(n, 10)+" to be held after the mark's first write", put.Held())
	c, _, ok := r.MarkCopyOf(t, sid)
	if !ok || c.Record == nil || c.Record.N != n {
		t.Fatalf("with the record put held, %s's copy reads %+v (found %t), want the mark of N %d: the first write is the copy", sid, c, ok, n)
	}
	if rec, _, ok := r.RecordAt(t, sid); ok && rec.N == n {
		t.Fatalf("with the record put held, %s's record reads %+v, want no record of N %d: the record came first", sid, rec, n)
	}
	return *c.Record
}

// craRequireNotLanded fails the test where sid's record of N n stands: the crashed put never
// landed.
func craRequireNotLanded(t *testing.T, r *Rig, sid string, n uint64) {
	t.Helper()
	if rec, _, ok := r.RecordAt(t, sid); ok && rec.N == n {
		t.Fatalf("the crashed owner's record put of %s landed as %+v, want it never sent", sid, rec)
	}
}

// marks-v-copy (15), CR1, the copy comes before the record: crash fan-out between the two writes of
// a mark, after the first, then repair envoy_session_marks alone from a backup taken before the
// mark, and restart fan-out. Pass: the first write is always the copy; the reconcile under the new
// identity finds the live copy with no record and writes the record forward.
func TestMarksVCopy15CR01(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr01"
	r.RegisteredContext(t, sid, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)

	put := writes.HoldRecordWrite(sid)
	r.Mark(t, sid, 1, 1)
	first := craHeldCopy(t, r, put, sid, 1)
	f.Crash(t, put.Release)
	craRequireNotLanded(t, r, sid, 1)

	if restore := fanouttest.RestoreMarks(t, r.Ops, backup, fanouttest.RestoreMarksOptions{MarksAlone: true}); !restore.Admitted {
		t.Fatalf("the repair of envoy_session_marks alone took the empty path, want the backup from before the mark admitted")
	}
	restarted := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, restarted)
	rec := r.AwaitRecordOf(t, "the reconcile under the new identity to write "+sid+"'s live copy forward", sid, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.N == 1
	})
	if !SameMark(rec, first) || rec.Ended != nil {
		t.Errorf("after the repair %s's record reads %+v, want the copy's mark %+v written forward standing", sid, rec, first)
	}
}

// marks-v-copy (15), CR2, compare-and-set and the owner-key batch: take a partition over while the
// deposed owner still writes. (i) For a session the new owner has not written since the takeover,
// the deposed owner's copy put of a mark arrives after the takeover's write of the owner key. (ii)
// For a second session, the deposed owner's copy put of a create lands before the takeover and its
// record put is held in transit; the new owner applies that mark by its replay and then the owner's
// end (a) of that N, copy first; then the held put is released. Pass: in (i) the copy put is refused
// and the deposed owner sends no record put; in (ii) the released record put is refused, and the
// record reads ended (a) at its copy's version; no reconcile finds a live copy with no record, or a
// record older than its copy, from the deposed puts. (iii), a copy write whose batch holds the owner
// key at its revision and a copy revision below the current one, is the store's own test
// (TestWriteOwnKeyIsFencedByTheOwnerKey), as the case says.
func TestMarksVCopy15CR02(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	ctx := testnats.Context(t)
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	const unwritten, created = "ses_cr02_unwritten", "ses_cr02_created"
	r.RegisteredContext(t, unwritten, 1)
	r.RegisteredContext(t, created, 1)

	create := a.Proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+created, "")
	r.Mark(t, created, 1, 1)
	testwait.Receive(t, "the deposed create's record put of "+created+" to be held in transit", create.Held())
	if c, _, ok := r.MarkCopyOf(t, created); !ok || c.Record == nil || c.Record.N != 1 {
		t.Fatalf("with its record put held, the deposed create's copy of %s reads %+v (found %t), want the create of N 1", created, c, ok)
	}

	batch := a.Proxy.Withhold("$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+unwritten, "Nats-Batch-Commit")
	records := a.Proxy.RecordPublishes("$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + unwritten)
	unwrittenID, _ := r.Mark(t, unwritten, 1, 1)
	testwait.Receive(t, "the deposed owner's copy batch commit of "+unwritten+" to be held in transit", batch.Held())

	replay := NewSessionGate(unwritten)
	b := r.StartFanout(t, 1, r.HookedFanoutOptions("fanout-b", CopyHooks{Marks: scan.MarksHooks{BeforeMarkDecision: replay.Wait}}))
	r.TakeOver(t, a, b, 0)
	batch.Release()
	testwait.Until(t, "the deposed owner to run partition 0 no longer", func() ([]uint32, bool) {
		owned := a.Owned()
		return owned, !slices.Contains(owned, 0)
	})
	testwait.Span(t, time.Second, "the deposed owner's refused copy batch and any record put after it to reach the stores")
	if c, _, ok := r.MarkCopyOf(t, unwritten); ok {
		t.Errorf("(i) after the deposed copy batch %s's copy reads %+v, want none: the batch refused", unwritten, c)
	}
	if got := records.Publishes(); len(got) > 0 {
		t.Errorf("(i) after its refused copy batch the deposed owner sent the record puts %+v, want none", got)
	}
	if rec, _, ok := r.RecordAt(t, unwritten); ok {
		t.Errorf("(i) after the deposed copy batch %s's record reads %+v, want none", unwritten, rec)
	}
	replay.Release()
	if answer := r.AwaitAnswer(t, unwritten, unwrittenID); answer.Applied == nil {
		t.Errorf("(i) the new owner's replay of %s's mark is answered %+v, want applied", unwritten, answer.MarkAnswer)
	}

	r.AwaitRecordOf(t, "(ii) the new owner's replay to write "+created+"'s create", created, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.N == 1 && rec.Ended == nil
	})
	if _, err := r.Owner.End(ctx, created, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("(ii) the owner's end (a) of %s: %v", created, err)
	}
	ended := r.AwaitRecordOf(t, "(ii) the owner's end (a) of "+created+" to apply", created, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseA && rec.Ended.N == 1
	})
	_, endedAt, _ := r.RecordAt(t, created)
	create.Release()
	testwait.Span(t, time.Second, "the deposed create's released record put to reach envoy_session_marks")
	if rec, revision, ok := r.RecordAt(t, created); !ok || revision != endedAt || !SameMark(rec, ended) {
		t.Errorf("(ii) after the deposed record put %s's record reads %+v at %d (found %t), want the record ended (a) at N 1 at %d: the put refused", created, rec, revision, ok, endedAt)
	}
	for _, sid := range []string{unwritten, created} {
		rec, _, recOK := r.RecordAt(t, sid)
		c, _, copyOK := r.MarkCopyOf(t, sid)
		if !recOK || !copyOK || !CopiesRecord(c, rec) {
			t.Errorf("after the deposed puts %s's copy reads %+v (found %t) beside the record %+v (found %t), want the copy of that record at its version", sid, c, copyOK, rec, recOK)
		}
	}
}

// marks-v-copy (15), CR3, a version tie is settled by the term: give copies and their records the
// same version and different contents under two terms, as a deposed owner's copy put that passed
// against a restored owner key's revision leaves them, here after envoy_fanout's restore, and run its
// reconcile. Pass: the write of the later term wins, a term of envoy_fanout's current identity being
// later than one of an earlier identity and, within one identity, the higher counter later; the
// reconcile rewrites the other, and marks-reconciled is written.
func TestMarksVCopy15CR03(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	type tie struct {
		sid                  string
		copyTerm, recordTerm func(current, earlier string, counter uint64) native.MarkTerm
		copyWins             bool
	}
	at := func(counter uint64, current bool) func(string, string, uint64) native.MarkTerm {
		return func(now, before string, base uint64) native.MarkTerm {
			if current {
				return native.MarkTerm{Counter: base + counter, StreamID: now}
			}
			return native.MarkTerm{Counter: base + counter, StreamID: before}
		}
	}
	ties := []tie{
		{sid: "ses_cr03_copy_current_identity", copyTerm: at(0, true), recordTerm: at(5, false), copyWins: true},
		{sid: "ses_cr03_record_current_identity", copyTerm: at(5, false), recordTerm: at(0, true)},
		{sid: "ses_cr03_copy_higher_counter", copyTerm: at(2, true), recordTerm: at(1, true), copyWins: true},
		{sid: "ses_cr03_record_higher_counter", copyTerm: at(1, true), recordTerm: at(2, true)},
	}
	for _, tie := range ties {
		r.RegisteredContext(t, tie.sid, 1)
		r.MarkApplied(t, tie.sid, 1, 1)
	}
	f.Stop(t)
	earlier := r.StreamIdentity(t, "KV_"+native.FanoutBucket)
	current := r.RestoreFanout(t, fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket))

	want := map[string]native.MarkRecord{}
	for _, tie := range ties {
		rec, _, ok := r.RecordAt(t, tie.sid)
		if !ok {
			t.Fatalf("%s's record is missing before the restore's reconcile", tie.sid)
		}
		copied, recorded := rec, rec
		copied.Title, copied.Term = "the copy's write", tie.copyTerm(current, earlier, rec.Term.Counter)
		recorded.Title, recorded.Term = "the record's write", tie.recordTerm(current, earlier, rec.Term.Counter)
		r.PutMarkRecord(t, tie.sid, recorded)
		r.PutMarkCopy(t, tie.sid, native.MarkCopy{Record: &copied})
		want[tie.sid] = recorded
		if tie.copyWins {
			want[tie.sid] = copied
		}
	}

	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	for _, tie := range ties {
		w := want[tie.sid]
		rec := r.AwaitRecordOf(t, "the reconcile to settle "+tie.sid+"'s record by the later term", tie.sid, func(rec native.MarkRecord, ok bool) bool {
			return ok && rec.Title == w.Title && rec.Term == w.Term
		})
		c := r.AwaitCopy(t, "the reconcile to settle "+tie.sid+"'s copy by the later term", tie.sid, func(c native.MarkCopy, ok bool) bool {
			return ok && c.Record != nil && c.Record.Title == w.Title && c.Record.Term == w.Term
		})
		if rec.Version != w.Version || c.Record.Version != w.Version || c.Pending != nil {
			t.Errorf("%s settles at the record %+v and the copy %+v, want both the later term's write %+v at its version", tie.sid, rec, c, w)
		}
	}
}

// marks-v-copy (15), CR4, a pending end keeps its own version: let the full envoy_session_marks
// refuse an end, then refuse the owner's next mark, a raise, and restart fan-out before the end
// lands. Pass: the raise's write-back keeps the end at the version of the end's write, above the
// record's, so the copy stays newer than its record; the restart's reconcile writes the end forward,
// retried until it lands, and the terms' tie never decides it.
func TestMarksVCopy15CR04(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	ctx := testnats.Context(t)
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr04"
	r.RegisteredContext(t, sid, 1)
	r.MarkApplied(t, sid, 1, 1)
	applied, _, _ := r.RecordAt(t, sid)
	filler := r.FillMarks(t)

	if _, err := r.Owner.End(ctx, sid, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", sid, err)
	}
	end := *r.AwaitCopy(t, "the copy of the end that the full bucket refuses", sid, func(c native.MarkCopy, ok bool) bool {
		return ok && c.Record != nil && c.Record.Ended != nil
	}).Record
	answer, _, p := r.MarkAnswered(t, sid, 1, 2)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the owner's raise to N 2 is answered %+v, want refused: full", answer.MarkAnswer)
	}
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record == nil || !SameMark(*c.Record, end) || c.Record.Ended == nil || c.Record.Version <= applied.Version {
		t.Errorf("after the raise's write-back the copy reads %+v (found %t), want the end at its write's version %d, above the record's %d", c, ok, end.Version, applied.Version)
	}
	if rec, _, ok := r.RecordAt(t, sid); !ok || !SameMark(rec, applied) {
		t.Errorf("with the end and the raise refused the record reads %+v (found %t), want the mark of N 1 standing as applied", rec, ok)
	}
	r.AwaitCheckpointPast(t, 0, p)
	f.Crash(t)

	restarted := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	testwait.Until(t, "the restart's forward write of the end, refused for room, to hold reconcile_put", func() (float64, bool) {
		held := restarted.ReconcileHeld(t, 0, "reconcile_put", "")
		return held, held == 1
	})
	if rec, _, ok := r.RecordAt(t, sid); !ok || !SameMark(rec, applied) {
		t.Errorf("while the forward write is refused the record reads %+v (found %t), want the mark of N 1 standing", rec, ok)
	}
	if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid); len(answers) > 0 {
		t.Errorf("while the forward write is refused the end is answered %+v, want no answer", answers)
	}
	r.FreeMarks(t, filler)
	rec := r.AwaitRecordOf(t, "the end written forward once room frees", sid, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.Ended != nil
	})
	if !SameMark(rec, end) || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 {
		t.Errorf("once room freed the record reads %+v, want the end written forward as its copy holds it, %+v", rec, end)
	}
	testwait.Until(t, "the stored end to be answered ended (a) at N 1", func() ([]LaneEnd, bool) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
		for _, a := range answers {
			if a.Ended != nil && a.Ended.Case == native.MarkEndCaseA && a.Ended.N == 1 {
				return answers, true
			}
		}
		return answers, false
	})
}

// marks-v-copy (15), CR5, a raise's copy without its record, then a plain restart: crash fan-out
// after a raise's copy and before its record write, then restart it, with the replay of the raise's
// source held until the start's reconcile has settled the session. Pass: the reconcile rewrites the
// copy from the record and writes nothing forward; the replay at P applies the raise and answers it
// once.
func TestMarksVCopy15CR05(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr05"
	r.RegisteredContext(t, sid, 1)
	r.MarkApplied(t, sid, 1, 1)
	held, _, _ := r.RecordAt(t, sid)

	put := writes.HoldRecordWrite(sid)
	id, p := r.Mark(t, sid, 1, 2)
	craHeldCopy(t, r, put, sid, 2)
	f.Crash(t, put.Release)
	craRequireNotLanded(t, r, sid, 2)
	if got := r.Checkpoint(t, 0); got >= p {
		t.Fatalf("the crashed owner's checkpoint is at %d, want it below the raise's source %d", got, p)
	}

	replay, settled := NewSessionGate(sid), NewSignals()
	r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeMarkDecision: replay.Wait, ReconcileSettled: settled.Fire}}))
	testwait.Receive(t, "the restart's reconcile to settle "+sid, settled.Of(sid))
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record == nil || !SameMark(*c.Record, held) || c.Pending == nil || c.Pending.N != 2 || c.Pending.PublicationID != id {
		t.Errorf("once the restart's reconcile settled %s its copy reads %+v (found %t), want the record of N 1 holding the raise of N 2 as pending", sid, c, ok)
	}
	if rec, _, ok := r.RecordAt(t, sid); !ok || !SameMark(rec, held) {
		t.Errorf("once the restart's reconcile settled %s its record reads %+v (found %t), want the record of N 1 unchanged: nothing written forward", sid, rec, ok)
	}
	replay.Release()
	rec := r.AwaitRecordOf(t, "the replay at P to write the raise", sid, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.N == 2
	})
	if rec.PublicationID != id {
		t.Errorf("the record of N 2 reads %+v, want the replay's write of the mark %s", rec, id)
	}
	if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the replay of the raise is answered %+v, want applied", answer.MarkAnswer)
	}
	r.AwaitCheckpointPast(t, 0, p)
	testwait.Span(t, time.Second, "any second answer to the raise to reach the owner's lane")
	if answers := r.AnswersTo(t, sid, id); len(answers) != 1 {
		t.Errorf("the owner's lane holds %d answers to the raise, want the replay's alone: %+v", len(answers), answers)
	}
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || !CopiesRecord(c, rec) {
		t.Errorf("after the replay %s's copy reads %+v (found %t), want the copy of its record", sid, c, ok)
	}
}

// marks-v-copy (15), CR15, a crash between the writes, then a repair: crash fan-out between the
// copy put and the record put of a create over an older tombstone, then repair
// envoy_session_marks alone, then restart fan-out. Pass: under the new identity the live copy with
// no record is taken as applied and lost and written forward.
func TestMarksVCopy15CR15(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const sid = "ses_cr15"
	older := craOlderTombstone(1, 1, 2)
	r.PutMarkCopy(t, sid, native.MarkCopy{Tombstone: &older})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, sid, 1)

	put := writes.HoldRecordWrite(sid)
	r.Mark(t, sid, 1, 2)
	late := craHeldCopy(t, r, put, sid, 2)
	if c, _, _ := r.MarkCopyOf(t, sid); c.Prior == nil || c.Prior.N != older.N || c.Prior.Version != older.Version {
		t.Fatalf("the create's copy reads %+v, want it over the older tombstone %+v, its prior", c, older)
	}
	f.Crash(t, put.Release)
	craRequireNotLanded(t, r, sid, 2)

	fanouttest.RestoreMarks(t, r.Ops, fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket), fanouttest.RestoreMarksOptions{MarksAlone: true})
	restarted := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, restarted)
	rec := r.AwaitRecordOf(t, "the crashed create written forward under the new identity of envoy_session_marks", sid, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.N == 2
	})
	if !SameMark(rec, late) || rec.Ended != nil {
		t.Errorf("after the repair %s's record reads %+v, want the crashed create %+v written forward as its copy holds it", sid, rec, late)
	}
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record == nil || !SameMark(*c.Record, late) || c.Pending != nil {
		t.Errorf("after the repair %s's copy reads %+v (found %t), want the forward-written record's copy, with no pending", sid, c, ok)
	}
}

// craTombstoneKeep is the tombstone keep a copy rules case shortens to (Verification (15)): a
// stated 30 seconds in a record run.
const craTombstoneKeep = 30 * time.Second

// craRepairMarks repairs envoy_session_marks alone from snap under the writer hold over f's proxy
// (fanouttest.RestoreMarks), lifts the hold once the restore has put reconcile-gen, waits until f's
// reconcile under the new identity has written marks-reconciled and opened every partition's gate,
// and answers the new identity.
func craRepairMarks(t *testing.T, r *Rig, f *Fanout, snap fanouttest.BucketSnapshot) string {
	t.Helper()
	restore := fanouttest.RestoreMarks(t, r.Ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true, Proxies: []*testnats.Proxy{f.Proxy}})
	if !restore.Admitted {
		t.Fatalf("the repair of envoy_session_marks alone took the empty path, want its backup admitted")
	}
	restore.Lift()
	r.AwaitMarksOn(t, f)
	return r.StreamIdentity(t, "KV_"+native.MarksBucket)
}

// craEndedBy holds for a record ended by endCase at n.
func craEndedBy(endCase string, n uint64) func(native.MarkRecord, bool) bool {
	return func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.Ended != nil && rec.Ended.Case == endCase && rec.Ended.N == n
	}
}

// craOwnerEnded has the rig's owner end sid's mark at N n of binding with an end of kind and waits
// until fan-out applies it.
func craOwnerEnded(t *testing.T, r *Rig, sid, kind string, binding, n uint64) native.MarkRecord {
	t.Helper()
	if _, err := r.Owner.End(testnats.Context(t), sid, kind, binding, n); err != nil {
		t.Fatalf("the owner's end (%s) of %s at N %d: %v", kind, sid, n, err)
	}
	return r.AwaitRecordOf(t, "the owner's end ("+kind+") of "+sid+" to apply", sid, craEndedBy(kind, n))
}

// craDeleted waits until fan-out deletes each of sids' ended records at its keep, EndKeyKeep after
// the write that ended it and once its end key went, leaving its tombstone, and answers each
// tombstone.
func craDeleted(t *testing.T, r *Rig, sids ...string) map[string]native.MarkTombstone {
	t.Helper()
	out := map[string]native.MarkTombstone{}
	for _, sid := range sids {
		c := r.AwaitCopy(t, "fan-out to delete "+sid+"'s ended record at EndKeyKeep, leaving its tombstone", sid, func(c native.MarkCopy, ok bool) bool {
			if !ok || c.Tombstone == nil {
				return false
			}
			_, _, standing := r.RecordAt(t, sid)
			return !standing
		})
		out[sid] = *c.Tombstone
	}
	return out
}

// craSameTombstone reports whether a and b are one tombstone.
func craSameTombstone(a, b native.MarkTombstone) bool {
	return a.BindingGeneration == b.BindingGeneration && a.Case == b.Case && a.N == b.N && a.Version == b.Version && a.Term == b.Term && a.DeletedAt.Equal(b.DeletedAt)
}

// marks-v-copy (15), CR6, the tombstone answers a late mark and lets a new binding in: as
// marks-v-copy (2), end M5's record by end (a) and let fan-out delete it, then repair
// envoy_session_marks alone from a backup that still holds it; then send a late mark of M5's
// binding at M5's N, and a returned session's first mark under a new binding. In a second run, with
// the tombstone keep shortened, fan-out reads a second session's tombstone once its keep has passed
// and a test hook holds the tombstone's removal alone, after that read and before it builds the
// purge's batch, while the partition goes on applying marks, until the new binding's first mark has
// written its live copy over that tombstone; then the purge is released. Pass: the late mark is
// answered ended with case a, the case of the end that ended M5's record, and M5's N; the new
// binding's first mark creates its record; in the second run the purge is refused, and the live copy
// stands beside the new record.
func TestMarksVCopy15CR06(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const m5, kept = "ses_cr06_m5", "ses_cr06_kept"
	r.RegisteredContext(t, m5, 1)
	r.RegisteredContext(t, kept, 1)
	r.MarkApplied(t, m5, 1, 1)
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	r.MarkApplied(t, kept, 1, 1)
	craOwnerEnded(t, r, m5, native.MarkEndCaseA, 1, 1)
	craOwnerEnded(t, r, kept, native.MarkEndCaseA, 1, 1)
	craDeleted(t, r, m5, kept)

	craRepairMarks(t, r, f, backup)
	r.AwaitRecordOf(t, "the repair's reconcile to delete "+m5+"'s restored record by its tombstone", m5, func(_ native.MarkRecord, ok bool) bool { return !ok })
	late, _, _ := r.MarkAnswered(t, m5, 1, 1)
	if late.Ended == nil || late.Ended.Case != native.MarkEndCaseA || late.Ended.N != 1 {
		t.Errorf("the late mark of %s's binding at its N is answered %+v, want ended with case a at N 1", m5, late.MarkAnswer)
	}
	returned := r.Context(m5, 2, 2)
	returned.Register()
	r.AwaitItems(t, "the returned session's registration under a new binding", returned, native.MarkerRegistration)
	r.MarkApplied(t, m5, 2, 1)
	r.AwaitRecordOf(t, "the new binding's first mark to create "+m5+"'s record", m5, func(rec native.MarkRecord, ok bool) bool {
		return ok && rec.BindingGeneration == 2 && rec.N == 1 && rec.Ended == nil
	})

	f.Stop(t)
	purge := NewSessionGate(kept)
	opts := r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeTombstonePurge: purge.Wait}})
	opts.Marks.TombstoneKeep = r.AtScale(t, craTombstoneKeep)
	f = r.StartFanout(t, 0, opts)
	t.Cleanup(purge.Release)
	r.AwaitMarksOn(t, f)
	testwait.Receive(t, "fan-out to read "+kept+"'s tombstone past its keep and hold its purge", purge.Reached(kept))
	newBinding := r.Context(kept, 2, 2)
	newBinding.Register()
	r.AwaitItems(t, "the new binding's registration", newBinding, native.MarkerRegistration)
	r.MarkApplied(t, kept, 2, 1)
	live := r.AwaitCopy(t, "the new binding's live copy over "+kept+"'s tombstone", kept, func(c native.MarkCopy, ok bool) bool {
		return ok && c.Record != nil && c.Record.BindingGeneration == 2
	})
	purge.Release()
	testwait.Span(t, time.Second, "the released purge of the tombstone to reach envoy_fanout")
	rec, _, recOK := r.RecordAt(t, kept)
	if c, _, ok := r.MarkCopyOf(t, kept); !ok || !CopiesRecord(c, *live.Record) {
		t.Errorf("after the released purge %s's copy reads %+v (found %t), want the new binding's live copy %+v standing: the purge refused", kept, c, ok, live.Record)
	}
	if !recOK || !SameMark(rec, *live.Record) || rec.Ended != nil {
		t.Errorf("after the released purge %s's record reads %+v (found %t), want the new binding's record standing", kept, rec, recOK)
	}
}

// marks-v-copy (15), CR7, a repair keeps each restored record's kind: after a backup of
// envoy_session_marks, the owner applies M1 and ends M2 by its own (b), fan-out writes (c) for M3
// by its session's own retirement, and an operator puts (b) for M4 of a retired owner; then repair
// envoy_session_marks alone from that backup. Pass: M1 stands; M2, M3 and M4 read ended with cases b,
// c and b, each at its own N.
func TestMarksVCopy15CR07(t *testing.T) {
	t.Parallel()
	const gone = "gone"
	r := StartRig(t, RigOptions{Owners: []string{gone}})
	ctx := testnats.Context(t)
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	const m1, m2, m3, m4 = "ses_cr07_m1", "ses_cr07_m2", "ses_cr07_m3", "ses_cr07_m4"
	r.RegisteredContext(t, m1, 1)
	r.RegisteredContext(t, m2, 1)
	own := r.RegisteredContext(t, m3, 1)
	retiredOwners := r.Heads.ContextOf(m4, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, gone, 1))
	retiredOwners.Register()
	r.AwaitItems(t, "the registration", retiredOwners, native.MarkerRegistration)
	goneOwner := fanouttest.NewOwner(t, r.Rig, 1, fanouttest.OwnerOptions{Token: gone})
	r.MarkApplied(t, m2, 1, 1)
	r.MarkApplied(t, m3, 1, 1)
	if answer, err := goneOwner.Suspend(ctx, m4, 1, 1); err != nil || answer.Applied == nil {
		t.Fatalf("the gone owner's mark of %s is answered %+v, %v; want applied", m4, answer, err)
	}
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)

	r.MarkApplied(t, m1, 1, 1)
	craOwnerEnded(t, r, m2, native.MarkEndCaseB, 1, 1)
	own.Retire()
	r.AwaitRecordOf(t, "the end (c) of "+m3+" by its session's own retirement", m3, craEndedBy(native.MarkEndCaseC, 1))
	goneOwner.Stop()
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, gone, m4, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end (b) of %s of the retired owner: %v", m4, err)
	}
	r.AwaitRecordOf(t, "the operator's end (b) of "+m4, m4, craEndedBy(native.MarkEndCaseB, 2))
	before := map[string]native.MarkRecord{}
	for _, sid := range []string{m1, m2, m3, m4} {
		before[sid], _, _ = r.RecordAt(t, sid)
	}

	craRepairMarks(t, r, f, backup)
	if rec, _, ok := r.RecordAt(t, m1); !ok || rec.Ended != nil || !SameMark(rec, before[m1]) {
		t.Errorf("after the repair %s reads %+v (found %t), want it standing as applied, %+v", m1, rec, ok, before[m1])
	}
	for _, want := range []struct {
		sid, endCase string
		n            uint64
	}{{m2, native.MarkEndCaseB, 1}, {m3, native.MarkEndCaseC, 1}, {m4, native.MarkEndCaseB, 2}} {
		if rec, _, ok := r.RecordAt(t, want.sid); !craEndedBy(want.endCase, want.n)(rec, ok) || rec.N != before[want.sid].N {
			t.Errorf("after the repair %s reads %+v (found %t), want it ended (%s) at N %d, its own end", want.sid, rec, ok, want.endCase, want.n)
		}
	}
}

// craNoSubjectsInfo is a filtered STREAM.INFO answer, of a leader, that lists no subject under its
// filter: a lagging copy's answer, which the expect-empty guard reads as the subject holding
// nothing.
var craNoSubjectsInfo = testnats.Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0,"offset":0,"limit":100000,` +
	`"state":{"messages":0,"bytes":0,"first_seq":0,"last_seq":0,"consumer_count":0},"cluster":{"name":"envoy","leader":"n1"}}`)}

// craErrCode is the JetStream error code an answer carries, 0 for none.
func craErrCode(a testnats.Answer) int {
	var answer struct {
		Error *struct {
			Code int `json:"err_code"`
		} `json:"error"`
	}
	if json.Unmarshal(a.Data, &answer) != nil || answer.Error == nil {
		return 0
	}
	return answer.Error.Code
}

// marks-v-copy (15), CR8, a create's copy write fences a false absence: with a tombstone standing,
// a lagging copy answers a create's read of markcopy.<sid> with no message, and the guard's read of
// the key's index with none listed. Pass: the leader refuses the copy write's batch, fan-out reads
// again, and the create acts only once the leader accepts its write; the tombstone is never
// overwritten unread.
func TestMarksVCopy15CR08(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const sid = "ses_cr08"
	tomb := craOlderTombstone(1, 1, 2)
	r.PutMarkCopy(t, sid, native.MarkCopy{Tombstone: &tomb})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, sid, 2)

	stream, subject := "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid
	absent := f.Proxy.NoMessageAnswers(t, fanouttest.MessageGet(stream), fanouttest.LastRead(subject), testnats.UntilReleased)
	unlisted := f.Proxy.StaleAnswers(fanouttest.StreamInfo(stream), `"subjects_filter":"`+subject+`"`, testnats.UntilReleased, craNoSubjectsInfo)
	batches := f.Proxy.RecordAnswers(subject, "Nats-Batch-Commit")
	id, _ := r.Mark(t, sid, 2, 1)
	testwait.Until(t, "the leader to refuse the create's copy batch, sent at expectation 0 over the false absence", func() ([]testnats.Answer, bool) {
		answers := batches.Answers()
		return answers, slices.ContainsFunc(answers, func(a testnats.Answer) bool { return slices.Contains([]int{10071, 10164}, craErrCode(a)) })
	})
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Tombstone == nil || !craSameTombstone(*c.Tombstone, tomb) {
		t.Fatalf("after the refused batch %s's copy reads %+v (found %t), want the tombstone %+v standing", sid, c, ok, tomb)
	}
	absent.Release()
	unlisted.Release()
	if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
		t.Fatalf("the new binding's first mark is answered %+v, want applied once the leader accepts its write", answer.MarkAnswer)
	}
	if got := unlisted.Requests(); got < 2 {
		t.Errorf("the guard read %s's index %d times under the false absence, want it read again after the refused batch", sid, got)
	}
	c, _, ok := r.MarkCopyOf(t, sid)
	if !ok || c.Record == nil || c.Record.BindingGeneration != 2 || c.Prior == nil || !craSameTombstone(*c.Prior, tomb) {
		t.Errorf("the create's copy reads %+v (found %t), want the new binding's mark over the tombstone it read, its prior %+v", c, ok, tomb)
	}
	if rec, _, ok := r.RecordAt(t, sid); !ok || rec.BindingGeneration != 2 || rec.Ended != nil || c.Record == nil || !SameMark(rec, *c.Record) {
		t.Errorf("the create's record reads %+v (found %t), want the new binding's mark standing as its copy holds it", rec, ok)
	}
}

// marks-v-copy (15), CR9, a tombstone that holds pending outlives its keep: a reconcile's
// write-back of a create over an older tombstone, after a crash between its copy and its record,
// leaves that tombstone holding pending, with no record, the create's replay held so it decides
// nothing; with the tombstone keep shortened, its keep ends while the tombstone still holds pending;
// then fan-out restarts. Pass: fan-out replaces the tombstone with a key that holds only pending,
// not deleting it, and the restart sets the session's view pending again from that key.
func TestMarksVCopy15CR09(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const sid = "ses_cr09"
	older := craOlderTombstone(1, 1, 2)
	r.PutMarkCopy(t, sid, native.MarkCopy{Tombstone: &older})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, sid, 1)
	put := writes.HoldRecordWrite(sid)
	id, _ := r.Mark(t, sid, 1, 2)
	craHeldCopy(t, r, put, sid, 2)
	f.Crash(t, put.Release)
	craRequireNotLanded(t, r, sid, 2)

	replay := NewSessionGate(sid)
	opts := r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeMarkDecision: replay.Wait}})
	opts.Marks.TombstoneKeep = r.AtScale(t, craTombstoneKeep)
	f = r.StartFanout(t, 0, opts)
	t.Cleanup(replay.Release)
	r.AwaitCopy(t, "the restart's write-back of the create to its prior tombstone, holding it as pending", sid, func(c native.MarkCopy, ok bool) bool {
		return ok && c.Tombstone != nil && craSameTombstone(*c.Tombstone, older) && c.Pending != nil && c.Pending.PublicationID == id
	})
	pendingOnly := r.AwaitCopy(t, "the tombstone holding pending replaced, at its keep, by the key that holds pending alone", sid, func(c native.MarkCopy, ok bool) bool {
		return ok && c.Tombstone == nil
	})
	if pendingOnly.Record != nil || pendingOnly.Pending == nil || pendingOnly.Pending.PublicationID != id || pendingOnly.Pending.N != 2 {
		t.Errorf("past its keep the tombstone holding pending became %+v, want the key holding the create of N 2 as pending alone", pendingOnly)
	}
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Errorf("past the keep %s's record reads %+v, want none", sid, rec)
	}
	craAwaitWrittenBack(t, f, sid, id)

	f.Crash(t, replay.Release)
	restartReplay := NewSessionGate(sid)
	opts = r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeMarkDecision: restartReplay.Wait}})
	opts.Marks.TombstoneKeep = r.AtScale(t, craTombstoneKeep)
	f = r.StartFanout(t, 0, opts)
	t.Cleanup(restartReplay.Release)
	r.AwaitMarksOn(t, f)
	craAwaitWrittenBack(t, f, sid, id)
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Tombstone != nil || c.Record != nil || c.Pending == nil || c.Pending.PublicationID != id {
		t.Errorf("after the restart %s's copy reads %+v (found %t), want the key that holds the create as pending alone", sid, c, ok)
	}
}

// craAwaitWrittenBack waits until f's owner of partition 0 holds sid's view pending on the
// written-back mark of publication id id.
func craAwaitWrittenBack(t *testing.T, f *Fanout, sid, id string) {
	t.Helper()
	testwait.Until(t, "the view of "+sid+" to stand pending on its written-back mark", func() (marks.Pending, bool) {
		owner := f.Owner(0)
		if owner == nil {
			return nil, false
		}
		pending := owner.MarkPending(sid)
		wb, ok := pending.(marks.PendingWrittenBack)
		return pending, ok && wb.Mark.PublicationID == id
	})
}

// marks-v-copy (15), CR10, a repair of envoy_fanout alone from before a delete: the copies of two
// marks, one a create over an older tombstone, its prior, and one with none, are backed up; their
// owner ends both and fan-out deletes their records at their keep; then envoy_fanout alone is
// restored from that backup. Pass: fan-out writes the first copy back to its prior and writes the
// second's tombstone, and neither record comes back.
func TestMarksVCopy15CR10(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const withPrior, bare = "ses_cr10_prior", "ses_cr10_bare"
	prior := craOlderTombstone(1, 1, 2)
	r.PutMarkCopy(t, withPrior, native.MarkCopy{Tombstone: &prior})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, withPrior, 2)
	r.RegisteredContext(t, bare, 1)
	r.MarkApplied(t, withPrior, 2, 1)
	r.MarkApplied(t, bare, 1, 1)
	if c, _, _ := r.MarkCopyOf(t, withPrior); c.Prior == nil || !craSameTombstone(*c.Prior, prior) {
		t.Fatalf("%s's copy reads %+v, want its create over the older tombstone, its prior", withPrior, c)
	}
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	craOwnerEnded(t, r, withPrior, native.MarkEndCaseA, 2, 1)
	craOwnerEnded(t, r, bare, native.MarkEndCaseA, 1, 1)
	craDeleted(t, r, withPrior, bare)

	f.Stop(t)
	r.RestoreFanout(t, backup)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	if c, _, ok := r.MarkCopyOf(t, withPrior); !ok || c.Record != nil || c.Tombstone == nil || !craSameTombstone(*c.Tombstone, prior) {
		t.Errorf("the restored copy that held a prior reads %+v (found %t), want written back to that prior %+v", c, ok, prior)
	}
	if c, _, ok := r.MarkCopyOf(t, bare); !ok || c.Record != nil || c.Tombstone == nil || c.Tombstone.N != 1 || c.Tombstone.BindingGeneration != 1 {
		t.Errorf("the restored copy with no prior reads %+v (found %t), want the tombstone of its mark", c, ok)
	}
	craRequireStaysDeleted(t, r, withPrior, bare)
}

// craRequireStaysDeleted fails the test where any of sids' records comes back within a second.
func craRequireStaysDeleted(t *testing.T, r *Rig, sids ...string) {
	t.Helper()
	testwait.Span(t, time.Second, "a record written forward after the reconcile to reach envoy_session_marks")
	for _, sid := range sids {
		if rec, _, ok := r.RecordAt(t, sid); ok {
			t.Errorf("the deleted record of %s came back: %+v", sid, rec)
		}
	}
}

// marks-v-copy (15), CR11, a repair of envoy_fanout alone rebuilds the copies: envoy_fanout alone is
// restored from an older backup that lacks the copy of one standing record, holds an older copy of
// another, holds a copy that holds an end its record lacks, and holds the tombstone of a session
// whose tombstone fan-out removed at its keep after the backup and whose record a later create then
// wrote. Pass: every copy is written again from its record; no record is deleted, and only ends are
// written forward; the later record stands, and its copy is rewritten from it over the restored
// tombstone.
func TestMarksVCopy15CR11(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const missing, older, endHeld, recreated = "ses_cr11_missing", "ses_cr11_older", "ses_cr11_end", "ses_cr11_recreated"
	removed := craOlderTombstone(1, 1, 4)
	r.PutMarkCopy(t, recreated, native.MarkCopy{Tombstone: &removed})
	purge := NewSessionGate(recreated)
	opts := r.HookedFanoutOptions("fanout-a", CopyHooks{Marks: scan.MarksHooks{BeforeTombstonePurge: purge.Wait}})
	opts.Marks.TombstoneKeep = r.AtScale(t, craTombstoneKeep)
	f := r.StartFanout(t, 0, opts)
	t.Cleanup(purge.Release)
	r.AwaitMarksOn(t, f)
	for _, sid := range []string{missing, older, endHeld} {
		r.RegisteredContext(t, sid, 1)
	}
	r.RegisteredContext(t, recreated, 2)
	r.MarkApplied(t, older, 1, 1)
	r.MarkApplied(t, endHeld, 1, 1)
	standing, _, _ := r.RecordAt(t, endHeld)
	ended := standing
	ended.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: 1, Applied: standing.Source, At: standing.MarkedAt, Snapshot: native.MarkPosition{StreamID: r.StreamIdentity(t, store.ContextRecordsStream), Seq: 1}}
	ended.Version++
	r.PutMarkCopy(t, endHeld, native.MarkCopy{Record: &ended})
	testwait.Receive(t, "fan-out to read "+recreated+"'s tombstone past its keep and hold its purge", purge.Reached(recreated))
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	r.PutMarkCopy(t, endHeld, native.MarkCopy{Record: &standing})

	r.MarkApplied(t, missing, 1, 1)
	r.MarkApplied(t, older, 1, 2)
	purge.Release()
	r.AwaitCopy(t, "fan-out to remove "+recreated+"'s tombstone at its keep", recreated, func(_ native.MarkCopy, ok bool) bool { return !ok })
	r.MarkApplied(t, recreated, 2, 1)
	records := map[string]native.MarkRecord{}
	for _, sid := range []string{missing, older, recreated} {
		records[sid], _, _ = r.RecordAt(t, sid)
	}

	f.Stop(t)
	r.RestoreFanout(t, backup)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	for sid, want := range records {
		if rec, _, ok := r.RecordAt(t, sid); !ok || !SameMark(rec, want) || rec.Ended != nil {
			t.Errorf("after the restore %s's record reads %+v (found %t), want it standing as written, %+v", sid, rec, ok, want)
		}
		if c, _, ok := r.MarkCopyOf(t, sid); !ok || !CopiesRecord(c, want) {
			t.Errorf("after the restore %s's copy reads %+v (found %t), want it rewritten from its record %+v", sid, c, ok, want)
		}
	}
	rec, _, ok := r.RecordAt(t, endHeld)
	if !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.Ended.N != 1 || rec.N != standing.N || rec.Version <= ended.Version {
		t.Errorf("after the restore %s's record reads %+v (found %t), want the end its restored copy holds written forward, above the copy's version %d", endHeld, rec, ok, ended.Version)
	}
	if c, _, ok := r.MarkCopyOf(t, endHeld); !ok || !CopiesRecord(c, rec) {
		t.Errorf("after the restore %s's copy reads %+v (found %t), want the copy of the record the end wrote forward", endHeld, c, ok)
	}
}

// marks-v-copy (15), CR12, a restored copy of a refused raise: with envoy_session_marks full,
// envoy_fanout is backed up between a refused raise's copy and its write-back; room is freed in
// envoy_session_marks, as marks-v-copy (10) does, so that the reconcile's fanout-fence put and any
// forward write would land; then envoy_fanout alone is restored from that backup. Pass: the restored
// copy is newer than its record; the reconcile writes it back from the record as at a plain start
// and writes nothing forward; the raise never lands.
func TestMarksVCopy15CR12(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	const sid = "ses_cr12"
	r.RegisteredContext(t, sid, 1)
	r.MarkApplied(t, sid, 1, 1)
	record, _, _ := r.RecordAt(t, sid)
	filler := r.FillMarks(t)

	back := writes.HoldBeforeWriteBack(sid)
	t.Cleanup(back.Release)
	id, _ := r.Mark(t, sid, 1, 2)
	testwait.Receive(t, "the refused raise's write-back to be held", back.Held())
	raise, _, _ := r.MarkCopyOf(t, sid)
	if raise.Record == nil || raise.Record.N != 2 || raise.Record.Version <= record.Version {
		t.Fatalf("between the refused raise's copy and its write-back the copy reads %+v, want the raise, newer than the record at version %d", raise, record.Version)
	}
	backup := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	back.Release()
	if answer := r.AwaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the raise is answered %+v, want refused: full", answer.MarkAnswer)
	}
	r.FreeMarks(t, filler)

	f.Stop(t)
	r.RestoreFanout(t, backup)
	if c, _, _ := r.MarkCopyOf(t, sid); c.Record == nil || c.Record.Version <= record.Version {
		t.Fatalf("the restored copy reads %+v, want the refused raise, newer than its record at version %d", c, record.Version)
	}
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	r.AwaitCopy(t, "the reconcile to write the restored copy back from its record", sid, func(c native.MarkCopy, ok bool) bool {
		return ok && CopiesRecord(c, record)
	})
	testwait.Span(t, time.Second, "a forward write of the raise to reach envoy_session_marks")
	if rec, _, ok := r.RecordAt(t, sid); !ok || !SameMark(rec, record) {
		t.Errorf("after the restore's reconcile %s's record reads %+v (found %t), want the record of N 1 unchanged: the raise never lands", sid, rec, ok)
	}
}

// marks-v-copy (15), CR13, a forced recovery of envoy_fanout: the owner ends two marks, one a create
// over an older tombstone; envoy_fanout's stream as it stood then, with each ended copy and before
// fan-out's record deletes, is what a forced recovery after a lost quorum keeps, losing the
// tombstones; envoy_session_marks keeps the deletes. Pass: the new identity runs the reconcile,
// which writes each copy back to its prior, or writes its tombstone where the copy holds no prior;
// each mark stays ended: its record does not come back, and a late mark of its binding at its N is
// answered ended.
func TestMarksVCopy15CR13(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	const withPrior, bare = "ses_cr13_prior", "ses_cr13_bare"
	prior := craOlderTombstone(1, 1, 2)
	r.PutMarkCopy(t, withPrior, native.MarkCopy{Tombstone: &prior})
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, withPrior, 2)
	r.RegisteredContext(t, bare, 1)
	r.MarkApplied(t, withPrior, 2, 1)
	r.MarkApplied(t, bare, 1, 1)
	craOwnerEnded(t, r, withPrior, native.MarkEndCaseA, 2, 1)
	craOwnerEnded(t, r, bare, native.MarkEndCaseA, 1, 1)
	kept := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	restoredCopies := map[string]native.MarkCopy{}
	for _, sid := range []string{withPrior, bare} {
		restoredCopies[sid], _, _ = r.MarkCopyOf(t, sid)
	}
	craDeleted(t, r, withPrior, bare)

	f.Stop(t)
	r.RestoreFanout(t, kept)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	for sid, restored := range restoredCopies {
		c, _, ok := r.MarkCopyOf(t, sid)
		switch {
		case !ok || c.Record != nil || c.Tombstone == nil:
			t.Errorf("after the recovery %s's copy reads %+v (found %t), want written back to its prior or tombstoned", sid, c, ok)
		case restored.Prior != nil && !craSameTombstone(*c.Tombstone, *restored.Prior):
			t.Errorf("after the recovery %s's copy reads %+v, want written back to its prior %+v", sid, c, *restored.Prior)
		case restored.Prior == nil && (c.Tombstone.Case != native.MarkEndCaseA || c.Tombstone.N != 1):
			t.Errorf("after the recovery %s's copy reads %+v, want the tombstone of its mark ended (a) at N 1", sid, c)
		}
	}
	craRequireStaysDeleted(t, r, withPrior, bare)
	if late, _, _ := r.MarkAnswered(t, bare, 1, 1); late.Ended == nil || late.Ended.Case != native.MarkEndCaseA || late.Ended.N != 1 {
		t.Errorf("after the recovery the late mark of %s's binding at its N is answered %+v, want ended (a) at N 1: it stays ended", bare, late.MarkAnswer)
	}
}

// marks-v-copy (15), CR14, a forced recovery of both buckets: both buckets are recovered from their
// streams as they stood while M5 stood and another mark's copy create had landed and its record
// create had not, losing M5's later end, its record delete and its tombstone, and the other mark's
// record create. Pass: M5's record comes back and O1's republished end (the owner's stand-in, at the
// restore wake) ends it again; the mark whose record was lost comes back standing; no tombstone is
// written.
func TestMarksVCopy15CR14(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	const m5, lost = "ses_cr14_m5", "ses_cr14_lost"
	r.RegisteredContext(t, m5, 1)
	r.RegisteredContext(t, lost, 1)
	r.MarkApplied(t, m5, 1, 1)
	put := writes.HoldRecordWrite(lost)
	t.Cleanup(put.Release)
	r.Mark(t, lost, 1, 1)
	lostMark := craHeldCopy(t, r, put, lost, 1)
	marksAt := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	fanoutAt := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	put.Release()
	r.AwaitRecordOf(t, "the held record create of "+lost+" to land", lost, func(rec native.MarkRecord, ok bool) bool { return ok })
	craOwnerEnded(t, r, m5, native.MarkEndCaseA, 1, 1)

	f.Stop(t)
	fanouttest.RestoreMarks(t, r.Ops, marksAt, fanouttest.RestoreMarksOptions{})
	r.RestoreFanout(t, fanoutAt)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	craAwaitRestoreWake(t, r, nativeaccounts.RigOwner, r.StreamIdentity(t, "KV_"+native.MarksBucket))
	if rec, _, ok := r.RecordAt(t, lost); !ok || !SameMark(rec, lostMark) || rec.Ended != nil {
		t.Errorf("after the recovery %s reads %+v (found %t), want the mark whose record was lost written forward standing, %+v", lost, rec, ok, lostMark)
	}
	r.AwaitRecordOf(t, "O1's republished end (a) to end "+m5+" again", m5, craEndedBy(native.MarkEndCaseA, 1))
	for _, sid := range []string{m5, lost} {
		if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Tombstone != nil || c.Record == nil {
			t.Errorf("after the recovery %s's copy reads %+v (found %t), want its record's copy and no tombstone", sid, c, ok)
		}
	}
}

// craAwaitRestoreWake waits until owner's lane holds the restore wake naming marks as
// envoy_session_marks' identity, and answers its stored time.
func craAwaitRestoreWake(t *testing.T, r *Rig, owner, marks string) time.Time {
	t.Helper()
	return testwait.Until(t, owner+"'s lane to hold the restore wake naming envoy_session_marks' identity "+marks, func() (time.Time, bool) {
		for _, m := range r.RestoreWakesOf(t, owner) {
			if m.MarksRestored.Bucket == native.MarksBucket && m.MarksRestored.StreamID == marks {
				return m.Time, true
			}
		}
		return time.Time{}, false
	})
}
