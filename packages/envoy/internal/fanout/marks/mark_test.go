package marks_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var markedAt = t0.Add(5 * time.Hour)

// interimTombstoneCase is the case the core answers a late mark at a tombstone with while
// native.MarkTombstone holds no case of its own.
const interimTombstoneCase = native.MarkEndCaseB

// tombstoneOf is a tombstone of the deleted record rec, whose end was endCase. It names endCase
// where native.MarkTombstone has a Case field; where it has none, only the interim case can be
// named, and ok is false for any other.
func tombstoneOf(rec native.MarkRecord, endCase string) (ts native.MarkTombstone, ok bool) {
	ts = native.MarkTombstone{Owner: rec.Owner, Actor: rec.Actor, BindingGeneration: rec.BindingGeneration, N: rec.N, DeletedAt: endedTime.Add(96 * time.Hour), Version: rec.Version + 1, Term: earlier}
	field := reflect.ValueOf(&ts).Elem().FieldByName("Case")
	if !field.IsValid() {
		return ts, endCase == interimTombstoneCase
	}
	field.SetString(endCase)
	return ts, true
}

func mark(src native.MarkSource, heads marks.Heads, end marks.OwnerEnd) marks.MarkInput {
	return marks.MarkInput{Source: src, P: sourceAt, Term: thisTerm, MarkedAt: markedAt, MarksOn: true, Heads: heads, HeadsAt: headsAt, OwnerEnd: end, Pending: marks.NotPending{}}
}

func pendingOf(src native.MarkSource) native.MarkPending {
	return native.MarkPending{Owner: src.Owner, Actor: src.Actor, BindingGeneration: src.BindingGeneration, N: src.N, PublicationID: src.PublicationID, Lane: native.OwnerWakePrefix + src.Owner, Source: sourceAt, MarkedAt: markedAt}
}

// applied is the record a mark of src writes at version over prior ends.
func applied(src native.MarkSource, vis *native.Visibility, version uint64, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: src.Owner, Actor: src.Actor, BindingGeneration: src.BindingGeneration, N: src.N, PublicationID: src.PublicationID,
		Lane: native.OwnerWakePrefix + src.Owner, Source: sourceAt, MarkedAt: markedAt, Host: src.Host, Title: src.Title,
		StoredVisibility: vis, PriorEnds: prior, Version: version, Term: thisTerm,
	}
}

// fromPending is the record the written-back mark p writes at version, ended by endCase at n.
func fromPending(p native.MarkPending, endCase string, n, version uint64, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: p.Owner, Actor: p.Actor, BindingGeneration: p.BindingGeneration, N: p.N, PublicationID: p.PublicationID,
		Lane: p.Lane, Source: p.Source, MarkedAt: p.MarkedAt, PriorEnds: prior, Version: version, Term: thisTerm,
		Ended: &native.MarkEnded{Case: endCase, N: n, Applied: sourceAt, At: markedAt, Snapshot: headsAt},
	}
}

func endedAsEntry(rec native.MarkRecord) native.MarkPriorEnd {
	return native.MarkPriorEnd{Owner: rec.Owner, BindingGeneration: rec.BindingGeneration, Case: rec.Ended.Case, N: rec.Ended.N, Snapshot: rec.Ended.Snapshot, At: rec.Ended.At}
}

func endedM(rec native.MarkRecord) native.MarkRecord {
	rec.Ended = &native.MarkEnded{Case: native.MarkEndCaseM, N: rec.N, Applied: sourceAt, At: markedAt, Snapshot: headsAt}
	rec.Version++
	rec.Term = thisTerm
	return rec
}

func ownerEnd(kind string, binding, n uint64) marks.EndKey {
	return marks.EndKey{MarkEnd: native.MarkEnd{Kind: kind, N: n, Actor: "actor-" + owner, BindingGeneration: binding}}
}

func writtenOf(d marks.MarkDecision) (native.MarkRecord, bool) {
	switch w := d.(type) {
	case marks.Create:
		return w.Write, true
	case marks.Retake:
		return w.Write, true
	case marks.Raise:
		return w.Write, true
	case marks.Take:
		return w.Write, true
	case marks.EndMThenRefuse:
		return w.Write, true
	case marks.WriteEndedM:
		return w.Write, true
	case marks.WritePendingEnd:
		return w.Write, true
	}
	return native.MarkRecord{}, false
}

