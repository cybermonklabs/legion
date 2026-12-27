package marks_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var reconciledAt = t0.Add(30 * time.Hour)

func reconcileIn(changed string, rec *native.MarkRecord, c *native.MarkCopy) marks.ReconcileInput {
	return marks.ReconcileInput{Record: rec, Copy: c, Changed: changed, Term: thisTerm, At: reconciledAt}
}

func heldUnder(in marks.ReconcileInput, fanoutRecord string) marks.ReconcileInput {
	in.FanoutRecord = fanoutRecord
	return in
}

func copyOf(rec native.MarkRecord) *native.MarkCopy {
	return &native.MarkCopy{Record: &rec}
}

func withTerm(rec native.MarkRecord, term native.MarkTerm) native.MarkRecord {
	rec.Term = term
	return rec
}

// markPending is the written-back form of rec's mark.
func markPending(rec native.MarkRecord) native.MarkPending {
	return native.MarkPending{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, N: rec.N, PublicationID: rec.PublicationID, Lane: rec.Lane, Source: rec.Source, MarkedAt: rec.MarkedAt}
}

// landedBy is the end a forward write of rec lands: rec's end, of its owner and binding, at the
// position it applied.
func landedBy(rec native.MarkRecord) *marks.LandedEnd {
	return &marks.LandedEnd{Owner: rec.Owner, BindingGeneration: rec.BindingGeneration, Case: rec.Ended.Case, N: rec.Ended.N, At: rec.Ended.Applied}
}

type reconcileRow struct {
	name string
	in   marks.ReconcileInput
	want marks.ReconcileAction
}

func runReconcileRows(t *testing.T, rows []reconcileRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got := marks.Reconcile(row.in)
			same(t, "Reconcile", got, row.want)
			if got.Forward != nil {
				mustEncode(t, "the forward write", *got.Forward)
			}
			if got.Copy != nil {
				if _, err := native.EncodeMarkCopy(*got.Copy); err != nil {
					t.Errorf("the copy does not encode: %v", err)
				}
			}
		})
	}
}

