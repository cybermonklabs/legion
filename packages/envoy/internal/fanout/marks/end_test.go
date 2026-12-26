package marks_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	endAppliedAt = t0.Add(6 * time.Hour)
	ownerKeyName = native.EndKeyPrefix + owner + "." + session
	opKeyName    = ownerKeyName + native.EndOperatorSuffix
)

func ownerKey(kind string, binding, n uint64) marks.OwnerKey {
	return marks.OwnerKey{Owner: owner, End: native.MarkEnd{Kind: kind, N: n, Actor: "actor-" + owner, BindingGeneration: binding}}
}

func opKey(kind string, binding, n uint64) marks.OperatorKey {
	return marks.OperatorKey{Owner: owner, End: native.MarkEnd{Kind: kind, N: n, Actor: "actor-operator", BindingGeneration: binding}}
}

func endIn(src marks.EndSource, heads ...marks.StoredHead) marks.EndInput {
	return marks.EndInput{Session: session, Source: src, At: endAppliedAt, Position: endAt, Term: thisTerm, Heads: heads, HeadsAt: headsAt, Pending: marks.NotPending{}}
}

func pendingEnd(in marks.EndInput, p marks.Pending) marks.EndInput {
	in.Pending = p
	return in
}

func answered(in marks.EndInput) marks.EndInput {
	in.Answered = true
	return in
}

func registered(ctx string, revision uint64, auth marks.Authority) marks.StoredHead {
	return marks.StoredHead{Context: ctx, Revision: revision, Wire: marks.WireRegistered, Authority: auth}
}

func retiredHead(ctx string, revision uint64, auth marks.Authority) marks.StoredHead {
	return marks.StoredHead{Context: ctx, Revision: revision, Wire: marks.WireRetired, Authority: auth}
}

func lostHead(ctx string, revision uint64, auth marks.Authority) marks.StoredHead {
	h := registered(ctx, revision, auth)
	h.Lost = true
	return h
}

func retire(h marks.StoredHead) marks.Retirement {
	return marks.Retirement{Context: h.Context, Revision: h.Revision}
}

// reply is an end's answer: its echo of the request, then the state that set gives it.
func reply(key, endCase string, binding, n uint64, set func(*native.EndAnswer)) *native.EndAnswer {
	a := &native.EndAnswer{Session: session, Echo: native.EndEcho{Key: key, BindingGeneration: binding, N: n, Case: endCase}}
	set(a)
	return a
}

func endedAs(endCase string, n uint64) func(*native.EndAnswer) {
	return func(a *native.EndAnswer) { a.Ended = &native.MarkEndReport{Case: endCase, N: n} }
}

func standingAt(n uint64) func(*native.EndAnswer) {
	return func(a *native.EndAnswer) { a.Standing = &native.EndStanding{N: n} }
}

func staleAt(n uint64) func(*native.EndAnswer) {
	return func(a *native.EndAnswer) { a.Stale = &native.MarkStale{StandingN: n} }
}

// endedNow is rec ended by endCase at n by an end applied now, written by this owner.
func endedNow(rec native.MarkRecord, endCase string, n uint64) native.MarkRecord {
	rec.Ended = &native.MarkEnded{Case: endCase, N: n, Applied: endAt, At: endAppliedAt, Snapshot: headsAt}
	rec.Version++
	rec.Term = thisTerm
	return rec
}

// pendingEnded is the record the written-back mark p writes at version, ended now by endCase at n.
func pendingEnded(p native.MarkPending, endCase string, n, version uint64, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: p.Owner, Actor: p.Actor, BindingGeneration: p.BindingGeneration, N: p.N, PublicationID: p.PublicationID,
		Lane: p.Lane, Source: p.Source, MarkedAt: p.MarkedAt, PriorEnds: prior, Version: version, Term: thisTerm,
		Ended: &native.MarkEnded{Case: endCase, N: n, Applied: endAt, At: endAppliedAt, Snapshot: headsAt},
	}
}

type endRow struct {
	name string
	cur  marks.Current
	in   marks.EndInput
	want marks.EndDecision
}

func runEndRows(t *testing.T, rows []endRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			got := marks.ApplyEnd(row.cur, row.in)
			same(t, "ApplyEnd", got, row.want)
			checkEndAct(t, got)
		})
	}
}

