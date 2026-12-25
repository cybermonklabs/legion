//go:build natslive

package scan_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantTombstone puts tomb as sid's copy into envoy_fanout, as a deleted record leaves it.
func (w *marksWorld) plantTombstone(t *testing.T, sid string, tomb native.MarkTombstone) {
	t.Helper()
	value, err := native.EncodeMarkCopy(native.MarkCopy{Tombstone: &tomb})
	if err != nil {
		t.Fatalf("encode the tombstone of %s: %v", sid, err)
	}
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, value)
}

// echoOf is the echo an end answer to the end key key of endCase, binding and n carries.
func echoOf(key, endCase string, binding, n uint64) native.EndEcho {
	return native.EndEcho{Key: key, BindingGeneration: binding, N: n, Case: endCase}
}

// Every answer echoes its own request. With fan-out stopped, an operator's .op end (b) of N and
// then the owner's end (a) of N: (b) applies, and each key is answered with its own echo of key,
// binding generation, N and case, each reporting ended (b). The owner's end (a) of N, its record
// write held while the owner replaces it by an end (b) of N, is answered late with its own echo of
// (a), ended (a), before the end (b) that replaced it is answered ended (b) with its own. A late
// mark of N, below a re-mark at N + 1, is answered stale with its own key, binding generation, N
// and publication id. An end at a record ended (c), at a tombstone and with no record and no copy
// is answered ended (c), removed with the tombstone's binding generation and N, and absent. The
// owner's end (a) of 7 at a standing mark of 8 of its binding, and an end of a binding that nothing
// names, are each answered stale with its own echo.
func TestEveryAnswerEchoesItsRequest(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	both, late := w.sessionIn(t, "ses_echo_both", 0), w.sessionIn(t, "ses_echo_late", 0)
	endedC, tombed, absent := w.sessionIn(t, "ses_echo_c", 0), w.sessionIn(t, "ses_echo_tomb", 0), w.sessionIn(t, "ses_echo_absent", 0)
	stale, unnamed, held := w.sessionIn(t, "ses_echo_stale", 0), w.sessionIn(t, "ses_echo_unnamed", 0), w.sessionIn(t, "ses_echo_held", 0)
	w.owned(t, both, ctxN(1), 1)
	w.owned(t, late, ctxN(2), 1)
	w.owned(t, held, ctxN(3), 1)
	a := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, a.Partition)
	for _, sid := range []string{both, held} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	a.stop()

	w.putOpEnd(t, both, 1, 2)
	w.putOwnerEnd(t, both, native.MarkEndCaseA, 1, 2)
	c := w.standingOf(1)
	c.N = 3
	c.Ended = &native.MarkEnded{Case: native.MarkEndCaseC, N: 3, Applied: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}, At: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC), Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
	w.plantRecord(t, endedC, c)
	w.plantTombstone(t, tombed, native.MarkTombstone{Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 4, Case: native.MarkEndCaseA, N: 5, DeletedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 2, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"}})
	s := w.standingOf(1)
	s.N = 8
	w.plantRecord(t, stale, s)
	w.plantRecord(t, unnamed, w.standingOf(1))
	hooks := fanouttest.NewMarkHooks()
	b := marksOn()
	b.StoreHooks = hooks.Hooks()
	w.startMarked(t, w.marksConfig("fanout-b", b))

	for _, row := range []struct {
		name, sid, key, endCase string
		binding, n              uint64
		want                    func(native.EndAnswer) bool
	}{
		{"the operator's end (b)", both, opEndKey(t, both), native.MarkEndCaseB, 1, 2, func(a native.EndAnswer) bool { return endedBy(a, native.MarkEndCaseB, 2) }},
		{"the owner's end (a) of the same N", both, ownerEndKey(t, both), native.MarkEndCaseA, 1, 2, func(a native.EndAnswer) bool { return endedBy(a, native.MarkEndCaseB, 2) }},
		{"an end at a record ended (c)", endedC, ownerEndKey(t, endedC), native.MarkEndCaseA, 1, 3, func(a native.EndAnswer) bool { return endedBy(a, native.MarkEndCaseC, 3) }},
		{"an end at a tombstone", tombed, ownerEndKey(t, tombed), native.MarkEndCaseA, 4, 5, func(a native.EndAnswer) bool {
			return a.Removed != nil && *a.Removed == native.EndRemoved{BindingGeneration: 4, N: 5}
		}},
		{"an end with no record and no copy", absent, ownerEndKey(t, absent), native.MarkEndCaseA, 1, 1, func(a native.EndAnswer) bool { return a.Absent }},
		{"the owner's end (a) of 7 at a standing 8", stale, ownerEndKey(t, stale), native.MarkEndCaseA, 1, 7, func(a native.EndAnswer) bool {
			return a.Stale != nil && a.Stale.StandingN == 8
		}},
		{"an end of a binding nothing names", unnamed, ownerEndKey(t, unnamed), native.MarkEndCaseA, 9, 1, func(a native.EndAnswer) bool { return a.Stale != nil && a.Stale.StandingN == 1 }},
	} {
		if row.sid != both {
			w.putOwnerEnd(t, row.sid, row.endCase, row.binding, row.n)
		}
		answer := w.awaitEndAnswer(t, row.sid, row.key)
		if answer.Echo != echoOf(row.key, row.endCase, row.binding, row.n) || !row.want(answer) {
			t.Errorf("%s is answered %+v, want its own echo %+v and its state", row.name, answer, echoOf(row.key, row.endCase, row.binding, row.n))
		}
	}

	hold := hooks.HoldRecordWrite(held)
	key := ownerEndKey(t, held)
	w.putOwnerEnd(t, held, native.MarkEndCaseA, 1, 1)
	testwait.Receive(t, "the end (a)'s record write to be held", hold.Held())
	w.putOwnerEnd(t, held, native.MarkEndCaseB, 1, 1)
	hold.Release()
	answers := testwait.Until(t, "the answers to the held end (a) and to the end (b) that replaced it", func() ([]native.EndAnswer, bool) {
		var out []native.EndAnswer
		for _, m := range w.endAnswersTo(t, held, key) {
			out = append(out, *m.msg.EndAnswer)
		}
		return out, len(out) >= 2
	})
	if got := answers[0]; got.Echo != echoOf(key, native.MarkEndCaseA, 1, 1) || !endedBy(got, native.MarkEndCaseA, 1) {
		t.Errorf("the delayed answer to the held end (a) is %+v, want its own echo %+v, ended (a) at N 1", got, echoOf(key, native.MarkEndCaseA, 1, 1))
	}
	if got := answers[1]; got.Echo != echoOf(key, native.MarkEndCaseB, 1, 1) || !endedBy(got, native.MarkEndCaseB, 1) {
		t.Errorf("the end (b) that replaced the held end (a) is answered %+v, want its own echo %+v, ended (b) at N 1", got, echoOf(key, native.MarkEndCaseB, 1, 1))
	}

	id1, _ := w.mark(t, late, 1, 1)
	if answer := w.awaitAnswer(t, late, id1); answer.Applied == nil {
		t.Fatalf("the mark of N 1 is answered %+v, want applied", answer)
	}
	if answer := w.markAnswered(t, late, 1, 2); answer.Applied == nil {
		t.Fatalf("the re-mark at N 2 is answered %+v, want applied", answer)
	}
	id3, _ := w.mark(t, late, 1, 1)
	answer := w.awaitAnswer(t, late, id3)
	subject, _ := native.MarkSubject(nativeaccounts.RigOwner, late)
	if want := (native.MarkEcho{Key: subject, BindingGeneration: 1, N: 1, PublicationID: id3}); answer.Echo != want || answer.Stale == nil || answer.Stale.StandingN != 2 {
		t.Errorf("the late mark of N 1 is answered %+v, want stale at 2 with its own echo %+v", answer, want)
	}
	if strings.TrimSpace(answer.Echo.Key) == "" {
		t.Errorf("the late mark's answer echoes no key")
	}
}