func TestTheReconcileDecisionTable(t *testing.T) {
	t.Parallel()
	const plain = ""
	marksAlone, fanoutAlone, both := native.MarkHeldChangeMarks, native.MarkHeldChangeFanout, native.MarkHeldChangeBoth
	std := standing(owner, 2, 5, 4)
	raise := standing(owner, 2, 6, 5)
	endedA := endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseA, 5, endedTime)
	retake := withPriorEnds(standing(owner, 2, 6, 5), endedAsEntry(endedA))
	endedCopy := endedBy(standing(owner, 2, 5, 5), native.MarkEndCaseA, 5, endedTime)
	endedC := endedBy(standing(owner, 2, 5, 5), native.MarkEndCaseC, 5, endedTime)
	endedBOverA := endedBy(standing(owner, 2, 5, 5), native.MarkEndCaseB, 5, endedTime)
	create := standing(owner, 2, 1, 1)
	priorTs := tombstoneOf(standing(owner, 1, 3, 4), native.MarkEndCaseB)
	overPrior := standing(owner, 2, 1, 6)
	newerTs := tombstoneOf(standing(owner, 1, 9, 6), native.MarkEndCaseC)
	laterCreate := standing(owner, 2, 1, 2)
	pendingOnly := &native.MarkCopy{Pending: new(markPending(create)), Version: 1, Term: earlier}
	pendingAt3 := &native.MarkCopy{Pending: new(markPending(standing(owner, 2, 3, 2))), Version: 2, Term: earlier}

	current := native.MarkTerm{Counter: 5, StreamID: thisTerm.StreamID}
	oldIdentity := native.MarkTerm{Counter: 9, StreamID: "FANOUTold"}
	tieCopy := withTerm(standing(owner, 2, 6, 5), current)
	tieRecord := withTerm(standing(owner, 2, 5, 5), oldIdentity)
	lowCounter := withTerm(standing(owner, 2, 5, 5), native.MarkTerm{Counter: 3, StreamID: thisTerm.StreamID})

	endedForward := endedBy(std, native.MarkEndCaseA, 5, endedTime)
	endedForward.Version, endedForward.Term = endedCopy.Version+1, thisTerm
	otherBindingEnded := endedBy(standing(owner, 3, 1, 5), native.MarkEndCaseB, 1, endedTime)

	tombstoneAs := func(rec native.MarkRecord, endCase string) *native.MarkCopy {
		return &native.MarkCopy{Tombstone: &native.MarkTombstone{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, Case: endCase, N: rec.N, DeletedAt: reconciledAt, Version: rec.Version + 1, Term: thisTerm}}
	}
	writtenBack := func(rec native.MarkRecord, from native.MarkRecord) marks.ReconcileAction {
		p := markPending(from)
		return marks.ReconcileAction{Copy: &native.MarkCopy{Record: &rec, Pending: &p}, Pending: &p}
	}

	runReconcileRows(t, []reconcileRow{
		{"a plain start: a copy and its record of one write settle", reconcileIn(plain, &std, copyOf(std)), marks.ReconcileAction{}},
		{"a plain start: a copy that an earlier process flagged restored settles with its record as any copy does", reconcileIn(plain, &std, &native.MarkCopy{Record: &std, Restored: "MARKS1"}), marks.ReconcileAction{}},
		{"a plain start: a record newer than its copy rewrites the copy", reconcileIn(plain, &raise, copyOf(std)), marks.ReconcileAction{Copy: copyOf(raise)}},
		{"a plain start: a record with no copy gets its copy", reconcileIn(plain, &std, nil), marks.ReconcileAction{Copy: copyOf(std)}},
		{"a plain start: a copy of this owner's term is skipped and counts settled", reconcileIn(plain, &std, copyOf(withTerm(raise, thisTerm))), marks.ReconcileAction{}},
		{"a plain start: an earlier-term raise newer than its record is written back from the record with pending", reconcileIn(plain, &std, copyOf(raise)), writtenBack(std, raise)},
		{"a plain start: an earlier-term retake that the replay answered with no write is written back with pending", reconcileIn(plain, &endedA, copyOf(retake)), writtenBack(endedA, retake)},
		{"a plain start: an earlier-term create with no prior leaves a key that holds only pending", reconcileIn(plain, nil, copyOf(create)),
			marks.ReconcileAction{Copy: &native.MarkCopy{Pending: new(markPending(create)), Version: 1, Term: thisTerm}, Pending: new(markPending(create))}},
		{"a plain start: an earlier-term create over an older tombstone is written back to it, holding pending", reconcileIn(plain, nil, &native.MarkCopy{Record: &overPrior, Prior: &priorTs}),
			marks.ReconcileAction{Copy: &native.MarkCopy{Tombstone: &priorTs, Pending: new(markPending(overPrior))}, Pending: new(markPending(overPrior))}},
		{"a plain start: an earlier-term copy that holds an end its record lacks is written forward, and that end is answered once it lands", reconcileIn(plain, &std, copyOf(endedCopy)), marks.ReconcileAction{Forward: &endedCopy, Landed: landedBy(endedCopy)}},
		{"a plain start: an earlier-term copy that holds an end (c) its record lacks is written forward, and that end is answered once it lands", reconcileIn(plain, &std, copyOf(endedC)), marks.ReconcileAction{Forward: &endedC, Landed: landedBy(endedC)}},
		{"a plain start: an earlier-term copy that holds an end (b) over its record's end (a) is written forward, and the (b) is answered once it lands", reconcileIn(plain, &endedA, copyOf(endedBOverA)), marks.ReconcileAction{Forward: &endedBOverA, Landed: landedBy(endedBOverA)}},
		{"a plain start: an earlier-term tombstone newer than its record deletes it", reconcileIn(plain, &std, &native.MarkCopy{Tombstone: &newerTs}), marks.ReconcileAction{DeleteRecord: true}},

		{"CR3: a tie of a copy under the current identity over a record under an earlier one rewrites the record", reconcileIn(plain, &tieRecord, copyOf(tieCopy)), marks.ReconcileAction{Forward: &tieCopy}},
		{"CR3: a tie of a record under the current identity over a copy under an earlier one rewrites the copy", reconcileIn(plain, &tieCopy, copyOf(tieRecord)), marks.ReconcileAction{Copy: copyOf(tieCopy)}},
		{"CR3: a tie within one identity: the copy's higher counter rewrites the record", reconcileIn(plain, &lowCounter, copyOf(tieCopy)), marks.ReconcileAction{Forward: &tieCopy}},
		{"CR3: a tie within one identity: the record's higher counter rewrites the copy", reconcileIn(plain, &tieCopy, copyOf(lowCounter)), marks.ReconcileAction{Copy: copyOf(tieCopy)}},

		{"envoy_session_marks alone: a copy newer than its record is written forward", reconcileIn(marksAlone, &std, copyOf(raise)), marks.ReconcileAction{Forward: &raise}},
		{"envoy_session_marks alone: a copy of this owner's term newer than its record is written forward", reconcileIn(marksAlone, &std, copyOf(withTerm(raise, thisTerm))), marks.ReconcileAction{Forward: new(withTerm(raise, thisTerm))}},
		{"CR15: envoy_session_marks alone: a live copy with no record, holding prior, is taken as applied and lost and written forward", reconcileIn(marksAlone, nil, &native.MarkCopy{Record: &overPrior, Prior: &priorTs}), marks.ReconcileAction{Forward: &overPrior}},
		{"CR19: envoy_session_marks alone: a record with neither copy nor tombstone is deleted", reconcileIn(marksAlone, &std, nil), marks.ReconcileAction{DeleteRecord: true}},
		{"envoy_session_marks alone: a tombstone newer than its record deletes it", reconcileIn(marksAlone, &std, &native.MarkCopy{Tombstone: &newerTs}), marks.ReconcileAction{DeleteRecord: true}},
		{"envoy_session_marks alone: a record newer than its copy rewrites the copy", reconcileIn(marksAlone, &raise, copyOf(std)), marks.ReconcileAction{Copy: copyOf(raise)}},

		{"CR12: envoy_fanout alone: a copy newer than its record is rebuilt from the record, nothing forward", reconcileIn(fanoutAlone, &std, copyOf(raise)), marks.ReconcileAction{Copy: copyOf(std)}},
		{"CR11: envoy_fanout alone: a restored tombstone newer than its record rewrites the copy and keeps the record", reconcileIn(fanoutAlone, &laterCreate, &native.MarkCopy{Tombstone: &newerTs}), marks.ReconcileAction{Copy: copyOf(laterCreate)}},
		{"CR11: envoy_fanout alone: a record with no copy gets its copy and is not deleted", reconcileIn(fanoutAlone, &std, nil), marks.ReconcileAction{Copy: copyOf(std)}},
		{"CR11: envoy_fanout alone: a newer copy holding an end its record lacks writes that end forward and nothing else, and answers it once it lands", reconcileIn(fanoutAlone, &std, copyOf(endedCopy)), marks.ReconcileAction{Forward: &endedForward, Copy: copyOf(endedForward), Landed: landedBy(endedForward)}},
		{"envoy_fanout alone: a newer copy of another binding's ended mark is rebuilt from the record, nothing forward", reconcileIn(fanoutAlone, &std, copyOf(otherBindingEnded)), marks.ReconcileAction{Copy: copyOf(std)}},
		{"CR10: envoy_fanout alone: a copy holding prior with no record is written back to prior", reconcileIn(fanoutAlone, nil, &native.MarkCopy{Record: &overPrior, Prior: &priorTs}), marks.ReconcileAction{Copy: &native.MarkCopy{Tombstone: &priorTs}}},
		{"CR10: envoy_fanout alone: an ended copy with no prior and no record becomes a tombstone of its own case", reconcileIn(fanoutAlone, nil, copyOf(endedCopy)), marks.ReconcileAction{Copy: tombstoneAs(endedCopy, native.MarkEndCaseA)}},
		{"CR10: envoy_fanout alone: a standing copy with no prior and no record becomes a tombstone of case (b)", reconcileIn(fanoutAlone, nil, copyOf(std)), marks.ReconcileAction{Copy: tombstoneAs(std, native.MarkEndCaseB)}},
		{"envoy_fanout alone: a copy of this owner's term newer than its record is rebuilt from the record", reconcileIn(fanoutAlone, &std, copyOf(withTerm(raise, thisTerm))), marks.ReconcileAction{Copy: copyOf(std)}},

		{"CR14: both: a live copy with no record is written forward, not tombstoned", reconcileIn(both, nil, copyOf(std)), marks.ReconcileAction{Forward: &std}},
		{"CR18: both: a record with no copy gets its copy and is not deleted", reconcileIn(both, &std, nil), marks.ReconcileAction{Copy: copyOf(std)}},
		{"both: a tombstone newer than its record deletes it", reconcileIn(both, &std, &native.MarkCopy{Tombstone: &newerTs}), marks.ReconcileAction{DeleteRecord: true}},

		{"CR39: a key that holds only pending under a new envoy_session_marks: nothing forward, the view pending again", reconcileIn(marksAlone, nil, pendingOnly), marks.ReconcileAction{Pending: new(markPending(create))}},
		{"CR39: a key that holds only pending under a new envoy_fanout alone: no tombstone, the view pending again", reconcileIn(fanoutAlone, nil, pendingOnly), marks.ReconcileAction{Pending: new(markPending(create))}},
		{"CR39: a key that holds only pending after both: nothing forward, the view pending again", reconcileIn(both, nil, pendingOnly), marks.ReconcileAction{Pending: new(markPending(create))}},
		{"a key that holds only pending at a plain start sets the view pending again", reconcileIn(plain, nil, pendingOnly), marks.ReconcileAction{Pending: new(markPending(create))}},
		{"CR40: a key that holds only pending beside a record of its N is settled: the copy from the record, the view not pending", reconcileIn(plain, &create, pendingOnly), marks.ReconcileAction{Copy: copyOf(create)}},
		{"CR40: a key that holds only pending beside a record of a later N of its owner is settled", reconcileIn(plain, new(standing(owner, 2, 3, 2)), pendingOnly), marks.ReconcileAction{Copy: copyOf(standing(owner, 2, 3, 2))}},
		{"CR19: envoy_session_marks alone: a record beside a key that holds only pending is settled by its N, not deleted", reconcileIn(marksAlone, &create, pendingOnly), marks.ReconcileAction{Copy: copyOf(create)}},
		{"envoy_session_marks alone: a record of an earlier N beside a key that holds only pending is not deleted: its copy keeps pending", reconcileIn(marksAlone, &create, pendingAt3),
			marks.ReconcileAction{Copy: &native.MarkCopy{Record: &create, Pending: pendingAt3.Pending}, Pending: pendingAt3.Pending}},
		{"both: a record of an earlier N beside a key that holds only pending keeps pending in its copy", reconcileIn(both, &create, pendingAt3),
			marks.ReconcileAction{Copy: &native.MarkCopy{Record: &create, Pending: pendingAt3.Pending}, Pending: pendingAt3.Pending}},
		{"CR41: a raise written back from its record, no newer than it, sets the view pending again", reconcileIn(plain, &std, &native.MarkCopy{Record: &std, Pending: new(markPending(raise))}), marks.ReconcileAction{Pending: new(markPending(raise))}},
		{"a tombstone that holds pending beside a record of its N is settled", reconcileIn(plain, &overPrior, &native.MarkCopy{Tombstone: &priorTs, Pending: new(markPending(overPrior))}), marks.ReconcileAction{Copy: copyOf(overPrior)}},

		{"CR21: a held session's settle: fanout_record absent, a live copy and no prior: a tombstone and nothing forward", heldUnder(reconcileIn(both, nil, copyOf(endedCopy)), native.MarkFanoutRecordAbsent), marks.ReconcileAction{Copy: tombstoneAs(endedCopy, native.MarkEndCaseA)}},
		{"CR21: a held session's settle: fanout_record found, a tombstone above the record's version: the record stands, its copy rewritten", heldUnder(reconcileIn(both, &laterCreate, &native.MarkCopy{Tombstone: &newerTs}), native.MarkFanoutRecordFound), marks.ReconcileAction{Copy: copyOf(laterCreate)}},
		{"CR21: a held session's settle: fanout_record unread, a tombstone above the record's version: decided by the union alone", heldUnder(reconcileIn(both, &laterCreate, &native.MarkCopy{Tombstone: &newerTs}), native.MarkFanoutRecordUnread), marks.ReconcileAction{DeleteRecord: true}},
		{"CR21: a held session's settle: fanout_record unread, a live copy and no record: written forward by the union alone, its end answered once it lands", heldUnder(reconcileIn(both, nil, copyOf(endedCopy)), native.MarkFanoutRecordUnread), marks.ReconcileAction{Forward: &endedCopy, Landed: landedBy(endedCopy)}},
	})
}