// checkEndAct checks that what an act writes and answers encodes.
func checkEndAct(t *testing.T, d marks.EndDecision) {
	t.Helper()
	act, ok := d.(marks.EndAct)
	if !ok {
		return
	}
	if act.Write != nil {
		mustEncode(t, "the end's write", *act.Write)
	}
	if act.Answer != nil {
		if _, err := native.EncodeLaneMessage(native.LaneMessage{EndAnswer: act.Answer}); err != nil {
			t.Errorf("the end's answer does not encode: %v", err)
		}
	}
}

func TestApplyEndTouchesOnlyItsBinding(t *testing.T) {
	t.Parallel()
	std := standing(owner, 2, 5, 4)
	stdRec := marks.Record{MarkRecord: std}
	at8 := marks.Record{MarkRecord: standing(owner, 2, 8, 4)}
	b2 := registered("ctx-b2", 410, decoded(owner, 2))
	b1 := registered("ctx-b1", 420, decoded(owner, 1))
	b3 := registered("ctx-b3", 425, decoded(owner, 3))
	other2 := registered("ctx-other-b2", 430, decoded(other, 2))
	b2Retired := retiredHead("ctx-b2-retired", 440, decoded(owner, 2))
	heads := []marks.StoredHead{b2, b1, other2, b2Retired}

	runEndRows(t, []endRow{
		{name: "an end (b) of the record's binding ends it and requests only that binding's registered contexts", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), heads...),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseB, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(b2)}}},
		{name: "an end (a) of the record's binding ends it and requests nothing", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseA, 2, 5), heads...),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseA, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 5, endedAs(native.MarkEndCaseA, 5))}},
		{name: "an end above the record's N ends it at the end's N", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseA, 2, 7), heads...),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseA, 7)), Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 7, endedAs(native.MarkEndCaseA, 7))}},
		{name: "an operator's end (b) ends it and echoes the .op key", cur: stdRec, in: endIn(opKey(native.MarkEndCaseB, 2, 5), heads...),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseB, 5)), Answer: reply(opKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(b2)}}},
		{name: "an end (a) of a newer binding touches nothing", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseA, 3, 5), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseA, 3, 5, staleAt(5))}},
		{name: "an end (b) of a newer binding requests only that binding's contexts and answers standing", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 3, 5), b2, b3, other2),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 3, 5, standingAt(5)), Requests: []marks.Retirement{retire(b3)}}},
		{name: "an end of a binding that neither the record nor a context names answers stale", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 7, 5), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 7, 5, staleAt(5))}},
		{name: "an end of another owner touches nothing", cur: stdRec, in: endIn(marks.OwnerKey{Owner: other, End: native.MarkEnd{Kind: native.MarkEndCaseB, N: 5, Actor: "actor-" + other, BindingGeneration: 2}}, heads...),
			want: marks.EndAct{Answer: reply(native.EndKeyPrefix+other+"."+session, native.MarkEndCaseB, 2, 5, staleAt(5))}},
		{name: "an operator's end naming another owner touches nothing", cur: stdRec, in: endIn(marks.OperatorKey{Owner: other, End: native.MarkEnd{Kind: native.MarkEndCaseA, N: 5, Actor: "actor-operator", BindingGeneration: 2}}, heads...),
			want: marks.EndAct{Answer: reply(native.EndKeyPrefix+other+"."+session+native.EndOperatorSuffix, native.MarkEndCaseA, 2, 5, staleAt(5))}},
		{name: "an end with no source names no end and touches nothing", cur: stdRec, in: endIn(nil, heads...), want: marks.EndAct{}},

		{name: "CR68: an end of N at a record ended (c) answers ended (c)", cur: marks.Record{MarkRecord: endedBy(std, native.MarkEndCaseC, 5, endedTime)}, in: endIn(ownerKey(native.MarkEndCaseA, 2, 5), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 5, endedAs(native.MarkEndCaseC, 5))}},
		{name: "CR68: an end at a tombstone answers removed with the tombstone's binding generation and N", cur: marks.Tombstone{MarkTombstone: tombstoneOf(standing(owner, 3, 6, 4), native.MarkEndCaseA)}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, func(a *native.EndAnswer) { a.Removed = &native.EndRemoved{BindingGeneration: 3, N: 6} })}},
		{name: "CR68: an end with no record and no copy answers absent", cur: marks.NoRecord{}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, func(a *native.EndAnswer) { a.Absent = true })}},

		{name: "CR69: an end (a) of 7 at a standing 8 answers stale, standing at 8", cur: at8, in: endIn(ownerKey(native.MarkEndCaseA, 2, 7), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 7, staleAt(8))}},
		{name: "CR69: an end (b) of 7 at a standing 8 with a context of its binding requests it and answers standing at 8", cur: at8, in: endIn(ownerKey(native.MarkEndCaseB, 2, 7), heads...),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 7, standingAt(8)), Requests: []marks.Retirement{retire(b2)}}},
		{name: "CR69: an end (b) of 7 at a standing 8 with no context of its binding answers stale", cur: at8, in: endIn(ownerKey(native.MarkEndCaseB, 2, 7), b1, other2, b2Retired),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 7, staleAt(8))}},
	})
}

func TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus(t *testing.T) {
	t.Parallel()
	std := standing(owner, 2, 5, 4)
	stdRec := marks.Record{MarkRecord: std}
	h1 := registered("ctx-h1", 410, decoded(owner, 2))
	h2 := lostHead("ctx-h2", 420, decoded(owner, 2))
	u := registered("ctx-u", 430, marks.Unanswered{Context: "ctx-u"})
	v := registered("ctx-v", 440, marks.Void{Context: "ctx-v"})

	runEndRows(t, []endRow{
		{name: "an end (a) that ends the record applies and answers at once over every authority", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseA, 2, 5), h1, h2, u, v),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseA, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 5, endedAs(native.MarkEndCaseA, 5))}},
		{name: "an end (b) that ends the record requests H1 and H2, holds the Unanswered context and requests nothing for Void", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), h1, h2, u, v),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseB, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(h1), retire(h2)}, Held: []string{"ctx-u"}}},
		{name: "an end (b) that ends no record over only an Unanswered head has no answer until that read answers", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 4), u),
			want: marks.EndAct{Held: []string{"ctx-u"}, AnswerAfterHeld: true}},
		{name: "an end (b) that ends no record, finding a request and an Unanswered head, owes the request and has no answer until that read answers", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 4), h1, u, v),
			want: marks.EndAct{Requests: []marks.Retirement{retire(h1)}, Held: []string{"ctx-u"}, AnswerAfterHeld: true}},
		{name: "once that read answers another binding, the end is stale", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 4), registered("ctx-u", 430, decoded(owner, 1))),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 4, staleAt(5))}},
		{name: "once that read answers its binding, the context is requested and the end answers standing", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 4), registered("ctx-u", 430, decoded(owner, 2))),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 4, standingAt(5)), Requests: []marks.Retirement{{Context: "ctx-u", Revision: 430}}}},
		{name: "a wire-retired head is no request", cur: stdRec, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), retiredHead("ctx-gone", 410, decoded(owner, 2)), retiredHead("ctx-gone-u", 420, marks.Unanswered{Context: "ctx-gone-u"})),
			want: marks.EndAct{Write: new(endedNow(std, native.MarkEndCaseB, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5))}},
	})
}

