//go:build natslive

package markcheck

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// marks-v-copy (15), CR74, a create's prior over a live copy: a create replayed over a deposed
// owner's live create copy whose record put has not landed, refused full. The deposed owner's create
// of binding 2 replaced binding 1's tombstone and its record put is held in transit; the new owner
// takes the partition over and, with envoy_session_marks filled meanwhile, replays that create before
// its takeover's reconcile settles the copy. Pass: the copy key goes back to binding 1's tombstone,
// and a later binding-1 mark at or below its N is answered ended.
func TestMarksVCopy15CR74(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	const sid = "ses_cr74"
	tomb := craOlderTombstone(1, 3, 4)
	r.PutMarkCopy(t, sid, native.MarkCopy{Tombstone: &tomb})
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	r.RegisteredContext(t, sid, 2)

	put := a.Proxy.Withhold("$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, "")
	id, _ := r.Mark(t, sid, 2, 1)
	testwait.Receive(t, "the deposed create's record put of "+sid+" to be held in transit", put.Held())
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Record == nil || c.Record.BindingGeneration != 2 || c.Prior == nil || !craSameTombstone(*c.Prior, tomb) {
		t.Fatalf("with its record put held, the deposed create's copy of %s reads %+v (found %t), want the create of binding 2 holding binding 1's tombstone as its prior", sid, c, ok)
	}

	settle, replay := NewSessionGate(sid), NewSessionGate(sid)
	t.Cleanup(settle.Release)
	t.Cleanup(replay.Release)
	b := r.StartFanout(t, 1, r.HookedFanoutOptions("fanout-b", CopyHooks{Marks: scan.MarksHooks{BeforeReconcileSession: settle.Wait, BeforeMarkDecision: replay.Wait}}))
	r.TakeOver(t, a, b, 0)
	a.Crash(t, put.Release)
	testwait.Receive(t, "the takeover's reconcile to hold "+sid+" before it settles the live copy", settle.Reached(sid))
	testwait.Receive(t, "the new owner's replay of the deposed create to reach its decision", replay.Reached(sid))
	filler := r.FillMarks(t)
	replay.Release()
	if answer := r.AwaitAnswer(t, sid, id); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the new owner's replay of the deposed create is answered %+v, want refused: full", answer.MarkAnswer)
	}
	back := r.AwaitCopy(t, "the refused create's copy of "+sid+" to be written back", sid, func(c native.MarkCopy, ok bool) bool {
		return !ok || c.Record == nil
	})
	if back.Tombstone == nil || !craSameTombstone(*back.Tombstone, tomb) || back.Pending != nil {
		t.Errorf("after the refusal %s's copy reads %+v, want binding 1's tombstone %+v standing again", sid, back, tomb)
	}

	r.FreeMarks(t, filler)
	settle.Release()
	late, _, _ := r.MarkAnswered(t, sid, 1, 2)
	if late.Ended == nil || late.Ended.Case != native.MarkEndCaseA || late.Ended.N != 3 {
		t.Errorf("the later mark of binding 1 at N 2 is answered %+v, want ended with case a at N 3, binding 1's tombstone", late.MarkAnswer)
	}
	if rec, _, ok := r.RecordAt(t, sid); ok {
		t.Errorf("%s's record reads %+v, want none: neither the refused create nor the later mark writes one", sid, rec)
	}
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Tombstone == nil || !craSameTombstone(*c.Tombstone, tomb) {
		t.Errorf("after the later mark %s's copy reads %+v (found %t), want binding 1's tombstone", sid, c, ok)
	}
}