// An end that the reconcile's forward write lands, from a copy holding an end its record lacks, is
// answered as the partition's own write of that end answers it, with the same id: the answer ApplyEnd
// gives that end, and the id inputs the partition's write path gives it, an end (c) or (m) from the
// ended mark's binding generation and a keyed end from its key's place.
func TestAForwardWriteAnswersTheEndItLands(t *testing.T) {
	t.Parallel()
	std := standing(owner, 2, 5, 4)
	place := func(key string) marks.EndKeyPlace {
		return marks.EndKeyPlace{Subject: "$KV." + native.EndsBucket + "." + key, Seq: endAt.Seq, StreamID: endAt.StreamID}
	}
	for _, row := range []struct {
		name string
		src  marks.EndSource
		key  string
		id   marks.AnswerEnd
	}{
		{"an end (c)", marks.OwnRetirement{}, "", marks.UnkeyedEnd{Case: marks.UnkeyedC, BindingGeneration: 2}},
		{"an end (m)", marks.Retire{}, "", marks.UnkeyedEnd{Case: marks.UnkeyedM, BindingGeneration: 2}},
		{"an owner's end (a)", ownerKey(native.MarkEndCaseA, 2, 5), ownerKeyName, marks.KeyedEnd{Case: marks.KeyedA, Place: place(ownerKeyName)}},
		{"an operator's end (b)", opKey(native.MarkEndCaseB, 2, 5), opKeyName, marks.KeyedEnd{Case: marks.KeyedB, Place: place(opKeyName)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			act, ok := marks.ApplyEnd(marks.Record{MarkRecord: std}, endIn(row.src)).(marks.EndAct)
			if !ok || act.Write == nil || act.Answer == nil {
				t.Fatalf("the partition's write of the end = %#v, want a write and an answer", act)
			}
			refused := withTerm(*act.Write, earlier)
			got := marks.Reconcile(reconcileIn("", &std, copyOf(refused)))
			if got.Forward == nil || got.Landed == nil {
				t.Fatalf("a plain start over the refused end's copy = %#v, want the end written forward and landed", got)
			}
			wantKeys := []string(nil)
			if row.key != "" {
				wantKeys = []string{ownerKeyName, opKeyName}
			}
			same(t, "the keys the end may stand at", got.Landed.Keys(session), wantKeys)
			answer, end := got.Landed.Answer(session, row.key)
			same(t, "the answer", answer, *act.Answer)
			same(t, "the answer's id inputs", end, row.id)
		})
	}
}