func TestAnEndUnderAPendingView(t *testing.T) {
	t.Parallel()
	stdRec := marks.Record{MarkRecord: standing(owner, 2, 5, 4)}
	endedA := endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseA, 5, endedTime)
	create := pendingOf(source(owner, 2, 1))
	retake := pendingOf(source(owner, 2, 6))
	atZero := marks.PendingWrittenBack{Mark: create, Revision: 0}
	atTwelve := marks.PendingWrittenBack{Mark: retake, Revision: 12}
	b2 := registered("ctx-b2", 410, decoded(owner, 2))

	var rows []endRow
	for _, p := range []struct {
		name string
		form marks.Pending
	}{{"ReconcileUnsettled", marks.ReconcileUnsettled{}}, {"PendingOwnPut", marks.PendingOwnPut{}}} {
		for _, src := range []struct {
			name string
			src  marks.EndSource
		}{
			{"an end (a)", ownerKey(native.MarkEndCaseA, 2, 5)},
			{"an end (b)", ownerKey(native.MarkEndCaseB, 2, 5)},
			{"an .op end", opKey(native.MarkEndCaseB, 2, 5)},
			{"retire", marks.Retire{}},
			{"the session's own retirement", marks.OwnRetirement{}},
		} {
			rows = append(rows, endRow{name: "under " + p.name + ", " + src.name + " waits", cur: stdRec, in: pendingEnd(endIn(src.src, b2), p.form), want: marks.Wait{}})
		}
	}
	rows = append(rows,
		endRow{name: "under PendingWrittenBack, the session's own retirement waits", cur: marks.NoRecord{}, in: pendingEnd(endIn(marks.OwnRetirement{}, b2), atZero), want: marks.Wait{}},
		endRow{name: "under PendingWrittenBack over a standing record, the session's own retirement waits", cur: stdRec, in: pendingEnd(endIn(marks.OwnRetirement{}, b2), marks.PendingWrittenBack{Mark: pendingOf(source(owner, 2, 6)), Revision: 9}), want: marks.Wait{}},
		endRow{name: "under PendingWrittenBack over no record, retire writes ended (m) at the view's revision, its N from the mark", cur: marks.NoRecord{}, in: pendingEnd(endIn(marks.Retire{}, b2), atZero),
			want: marks.EndAct{Write: new(pendingEnded(create, native.MarkEndCaseM, 1, 1)), Revision: 0, EndsPending: true, Answer: reply("", native.MarkEndCaseM, 2, 1, endedAs(native.MarkEndCaseM, 1))}},
		endRow{name: "under PendingWrittenBack over an ended record, retire writes the retake ended (m) at the view's revision", cur: marks.Record{MarkRecord: endedA}, in: pendingEnd(endIn(marks.Retire{}, b2), atTwelve),
			want: marks.EndAct{Write: new(pendingEnded(retake, native.MarkEndCaseM, 6, 5, endedAsEntry(endedA))), Revision: 12, EndsPending: true, Answer: reply("", native.MarkEndCaseM, 2, 6, endedAs(native.MarkEndCaseM, 6))}},

		endRow{name: "under PendingWrittenBack at revision 0, an end (a) of that N applies at that revision and ends the view", cur: marks.NoRecord{}, in: pendingEnd(endIn(ownerKey(native.MarkEndCaseA, 2, 1), b2), atZero),
			want: marks.EndAct{Write: new(pendingEnded(create, native.MarkEndCaseA, 1, 1)), Revision: 0, EndsPending: true, Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 1, endedAs(native.MarkEndCaseA, 1))}},
		endRow{name: "under PendingWrittenBack at revision 0, an .op end of that N applies at that revision and ends the view", cur: marks.NoRecord{}, in: pendingEnd(endIn(opKey(native.MarkEndCaseA, 2, 1), b2), atZero),
			want: marks.EndAct{Write: new(pendingEnded(create, native.MarkEndCaseA, 1, 1)), Revision: 0, EndsPending: true, Answer: reply(opKeyName, native.MarkEndCaseA, 2, 1, endedAs(native.MarkEndCaseA, 1))}},
		endRow{name: "under PendingWrittenBack at revision 0, an end of another N waits", cur: marks.NoRecord{}, in: pendingEnd(endIn(ownerKey(native.MarkEndCaseA, 2, 2), b2), atZero), want: marks.Wait{}},
		endRow{name: "under PendingWrittenBack at a later revision, an end (a) of that N applies at that revision, its own case's earlier entry gone", cur: marks.Record{MarkRecord: endedA}, in: pendingEnd(endIn(ownerKey(native.MarkEndCaseA, 2, 6), b2), atTwelve),
			want: marks.EndAct{Write: new(pendingEnded(retake, native.MarkEndCaseA, 6, 5)), Revision: 12, EndsPending: true, Answer: reply(ownerKeyName, native.MarkEndCaseA, 2, 6, endedAs(native.MarkEndCaseA, 6))}},
		endRow{name: "under PendingWrittenBack at a later revision, an .op end (b) of that N applies at that revision and requests its binding's contexts", cur: marks.Record{MarkRecord: endedA}, in: pendingEnd(endIn(opKey(native.MarkEndCaseB, 2, 6), b2), atTwelve),
			want: marks.EndAct{Write: new(pendingEnded(retake, native.MarkEndCaseB, 6, 5, endedAsEntry(endedA))), Revision: 12, EndsPending: true, Answer: reply(opKeyName, native.MarkEndCaseB, 2, 6, endedAs(native.MarkEndCaseB, 6)), Requests: []marks.Retirement{retire(b2)}}},
		endRow{name: "under PendingWrittenBack at a later revision, an end of another N waits", cur: marks.Record{MarkRecord: endedA}, in: pendingEnd(endIn(opKey(native.MarkEndCaseB, 2, 7), b2), atTwelve), want: marks.Wait{}},
		endRow{name: "under PendingWrittenBack, an end of another binding waits", cur: marks.NoRecord{}, in: pendingEnd(endIn(ownerKey(native.MarkEndCaseB, 3, 1), b2), atZero), want: marks.Wait{}},
	)
	runEndRows(t, rows)
}