type markRow struct {
	name string
	cur  marks.Current
	in   marks.MarkInput
	want marks.MarkDecision
	skip string
}

func withPending(in marks.MarkInput, p marks.Pending) marks.MarkInput {
	in.Pending = p
	return in
}

func off(in marks.MarkInput) marks.MarkInput {
	in.MarksOn = false
	return in
}

func TestApplyMarkTable(t *testing.T) {
	t.Parallel()
	matching := authorities(decoded(owner, 2, "INFRA"))
	none := marks.NoEndKey{}

	std := standing(owner, 2, 5, 4)
	stdRec := marks.Record{MarkRecord: std}
	endedA := endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseA, 5, endedTime)
	endedRec := marks.Record{MarkRecord: endedA}
	older := standing(owner, 1, 9, 4)
	olderRec := marks.Record{MarkRecord: withPriorEnds(older, priorEnd(owner, 1, native.MarkEndCaseA, 3, t0))}
	newerEnded := marks.Record{MarkRecord: endedBy(standing(owner, 3, 2, 6), native.MarkEndCaseC, 2, endedTime)}
	keptEntry := marks.Record{MarkRecord: withPriorEnds(endedBy(standing(owner, 1, 2, 8), native.MarkEndCaseA, 2, endedTime), priorEnd(owner, 3, native.MarkEndCaseB, 1, t0))}
	deleted := endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseA, 5, endedTime)

	rows := []markRow{
		{name: "marks off refuses off first", cur: stdRec, in: off(mark(source(owner, 2, 6), marks.NoLiveHeadConfirmed{}, marks.EndKeyNotRead{})), want: marks.RefuseOff{}},
		{name: "an owner token not in ENVOY_FANOUT_OWNER_LANES refused off", cur: marks.NoRecord{}, in: off(mark(source(other, 2, 1), marks.HeadsNotRead{}, marks.EndKeyNotRead{})), want: marks.RefuseOff{}},
		{name: "a create with no read asks for both", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), marks.HeadsNotRead{}, marks.EndKeyNotRead{}), want: marks.NeedReads{What: marks.ReadBoth}},
		{name: "a create with its end key read asks for the heads", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), marks.HeadsNotRead{}, none), want: marks.NeedReads{What: marks.ReadHeads}},
		{name: "a create with its heads read asks for the end key", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), matching, marks.EndKeyNotRead{}), want: marks.NeedReads{What: marks.ReadOwnerEnd}},
		{name: "a retry with no heads read asks for the heads alone", cur: stdRec, in: mark(source(owner, 2, 5), marks.HeadsNotRead{}, marks.EndKeyNotRead{}), want: marks.NeedReads{What: marks.ReadHeads}},
		{name: "an empty authorities list is no listing", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(), none), want: marks.NeedReads{What: marks.ReadHeads}},
		{name: "heads unknown answers nothing", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), marks.HeadsUnknown{}, none), want: marks.NoAnswer{}},

		{name: "no live head over a standing record: ended m, then not_owner", cur: stdRec, in: mark(source(owner, 2, 6), marks.NoLiveHeadConfirmed{}, marks.EndKeyNotRead{}),
			want: marks.EndMThenRefuse{Write: endedM(std), End: native.EndAnswer{Session: session, Echo: native.EndEcho{BindingGeneration: 2, N: 5, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: 5}}}},
		{name: "no live head over a retry of the record's own N", cur: stdRec, in: mark(source(owner, 2, 5), marks.NoLiveHeadConfirmed{}, none),
			want: marks.EndMThenRefuse{Write: endedM(std), End: native.EndAnswer{Session: session, Echo: native.EndEcho{BindingGeneration: 2, N: 5, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: 5}}}},
		{name: "no live head over no record", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), marks.NoLiveHeadConfirmed{}, marks.EndKeyNotRead{}), want: marks.RefuseNotOwner{}},
		{name: "no live head over an ended record", cur: endedRec, in: mark(source(owner, 2, 6), marks.NoLiveHeadConfirmed{}, none), want: marks.RefuseNotOwner{}},
		{name: "no live head over a tombstone", cur: marks.Tombstone{MarkTombstone: native.MarkTombstone{Owner: owner, Actor: "actor-" + owner, BindingGeneration: 2, N: 5, Version: 5, Term: earlier}}, in: mark(source(owner, 3, 1), marks.NoLiveHeadConfirmed{}, none), want: marks.RefuseNotOwner{}},
		{name: "no live head over no record with a written-back create pending", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), marks.NoLiveHeadConfirmed{}, none), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 1))}),
			want: marks.WriteEndedM{Write: fromPending(pendingOf(source(owner, 2, 1)), native.MarkEndCaseM, 1, 1), Revision: 0}},
		{name: "no live head over an ended record with a written-back retake pending", cur: endedRec, in: withPending(mark(source(owner, 2, 6), marks.NoLiveHeadConfirmed{}, none), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 6)), Revision: 12}),
			want: marks.WriteEndedM{Write: fromPending(pendingOf(source(owner, 2, 6)), native.MarkEndCaseM, 6, 5, endedAsEntry(endedA)), Revision: 12}},
		{name: "no live head with a pending view and its end key not read", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), marks.NoLiveHeadConfirmed{}, marks.EndKeyNotRead{}), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 1))}),
			want: marks.NeedReads{What: marks.ReadOwnerEnd}},
		{name: "no live head with a pending view whose N the owner's end key names", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), marks.NoLiveHeadConfirmed{}, ownerEnd(native.MarkEndCaseA, 2, 1)), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 1))}),
			want: marks.WritePendingEnd{Write: fromPending(pendingOf(source(owner, 2, 1)), native.MarkEndCaseA, 1, 1), Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}}},
		{name: "a replay under a write-back's pending view with a live head and the owner's end key naming the pending N", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), matching, ownerEnd(native.MarkEndCaseA, 2, 1)), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 1)), Revision: 0}),
			want: marks.WritePendingEnd{Write: fromPending(pendingOf(source(owner, 2, 1)), native.MarkEndCaseA, 1, 1), Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}}},
		{name: "a replay under a write-back's pending view with a live head and no end applies at the view's revision", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), matching, none), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 1))}),
			want: marks.Create{Write: applied(source(owner, 2, 1), projects("INFRA"), 1)}},
		{name: "a retry under PendingOwnPut", cur: stdRec, in: withPending(mark(source(owner, 2, 5), matching, none), marks.PendingOwnPut{}), want: marks.NoAnswer{}},
		{name: "a replay under a pending view whose deposed write landed is decided from the record", cur: stdRec, in: withPending(mark(source(owner, 2, 5), matching, ownerEnd(native.MarkEndCaseA, 2, 5)), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 5)), Revision: 3}),
			want: marks.Reanswer{}},
		{name: "no live head over a standing record with a written-back raise pending", cur: stdRec, in: withPending(mark(source(owner, 2, 6), marks.NoLiveHeadConfirmed{}, ownerEnd(native.MarkEndCaseA, 2, 6)), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 6)), Revision: 9}),
			want: marks.EndMThenRefuse{Write: endedM(std), End: native.EndAnswer{Session: session, Echo: native.EndEcho{BindingGeneration: 2, N: 5, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: 5}}}},
		{name: "a live head over a standing record with a written-back raise whose N the owner's end key names", cur: stdRec, in: withPending(mark(source(owner, 2, 6), matching, ownerEnd(native.MarkEndCaseA, 2, 6)), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 6)), Revision: 9}),
			want: marks.WritePendingEnd{Write: fromPending(pendingOf(source(owner, 2, 6)), native.MarkEndCaseA, 6, 5), Revision: 9, Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 6}}},
		{name: "a mark under ReconcileUnsettled is decided as with no pending view", cur: marks.NoRecord{}, in: withPending(mark(source(owner, 2, 1), matching, none), marks.ReconcileUnsettled{}),
			want: marks.Create{Write: applied(source(owner, 2, 1), projects("INFRA"), 1)}},

		{name: "a first mark whose live contexts name the owner under two bindings creates", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), decoded(owner, 1, "OPS")), none),
			want: marks.Create{Write: applied(source(owner, 2, 1), projects("INFRA"), 1)}},
		{name: "a first mark with one context of another owner refuses", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), decoded(other, 2, "INFRA")), none), want: marks.RefuseNotOwner{}},
		{name: "a first mark with a context that names no owner refuses", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), decoded("", 0, "INFRA")), none), want: marks.RefuseNotOwner{}},
		{name: "a create with {Decoded match, Unanswered}: no answer, no write", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.NoAnswer{}},
		{name: "a create with {Decoded match, Void}: not_owner", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), marks.Void{Context: "ctx-v"}), none), want: marks.RefuseNotOwner{}},
		{name: "a create with {Decoded other owner, Unanswered}: not_owner", cur: marks.NoRecord{}, in: mark(source(owner, 2, 1), authorities(decoded(other, 2, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.RefuseNotOwner{}},
		{name: "a create while its owner's end key names its N answers ended", cur: marks.NoRecord{}, in: mark(source(owner, 2, 3), matching, ownerEnd(native.MarkEndCaseA, 2, 3)), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 3}}},
		{name: "a create while its owner's end key names a higher N of its binding answers ended", cur: marks.NoRecord{}, in: mark(source(owner, 2, 3), matching, ownerEnd(native.MarkEndCaseB, 2, 4)), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 4}}},
		{name: "a create beside an end key of a lower N creates", cur: marks.NoRecord{}, in: mark(source(owner, 2, 3), matching, ownerEnd(native.MarkEndCaseA, 2, 2)), want: marks.Create{Write: applied(source(owner, 2, 3), projects("INFRA"), 1)}},
		{name: "a create beside an end key of another binding creates", cur: marks.NoRecord{}, in: mark(source(owner, 2, 3), matching, ownerEnd(native.MarkEndCaseA, 1, 7)), want: marks.Create{Write: applied(source(owner, 2, 3), projects("INFRA"), 1)}},
		{name: "a create with its end key unknown answers nothing", cur: marks.NoRecord{}, in: mark(source(owner, 2, 3), matching, marks.EndKeyUnknown{}), want: marks.NoAnswer{}},

		{name: "a retry of the same N under a new publication_id answers again with no write", cur: stdRec, in: mark(func() native.MarkSource { s := source(owner, 2, 5); s.PublicationID = publication(99); return s }(), matching, none), want: marks.Reanswer{}},
		{name: "a same-N retry with an Unanswered entry", cur: stdRec, in: mark(source(owner, 2, 5), authorities(marks.Unanswered{Context: "ctx-u"}), none), want: marks.Reanswer{}},
		{name: "an older N answers stale with the standing N", cur: stdRec, in: mark(source(owner, 2, 4), matching, none), want: marks.AnswerStale{StandingN: 5}},
		{name: "a raise of a new N", cur: stdRec, in: mark(source(owner, 2, 6), authorities(decoded(owner, 2, "OPS")), none), want: marks.Raise{Write: applied(source(owner, 2, 6), projects("OPS"), 5)}},
		{name: "a raise of a new N with {Decoded match list L, Unanswered} stores unknown", cur: stdRec, in: mark(source(owner, 2, 6), authorities(decoded(owner, 2, "OPS"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.Raise{Write: applied(source(owner, 2, 6), unknown(), 5)}},
		{name: "a raise of a new N with {Decoded match list L, Void} stores unknown", cur: stdRec, in: mark(source(owner, 2, 6), authorities(decoded(owner, 2, "OPS"), marks.Void{Context: "ctx-v"}), none), want: marks.Raise{Write: applied(source(owner, 2, 6), unknown(), 5)}},
		{name: "a raise needs no owner check", cur: stdRec, in: mark(source(owner, 2, 6), authorities(decoded(other, 2, "OPS")), none), want: marks.Raise{Write: applied(source(owner, 2, 6), unknown(), 5)}},
		{name: "a raise at or below its owner's end key answers ended", cur: stdRec, in: mark(source(owner, 2, 6), matching, ownerEnd(native.MarkEndCaseA, 2, 6)), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 6}}},
		{name: "a raise with its end key unknown answers nothing", cur: stdRec, in: mark(source(owner, 2, 6), matching, marks.EndKeyUnknown{}), want: marks.NoAnswer{}},
		{name: "another owner's mark over a standing record refuses", cur: stdRec, in: mark(source(other, 2, 6), authorities(decoded(other, 2, "OPS")), none), want: marks.RefuseNotOwner{}},

		{name: "a newer binding's mark over an older binding's standing record whose end (b) has not applied takes it", cur: olderRec, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), decoded(owner, 1, "OPS")), none),
			want: marks.Take{Write: applied(source(owner, 2, 1), projects("INFRA"), 5, priorEnd(owner, 1, native.MarkEndCaseA, 3, t0))}},
		{name: "a take with {Decoded match, Unanswered}: no answer, no write", cur: olderRec, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.NoAnswer{}},
		{name: "a take with {Decoded match, Void}: not_owner", cur: olderRec, in: mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), marks.Void{Context: "ctx-v"}), none), want: marks.RefuseNotOwner{}},
		{name: "a take with {Decoded other owner, Unanswered}: not_owner", cur: olderRec, in: mark(source(owner, 2, 1), authorities(decoded(other, 1, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.RefuseNotOwner{}},
		{name: "a mark of a binding above 0 and below a standing record's answers ended", cur: stdRec, in: mark(source(owner, 1, 9), matching, none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 9}}},

		{name: "a mark at or below an ended binding's N answers ended", cur: endedRec, in: mark(source(owner, 2, 5), matching, none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseA, N: 5}}},
		{name: "a later N over an ended record of its binding retakes it", cur: endedRec, in: mark(source(owner, 2, 6), matching, none),
			want: marks.Retake{Write: applied(source(owner, 2, 6), projects("INFRA"), 5, endedAsEntry(endedA))}},
		{name: "a retake with {Decoded match, Unanswered}: no answer, no write", cur: endedRec, in: mark(source(owner, 2, 6), authorities(decoded(owner, 2, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.NoAnswer{}},
		{name: "a retake with {Decoded match, Void}: not_owner", cur: endedRec, in: mark(source(owner, 2, 6), authorities(decoded(owner, 2, "INFRA"), marks.Void{Context: "ctx-v"}), none), want: marks.RefuseNotOwner{}},
		{name: "a retake with {Decoded other owner, Unanswered}: not_owner", cur: endedRec, in: mark(source(owner, 2, 6), authorities(decoded(other, 2, "INFRA"), marks.Unanswered{Context: "ctx-u"}), none), want: marks.RefuseNotOwner{}},
		{name: "a retake by another owner where every live context names it", cur: endedRec, in: mark(source(other, 4, 1), authorities(decoded(other, 4, "OPS")), none),
			want: marks.Retake{Write: applied(source(other, 4, 1), projects("OPS"), 5, endedAsEntry(endedA))}},
		{name: "a mark of a binding above 0 and below an ended record's answers ended", cur: endedRec, in: mark(source(owner, 1, 9), authorities(decoded(owner, 1, "INFRA")), none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 9}}},
		{name: "an older binding's mark against an ended record of a newer binding that keeps no entry of the older binding's end answers ended", cur: newerEnded, in: mark(source(owner, 2, 7), authorities(decoded(owner, 2, "INFRA")), none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 7}}},
		{name: "a mark of a binding above 0 and below a kept entry's binding answers ended", cur: keptEntry, in: mark(source(owner, 2, 9), authorities(decoded(owner, 2, "INFRA")), none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 9}}},
		{name: "an older binding's mark answers ended with its binding's kept entry", cur: marks.Record{MarkRecord: withPriorEnds(endedBy(standing(owner, 3, 2, 8), native.MarkEndCaseA, 2, endedTime), priorEnd(owner, 2, native.MarkEndCaseB, 4, t0))}, in: mark(source(owner, 2, 3), matching, none),
			want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 4}}},
		{name: "a generation-0 mark over a standing record of a higher binding answers stale", cur: stdRec, in: mark(source(owner, 0, 9), matching, none), want: marks.AnswerStale{StandingN: 5}},
	}
	for _, endCase := range []string{native.MarkEndCaseA, native.MarkEndCaseB, native.MarkEndCaseC, native.MarkEndCaseM} {
		ts, ok := tombstoneOf(deleted, endCase)
		skip := ""
		if !ok {
			skip = "native.MarkTombstone holds no case, so a tombstone of case " + endCase + " cannot be given"
		}
		cur := marks.Tombstone{MarkTombstone: ts}
		rows = append(rows,
			markRow{name: "over a tombstone of binding g at N ended (" + endCase + "), a mark of g at N answers ended with the tombstone's case", cur: cur, in: mark(source(owner, 2, 5), matching, none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: endCase, N: 5}}, skip: skip},
			markRow{name: "over a tombstone ended (" + endCase + "), a mark of its binding below N answers ended", cur: cur, in: mark(source(owner, 2, 3), matching, none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: endCase, N: 5}}, skip: skip},
		)
	}
	ts, _ := tombstoneOf(deleted, interimTombstoneCase)
	rows = append(rows,
		markRow{name: "over a tombstone of binding g at N, a first mark of binding g + 1 at N 1 creates its record", cur: marks.Tombstone{MarkTombstone: ts}, in: mark(source(owner, 3, 1), authorities(decoded(owner, 3, "INFRA")), none),
			want: marks.Create{Write: applied(source(owner, 3, 1), projects("INFRA"), 6)}},
		markRow{name: "over a tombstone of binding g, a mark of an older binding answers ended", cur: marks.Tombstone{MarkTombstone: ts}, in: mark(source(owner, 1, 9), authorities(decoded(owner, 1, "INFRA")), none), want: marks.AnswerEnded{Ended: native.MarkEndReport{Case: native.MarkEndCaseB, N: 9}}},
		markRow{name: "over a tombstone of binding g at N, a later N of g creates", cur: marks.Tombstone{MarkTombstone: ts}, in: mark(source(owner, 2, 6), matching, none),
			want: marks.Create{Write: applied(source(owner, 2, 6), projects("INFRA"), 6)}},
	)

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if row.skip != "" {
				t.Skip(row.skip)
			}
			got := marks.ApplyMark(row.cur, row.in)
			same(t, "ApplyMark", got, row.want)
			if rec, ok := writtenOf(got); ok {
				mustEncode(t, row.name, rec)
			}
		})
	}
}