// Rule (1) of the spec's Decision 4: after a change of both stores a restored standing record with
// no copy gets a copy from itself, and the ordinary end (c) check alone (EndCDue) ends it, from its
// contexts' heads.
func TestDecisionFourEndsARecordWithNoLiveContext(t *testing.T) {
	t.Parallel()
	std := standing(owner, 2, 5, 4)
	same(t, "the reconcile of a restored standing record", marks.Reconcile(reconcileIn(native.MarkHeldChangeBoth, &std, nil)), marks.ReconcileAction{Copy: copyOf(std)})
	for _, retired := range []struct {
		name string
		life marks.HeadLife
	}{{"own-retired heads", marks.HeadLifeOf(ownRetired)}, {"own-retired heads that keep Lost", marks.HeadLifeOf(keptLost)}} {
		own, other := retired.life, marks.HeadLifeOf(requested)
		for _, row := range []struct {
			name  string
			heads []marks.HeadState
			endC  bool
		}{
			{"a record whose binding's contexts all retired ends by (c)", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, own)}, true},
			{"a record with a live context of its binding stands", []marks.HeadState{head("c1", owner, 2, 40, own), head("c2", owner, 2, 41, marks.Live)}, false},
			{"a record of whose binding no context exists, beside a live generation-0 context, stands", []marks.HeadState{head("c1", owner, 0, 40, marks.Live)}, false},
			{"a record of whose binding no context exists and whose generation-0 contexts all retired ends by (c)", []marks.HeadState{head("c1", owner, 0, 40, own), head("c2", owner, 0, 41, own)}, true},
			{"a record of whose binding and of generation 0 no context exists stands", nil, false},
			{"a record whose binding's contexts an end (b)'s requests retired before the loss stands", []marks.HeadState{head("c1", owner, 2, 40, other), head("c2", owner, 2, 41, other)}, false},
			{"a record whose mark applied after its binding's contexts all retired by their own retirement ends by (c)", []marks.HeadState{head("c1", owner, 2, 3, own), head("c2", owner, 1, 90, marks.Live)}, true},
			{"a record whose binding's contexts retired for absence before it applied stands", []marks.HeadState{head("c1", owner, 2, 3, other), head("c2", owner, 1, 90, marks.Live)}, false},
		} {
			if got := marks.EndCDue(std.Owner, std.BindingGeneration, row.heads, false); got != row.endC {
				t.Errorf("%s: %s: EndCDue of the restored record = %t, want %t", retired.name, row.name, got, row.endC)
			}
		}
	}
	if marks.EndCDue(std.Owner, std.BindingGeneration, []marks.HeadState{head("c1", owner, 2, 40, marks.RetiredOwn)}, true) {
		t.Error("a restored record whose session holds an unattributed head is due an end (c), want it to stand")
	}
	ended := endedBy(std, native.MarkEndCaseA, 5, endedTime)
	same(t, "a restored ended record is copied as it ended", marks.Reconcile(reconcileIn(native.MarkHeldChangeBoth, &ended, nil)), marks.ReconcileAction{Copy: copyOf(ended)})

	// The owner's re-put of the intent that the end (c) ended is answered ended.
	act, ok := marks.ApplyEnd(marks.Record{MarkRecord: std}, endIn(marks.OwnRetirement{})).(marks.EndAct)
	if !ok || act.Write == nil {
		t.Fatalf("the end (c) of the restored record = %#v, want a write", act)
	}
	got := marks.ApplyMark(marks.Record{MarkRecord: *act.Write}, mark(source(owner, 2, 5), authorities(decoded(owner, 1, "INFRA")), marks.NoEndKey{}))
	same(t, "the owner's re-put after the end (c)", got, marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseC, N: 5}})
}