func takenByBinding2(t *testing.T) (taken, beside native.MarkRecord) {
	t.Helper()
	got := marks.ApplyMark(marks.Record{MarkRecord: standing(owner, 1, 9, 4)}, mark(source(owner, 2, 1), authorities(decoded(owner, 2, "INFRA"), decoded(owner, 1, "OPS")), marks.NoEndKey{}))
	take, ok := got.(marks.Take)
	if !ok {
		t.Fatalf("a newer binding's mark over binding 1's standing record = %#v, want a Take", got)
	}
	taken = take.Write
	beside = taken
	beside.PriorEnds = []native.MarkPriorEnd{{Owner: owner, BindingGeneration: 1, Case: native.MarkEndCaseB, N: 9, Snapshot: headsAt, At: endAppliedAt}}
	beside.Version++
	return taken, beside
}

func TestAnOlderBindingsEndBAppliesBesideATake(t *testing.T) {
	t.Parallel()
	b1 := registered("ctx-b1", 410, decoded(owner, 1))
	b1Late := registered("ctx-b1-u", 415, marks.Unanswered{Context: "ctx-b1-u"})
	b2 := registered("ctx-b2", 420, decoded(owner, 2))
	taken, beside := takenByBinding2(t)
	endB := endIn(ownerKey(native.MarkEndCaseB, 1, 9), b1, b1Late, b2)
	first := marks.ApplyEnd(marks.Record{MarkRecord: taken}, endB)
	same(t, "binding 1's end (b) after the take", first, marks.EndAct{
		Write: new(beside), Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, endedAs(native.MarkEndCaseB, 9)),
		Requests: []marks.Retirement{retire(b1)}, Held: []string{"ctx-b1-u"},
	})
	checkEndAct(t, first)
	if act, ok := first.(marks.EndAct); ok && act.Write != nil && act.Write.Ended != nil {
		t.Errorf("binding 1's end (b) wrote the record ended %#v, want it standing at binding 2", act.Write.Ended)
	}

	same(t, "the same end again: a replay", marks.ApplyEnd(marks.Record{MarkRecord: beside}, answered(endB)), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, endedAs(native.MarkEndCaseB, 9)), Requests: []marks.Retirement{retire(b1)}, Held: []string{"ctx-b1-u"},
	})
	same(t, "the end with Answered naming it and its entry dropped", marks.ApplyEnd(marks.Record{MarkRecord: taken}, answered(endB)), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, endedAs(native.MarkEndCaseB, 9)),
	})
	same(t, "binding 1's end (a)", marks.ApplyEnd(marks.Record{MarkRecord: taken}, endIn(ownerKey(native.MarkEndCaseA, 1, 9), b1, b2)), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseA, 1, 9, staleAt(1)),
	})
}

// An older binding's end (b) beside a take ends no record: with no decoded context of its binding
// and an unanswered head it writes its entry, answers nothing and holds the head, read again from
// the end's retry list; then it is answered ended (b), with the retirement, where the read names its
// binding, and stale where the read names another.
func TestAnOlderBindingsEndBAppliesBesideATakeWaitingOnAnUnansweredHead(t *testing.T) {
	t.Parallel()
	unanswered := registered("ctx-b1-u", 415, marks.Unanswered{Context: "ctx-b1-u"})
	b2 := registered("ctx-b2", 420, decoded(owner, 2))
	taken, beside := takenByBinding2(t)
	first := marks.ApplyEnd(marks.Record{MarkRecord: taken}, endIn(ownerKey(native.MarkEndCaseB, 1, 9), unanswered, b2))
	same(t, "the end (b) while the head's read does not answer", first, marks.EndAct{
		Write: new(beside), Held: []string{"ctx-b1-u"}, AnswerAfterHeld: true,
	})
	checkEndAct(t, first)

	namesItsBinding := registered("ctx-b1-u", 415, decoded(owner, 1))
	same(t, "the end again once the read names its binding", marks.ApplyEnd(marks.Record{MarkRecord: beside}, endIn(ownerKey(native.MarkEndCaseB, 1, 9), namesItsBinding, b2)), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, endedAs(native.MarkEndCaseB, 9)), Requests: []marks.Retirement{retire(namesItsBinding)},
	})
	namesAnother := registered("ctx-b1-u", 415, decoded(owner, 2))
	same(t, "the end again once the read names another binding", marks.ApplyEnd(marks.Record{MarkRecord: beside}, endIn(ownerKey(native.MarkEndCaseB, 1, 9), namesAnother, b2)), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, staleAt(1)),
	})
}