// marks-v-copy (15), CR75, a restore of envoy_fanout after a repair of envoy_session_marks from the
// same backup B: B catches a session's ended record before fan-out deletes it, another session's
// tombstone before fan-out removes it at its keep and that session's later create, which takes no
// version from it, and a refused raise between its copy and its write-back; repair
// envoy_session_marks from B and let the reconcile end, then restore envoy_fanout from the same B.
// Pass: the repair's reconcile writes fanout-identity under the repaired identity of
// envoy_session_marks, and the restore's reconcile runs as for a new identity of envoy_fanout alone:
// the deleted record stays deleted, with its tombstone written; the restored tombstone does not
// delete the other session's later standing record; the refused raise is not written forward; no
// restore wake is stored.
func TestMarksVCopy15CR75(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{MarksMaxBytes: 64 << 10})
	const deleted, recreated, refused = "ses_cr75_deleted", "ses_cr75_recreated", "ses_cr75_refused"
	removed := craOlderTombstone(1, 1, 4)
	r.PutMarkCopy(t, recreated, native.MarkCopy{Tombstone: &removed})
	writes := fanouttest.NewMarkHooks()
	purge := NewSessionGate(recreated)
	t.Cleanup(purge.Release)
	opts := r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes, Marks: scan.MarksHooks{BeforeTombstonePurge: purge.Wait}})
	opts.Marks.TombstoneKeep = r.AtScale(t, craTombstoneKeep)
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	r.RegisteredContext(t, deleted, 1)
	r.RegisteredContext(t, refused, 1)
	r.RegisteredContext(t, recreated, 2)
	r.MarkApplied(t, deleted, 1, 1)
	craOwnerEnded(t, r, deleted, native.MarkEndCaseA, 1, 1)
	r.MarkApplied(t, refused, 1, 1)
	held, _, _ := r.RecordAt(t, refused)
	testwait.Receive(t, "fan-out to read "+recreated+"'s tombstone past its keep and hold its purge", purge.Reached(recreated))

	filler := r.FillMarks(t)
	back := writes.HoldBeforeWriteBack(refused)
	t.Cleanup(back.Release)
	raise, _ := r.Mark(t, refused, 1, 2)
	testwait.Receive(t, "the refused raise's write-back to be held", back.Held())
	if c, _, _ := r.MarkCopyOf(t, refused); c.Record == nil || c.Record.N != 2 || c.Record.Version <= held.Version {
		t.Fatalf("between the refused raise's copy and its write-back %s's copy reads %+v, want the raise, newer than the record at version %d", refused, c, held.Version)
	}
	backupFanout := fanouttest.SnapshotBucket(t, r.Ops, native.FanoutBucket)
	back.Release()
	if answer := r.AwaitAnswer(t, refused, raise); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the raise of %s is answered %+v, want refused: full", refused, answer.MarkAnswer)
	}
	r.FreeMarks(t, filler)
	// B's envoy_session_marks is taken once the filler is gone, so its restore has room for
	// reconcile-gen's put; the refusal wrote nothing into that bucket meanwhile.
	backupMarks := fanouttest.SnapshotBucket(t, r.Ops, native.MarksBucket)
	purge.Release()
	r.AwaitCopy(t, "fan-out to remove "+recreated+"'s tombstone at its keep", recreated, func(_ native.MarkCopy, ok bool) bool { return !ok })
	r.MarkApplied(t, recreated, 2, 1)
	later, _, _ := r.RecordAt(t, recreated)
	if later.Version >= removed.Version {
		t.Fatalf("%s's later create reads %+v, want a version below the removed tombstone's %d: no copy key stood for it to raise", recreated, later, removed.Version)
	}
	craDeleted(t, r, deleted)

	repair := fanouttest.RestoreMarks(t, r.Ops, backupMarks, fanouttest.RestoreMarksOptions{MarksAlone: true, Proxies: []*testnats.Proxy{f.Proxy}})
	if !repair.Admitted {
		t.Fatalf("the repair of envoy_session_marks alone took the empty path, want B admitted")
	}
	repair.Lift()
	r.AwaitMarksOn(t, f)
	marks := r.StreamIdentity(t, "KV_"+native.MarksBucket)
	r.AwaitRecordOf(t, "the repair's reconcile to delete "+deleted+"'s restored record by its tombstone", deleted, func(_ native.MarkRecord, ok bool) bool { return !ok })
	if written := cr75FanoutIdentity(t, r); written.MarksStreamID != marks {
		t.Fatalf("after the repair's reconcile fanout-identity reads %+v, want it written under the repaired identity %s of envoy_session_marks", written, marks)
	}
	wakes := len(r.RestoreWakesOf(t, nativeaccounts.RigOwner))

	f.Stop(t)
	fanout := r.RestoreFanout(t, backupFanout)
	f = r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	r.AwaitReconciled(t, "the restore's reconcile to name the restored envoy_fanout and the repaired envoy_session_marks", func(m native.MarksReconciled) bool {
		return m.FanoutStreamID == fanout && m.MarksStreamID == marks
	})
	craRequireStaysDeleted(t, r, deleted)
	if c, _, ok := r.MarkCopyOf(t, deleted); !ok || c.Record != nil || c.Tombstone == nil || c.Tombstone.Case != native.MarkEndCaseA || c.Tombstone.N != 1 || c.Tombstone.BindingGeneration != 1 {
		t.Errorf("after the restore %s's copy reads %+v (found %t), want the tombstone of its mark ended (a) at N 1", deleted, c, ok)
	}
	if rec, _, ok := r.RecordAt(t, recreated); !ok || !SameMark(rec, later) || rec.Ended != nil {
		t.Errorf("after the restore %s's record reads %+v (found %t), want its later create %+v standing: the restored tombstone deletes no record", recreated, rec, ok, later)
	} else if c, _, ok := r.MarkCopyOf(t, recreated); !ok || !CopiesRecord(c, later) {
		t.Errorf("after the restore %s's copy reads %+v (found %t), want it rewritten from its later record", recreated, c, ok)
	}
	if rec, _, ok := r.RecordAt(t, refused); !ok || !SameMark(rec, held) {
		t.Errorf("after the restore %s's record reads %+v (found %t), want the record of N 1 unchanged: the refused raise B caught is not written forward", refused, rec, ok)
	} else if c, _, ok := r.MarkCopyOf(t, refused); !ok || !CopiesRecord(c, held) {
		t.Errorf("after the restore %s's copy reads %+v (found %t), want it written back from its record", refused, c, ok)
	}
	testwait.Span(t, time.Second, "a restore wake of the restore's reconcile to reach the owner's lane")
	if got := r.RestoreWakesOf(t, nativeaccounts.RigOwner); len(got) != wakes {
		t.Errorf("after the restore of envoy_fanout the owner's lane holds the restore wakes %+v, want the %d it held before: a new identity of envoy_fanout alone owes none", got, wakes)
	}
}

// cr75FanoutIdentity is fanout-identity, read at envoy_session_marks' leader.
func cr75FanoutIdentity(t *testing.T, r *Rig) native.FanoutIdentityRecord {
	t.Helper()
	msg, ok := r.MarksAt(t, native.FanoutIdentityKey)
	if !ok {
		t.Fatalf("%s reads missing", native.FanoutIdentityKey)
	}
	return decoded(t, native.FanoutIdentityKey, msg, native.DecodeFanoutIdentityRecord)
}