func TestTheHeldChangeIsTheUnionOfBothChanges(t *testing.T) {
	t.Parallel()
	ids := func(m, f string) native.MarkIdentities { return native.MarkIdentities{Marks: m, Fanout: f} }
	for _, row := range []struct {
		name    string
		earlier native.MarkHeld
		now     native.MarkHeld
		want    native.MarkHeld
	}{
		{"a change of envoy_fanout alone, then of envoy_session_marks",
			native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordAbsent, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS1", "FANOUT2")},
			native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: ids("MARKS1", "FANOUT2"), After: ids("MARKS2", "FANOUT2")},
			native.MarkHeld{Changed: native.MarkHeldChangeBoth, FanoutRecord: native.MarkFanoutRecordAbsent, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS2", "FANOUT2")}},
		{"a change of envoy_session_marks, then of envoy_fanout alone",
			native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS2", "FANOUT1")},
			native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordFound, Before: ids("MARKS2", "FANOUT1"), After: ids("MARKS2", "FANOUT2")},
			native.MarkHeld{Changed: native.MarkHeldChangeBoth, FanoutRecord: native.MarkFanoutRecordFound, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS2", "FANOUT2")}},
		{"envoy_session_marks twice",
			native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS2", "FANOUT1")},
			native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: ids("MARKS2", "FANOUT1"), After: ids("MARKS3", "FANOUT1")},
			native.MarkHeld{Changed: native.MarkHeldChangeMarks, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS3", "FANOUT1")}},
		{"envoy_fanout twice keeps the earlier change's fanout_record",
			native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordFound, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS1", "FANOUT2")},
			native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordAbsent, Before: ids("MARKS1", "FANOUT2"), After: ids("MARKS1", "FANOUT3")},
			native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordFound, Before: ids("MARKS1", "FANOUT1"), After: ids("MARKS1", "FANOUT3")}},
	} {
		got := marks.UnionHeldChange(row.earlier, row.now)
		same(t, row.name, got, row.want)
		if _, err := native.EncodeMarkHeld(got); err != nil {
			t.Errorf("%s: the union does not encode: %v", row.name, err)
		}
	}
}