// An older binding's end (b) beside a take with no context of its binding and none unanswered
// writes its entry and is answered stale at once.
func TestAnOlderBindingsEndBAppliesBesideATakeWithNoContextOfItsBinding(t *testing.T) {
	t.Parallel()
	taken, beside := takenByBinding2(t)
	got := marks.ApplyEnd(marks.Record{MarkRecord: taken}, endIn(ownerKey(native.MarkEndCaseB, 1, 9), registered("ctx-b2", 420, decoded(owner, 2))))
	same(t, "the end (b) with no context of its binding", got, marks.EndAct{
		Write: new(beside), Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 9, staleAt(1)),
	})
	checkEndAct(t, got)
}

func TestAReplayRetiresOnlyTheSnapshot(t *testing.T) {
	t.Parallel()
	endedB := endedBy(standing(owner, 2, 5, 4), native.MarkEndCaseB, 5, endedTime)
	early := registered("ctx-early", endedB.Ended.Snapshot.Seq-5, decoded(owner, 2))
	late := registered("ctx-late", endedB.Ended.Snapshot.Seq+5, decoded(owner, 2))
	newerMark := withPriorEnds(standing(owner, 3, 1, 6), priorEnd(owner, 2, native.MarkEndCaseB, 5, endedTime))
	restored := endIn(ownerKey(native.MarkEndCaseB, 2, 5), early, late)
	restored.HeadsAt = native.MarkPosition{StreamID: "CONTEXTS2", Seq: headsAt.Seq}

	runEndRows(t, []endRow{
		{name: "the first application requests every context of the binding", cur: marks.Record{MarkRecord: standing(owner, 2, 5, 4)}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), early, late),
			want: marks.EndAct{Write: new(endedNow(standing(owner, 2, 5, 4), native.MarkEndCaseB, 5)), Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(early), retire(late)}}},
		{name: "a replay leaves out a context of the ended binding registered after the end first applied", cur: marks.Record{MarkRecord: endedB}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), early, late),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(early)}}},
		{name: "a replay of an entry beside a newer mark requests only its snapshot's contexts", cur: marks.Record{MarkRecord: newerMark}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 5), early, late, registered("ctx-b3", 300, decoded(owner, 3))),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5)), Requests: []marks.Retirement{retire(early)}}},
		{name: "a replay under a new identity of the context records requests nothing", cur: marks.Record{MarkRecord: endedB}, in: restored,
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 5, endedAs(native.MarkEndCaseB, 5))}},
		{name: "a later end (b) of the ended binding is no replay and requests nothing", cur: marks.Record{MarkRecord: endedB}, in: endIn(ownerKey(native.MarkEndCaseB, 2, 7), early, late),
			want: marks.EndAct{Answer: reply(ownerKeyName, native.MarkEndCaseB, 2, 7, endedAs(native.MarkEndCaseB, 5))}},
	})
}