func TestApplyMarkKeepsEarlierEndsBesideANewMark(t *testing.T) {
	t.Parallel()
	first := priorEnd(owner, 1, native.MarkEndCaseA, 2, t0)
	endedB := withPriorEnds(endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseB, 5, endedTime), first)
	for _, row := range []struct {
		name string
		src  native.MarkSource
	}{
		{"a later N of the ended binding", source(owner, 2, 6)},
		{"a newer binding", source(owner, 3, 1)},
	} {
		got := marks.ApplyMark(marks.Record{MarkRecord: endedB}, mark(row.src, authorities(decoded(owner, row.src.BindingGeneration, "INFRA")), marks.NoEndKey{}))
		retake, ok := got.(marks.Retake)
		if !ok {
			t.Errorf("%s: ApplyMark = %#v, want a Retake", row.name, got)
			continue
		}
		want := []native.MarkPriorEnd{first, {Owner: owner, BindingGeneration: 2, Case: native.MarkEndCaseB, N: 5, Snapshot: endedB.Ended.Snapshot, At: endedTime}}
		same(t, row.name+": prior_ends", retake.Write.PriorEnds, want)
		if retake.Write.Ended != nil {
			t.Errorf("%s: the new mark is written ended %#v, want standing", row.name, retake.Write.Ended)
		}
		mustEncode(t, row.name, retake.Write)
		from, released := marks.ReleasedBy(retake.Write, decoded(owner, 2))
		if !released || !from.Equal(endedTime) {
			t.Errorf("%s: a context of the ended binding beside the new mark: ReleasedBy = %s, %t; want %s, true", row.name, from, released, endedTime)
		}
	}
	waiting := withPriorEnds(endedBy(standing(owner, 9, 1, 20), native.MarkEndCaseA, 1, endedTime))
	for i := range uint64(native.MarkPriorEndsMax) {
		waiting.PriorEnds = append(waiting.PriorEnds, priorEnd(owner, 1+i, native.MarkEndCaseC, 1, t0))
	}
	if got := marks.ApplyMark(marks.Record{MarkRecord: waiting}, mark(source(owner, 9, 2), authorities(decoded(owner, 9, "INFRA")), marks.NoEndKey{})); reflect.TypeOf(got) != reflect.TypeOf(marks.Retake{}) {
		t.Errorf("a mark over a record holding %d earlier ends = %#v, want a Retake that waits for no entry", native.MarkPriorEndsMax, got)
	}
}