func TestANinthPriorEndDropsTheOldest(t *testing.T) {
	t.Parallel()
	oldest := priorEnd(owner, 1, native.MarkEndCaseB, 4, t0)
	oldContext := registered("ctx-b1", oldest.Snapshot.Seq-100, decoded(owner, 1))
	dropAfter := func(t *testing.T, entries int) native.MarkRecord {
		t.Helper()
		r := withPriorEnds(standing(owner, 9, 1, 30), oldest)
		for g := range uint64(entries - 1) {
			r.PriorEnds = append(r.PriorEnds, priorEnd(owner, 2+g, native.MarkEndCaseC, 1, t0))
		}
		endA, ok := marks.ApplyEnd(marks.Record{MarkRecord: r}, endIn(ownerKey(native.MarkEndCaseA, 9, 1))).(marks.EndAct)
		if !ok || endA.Write == nil {
			t.Fatalf("binding 9's end (a) over a record of %d entries = %#v, want a write", entries, endA)
		}
		got := marks.ApplyMark(marks.Record{MarkRecord: *endA.Write}, mark(source(owner, 9, 2), authorities(decoded(owner, 9, "INFRA")), marks.NoEndKey{}))
		retake, ok := got.(marks.Retake)
		if !ok {
			t.Fatalf("a mark over an ended record of %d entries = %#v, want a Retake that waits for no entry", entries, got)
		}
		return retake.Write
	}

	ninth := dropAfter(t, native.MarkPriorEndsMax)
	if len(ninth.PriorEnds) != native.MarkPriorEndsMax || slices.Contains(ninth.PriorEnds, oldest) {
		t.Errorf("a ninth entry: prior_ends = %#v, want %d entries without the oldest", ninth.PriorEnds, native.MarkPriorEndsMax)
	}
	if last := ninth.PriorEnds[len(ninth.PriorEnds)-1]; last.BindingGeneration != 9 || last.Case != native.MarkEndCaseA {
		t.Errorf("a ninth entry: the newest entry is %#v, want binding 9's end (a)", last)
	}
	mustEncode(t, "nine earlier ends", ninth)
	same(t, "the dropped end's replay", marks.ApplyEnd(marks.Record{MarkRecord: ninth}, answered(endIn(ownerKey(native.MarkEndCaseB, 1, 4), oldContext))), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 4, endedAs(native.MarkEndCaseB, 4)),
	})

	eighth := dropAfter(t, native.MarkPriorEndsMax-1)
	if len(eighth.PriorEnds) != native.MarkPriorEndsMax || eighth.PriorEnds[0] != oldest {
		t.Errorf("an eighth entry: prior_ends = %#v, want %d entries, the oldest first", eighth.PriorEnds, native.MarkPriorEndsMax)
	}
	same(t, "a kept end's replay", marks.ApplyEnd(marks.Record{MarkRecord: eighth}, answered(endIn(ownerKey(native.MarkEndCaseB, 1, 4), oldContext))), marks.EndAct{
		Answer: reply(ownerKeyName, native.MarkEndCaseB, 1, 4, endedAs(native.MarkEndCaseB, 4)), Requests: []marks.Retirement{retire(oldContext)},
	})

	cycled := standing(owner, 2, 1, 1)
	for n := uint64(1); n <= 6; n++ {
		src := marks.EndSource(ownerKey(native.MarkEndCaseA, 2, n))
		if n%2 == 0 {
			src = marks.OwnRetirement{}
		}
		act, ok := marks.ApplyEnd(marks.Record{MarkRecord: cycled}, endIn(src)).(marks.EndAct)
		if !ok || act.Write == nil {
			t.Fatalf("cycle %d: the end = %#v, want a write", n, act)
		}
		got := marks.ApplyMark(marks.Record{MarkRecord: *act.Write}, mark(source(owner, 2, n+1), authorities(decoded(owner, 2, "INFRA")), marks.NoEndKey{}))
		retake, ok := got.(marks.Retake)
		if !ok {
			t.Fatalf("cycle %d: the next mark = %#v, want a Retake", n, got)
		}
		cycled = retake.Write
		kinds := map[string]int{}
		for _, e := range cycled.PriorEnds {
			kinds[e.Case]++
		}
		if kinds[native.MarkEndCaseA] > 1 || kinds[native.MarkEndCaseC] > 1 {
			t.Errorf("cycle %d: one binding's cycles keep %#v, want at most one entry of each kind", n, cycled.PriorEnds)
		}
	}
}

func FuzzApplyEndIsIdempotent(f *testing.F) {
	const (
		curNone uint8 = iota
		curStanding
		curEnded
		curTombstone
		curBeside
	)
	const (
		fromOwnerKey uint8 = iota
		fromOperatorKey
		fromRetire
		fromOwnRetirement
	)
	const (
		notPending uint8 = iota
		ownPut
		writtenBack
		unsettled
	)
	// Each seed: the current form, its binding and N, its end's case; the source, the end's case,
	// binding and N, whether it names another owner; the pending form and whether it was answered.
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(5), false, notPending, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(0), uint8(2), uint8(7), false, notPending, false)
	f.Add(curStanding, uint8(2), uint8(8), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(7), false, notPending, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOperatorKey, uint8(1), uint8(1), uint8(9), false, notPending, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(1), uint8(1), uint8(9), false, notPending, true)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(5), true, notPending, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromRetire, uint8(0), uint8(0), uint8(0), false, notPending, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnRetirement, uint8(0), uint8(0), uint8(0), false, notPending, false)
	f.Add(curEnded, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(5), false, notPending, false)
	f.Add(curEnded, uint8(2), uint8(5), uint8(1), fromOwnerKey, uint8(1), uint8(2), uint8(5), false, notPending, true)
	f.Add(curBeside, uint8(3), uint8(1), uint8(0), fromOwnerKey, uint8(1), uint8(1), uint8(9), false, notPending, true)
	f.Add(curTombstone, uint8(2), uint8(5), uint8(2), fromOwnerKey, uint8(0), uint8(2), uint8(5), false, notPending, false)
	f.Add(curNone, uint8(0), uint8(0), uint8(0), fromRetire, uint8(0), uint8(0), uint8(0), false, writtenBack, false)
	f.Add(curNone, uint8(0), uint8(0), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(1), false, writtenBack, false)
	f.Add(curEnded, uint8(2), uint8(5), uint8(0), fromOperatorKey, uint8(0), uint8(2), uint8(6), false, writtenBack, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromOwnerKey, uint8(1), uint8(2), uint8(5), false, ownPut, false)
	f.Add(curStanding, uint8(2), uint8(5), uint8(0), fromRetire, uint8(0), uint8(0), uint8(0), false, unsettled, false)

	cases := []string{native.MarkEndCaseA, native.MarkEndCaseB, native.MarkEndCaseC, native.MarkEndCaseM}
	f.Fuzz(func(t *testing.T, curForm, curBinding, curN, curCase, from, endCase, endBinding, endN uint8, otherOwner bool, pendingForm uint8, wasAnswered bool) {
		recBinding, recN := uint64(curBinding%4), uint64(curN%9)+1
		var cur marks.Current = marks.NoRecord{}
		switch curForm % 5 {
		case curStanding:
			cur = marks.Record{MarkRecord: standing(owner, recBinding, recN, 4)}
		case curEnded:
			cur = marks.Record{MarkRecord: endedBy(standing(owner, recBinding, recN, 4), cases[curCase%4], recN, endedTime)}
		case curTombstone:
			cur = marks.Tombstone{MarkTombstone: tombstoneOf(standing(owner, recBinding, recN, 4), cases[curCase%4])}
		case curBeside:
			cur = marks.Record{MarkRecord: withPriorEnds(standing(owner, recBinding, recN, 6), priorEnd(owner, uint64(endBinding%4), native.MarkEndCaseB, uint64(endN%9)+1, t0))}
		}
		endOwner := owner
		if otherOwner {
			endOwner = other
		}
		end := native.MarkEnd{Kind: cases[endCase%2], N: uint64(endN%9) + 1, Actor: "actor-" + endOwner, BindingGeneration: uint64(endBinding % 4)}
		var src marks.EndSource
		switch from % 4 {
		case fromOwnerKey:
			src = marks.OwnerKey{Owner: endOwner, End: end}
		case fromOperatorKey:
			src = marks.OperatorKey{Owner: endOwner, End: end}
		case fromRetire:
			src = marks.Retire{}
		default:
			src = marks.OwnRetirement{}
		}
		in := endIn(src,
			registered("ctx-end", 410, decoded(endOwner, end.BindingGeneration)),
			lostHead("ctx-end-lost", 415, decoded(endOwner, end.BindingGeneration)),
			registered("ctx-rec", 420, decoded(owner, recBinding)),
			registered("ctx-u", 430, marks.Unanswered{Context: "ctx-u"}),
			registered("ctx-v", 440, marks.Void{Context: "ctx-v"}),
			retiredHead("ctx-retired", 450, decoded(endOwner, end.BindingGeneration)),
		)
		in.Answered = wasAnswered
		switch pendingForm % 4 {
		case ownPut:
			in.Pending = marks.PendingOwnPut{}
		case writtenBack:
			in.Pending = marks.PendingWrittenBack{Mark: pendingOf(source(owner, end.BindingGeneration, end.N)), Revision: 7}
		case unsettled:
			in.Pending = marks.ReconcileUnsettled{}
		}

		first := marks.ApplyEnd(cur, in)
		checkEndAct(t, first)
		again := in
		after := cur
		var owed []marks.Retirement
		switch d := first.(type) {
		case marks.Wait:
		case marks.EndAct:
			owed = d.Requests
			if d.Write != nil {
				after = marks.Record{MarkRecord: *d.Write}
			}
			if d.EndsPending {
				again.Pending = marks.NotPending{}
			}
			again.Answered = again.Answered || d.Answer != nil
		default:
			t.Fatalf("ApplyEnd = %#v, neither Wait nor an EndAct", first)
		}
		second := marks.ApplyEnd(after, again)
		if _, waited := first.(marks.Wait); waited {
			same(t, "an end that waited, applied again", second, marks.Wait{})
			return
		}
		act, ok := second.(marks.EndAct)
		if !ok {
			t.Fatalf("an end applied twice: the second = %#v, want an EndAct", second)
		}
		if act.Write != nil {
			t.Errorf("an end applied twice writes %#v again over %#v", *act.Write, after)
		}
		for _, r := range act.Requests {
			if !slices.Contains(owed, r) {
				t.Errorf("an end applied twice owes a new retirement %#v beyond %#v", r, owed)
			}
		}
	})
}
