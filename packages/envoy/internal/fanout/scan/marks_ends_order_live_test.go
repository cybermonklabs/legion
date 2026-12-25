//go:build natslive

package scan_test

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// errNeverSettles is the answer of a record put that never settles.
var errNeverSettles = errors.New("the record put's answer never comes")

// unsettledStore is the partition's marks store adapter with every record put of session sid,
// once stuck is set, answered as one whose outcome is not known: its copy is written and its record
// put, first or resent, never settles.
type unsettledStore struct {
	scan.MarkStore
	sid   string
	stuck *atomic.Bool
}

func (s unsettledStore) Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
	if w.Session != s.sid || !s.stuck.Load() {
		return s.MarkStore.Write(ctx, owner, w)
	}
	if _, err := s.MarkStore.WriteBack(ctx, owner, w.Session, w.Copy, w.CopyLast); err != nil {
		return nil, err
	}
	return store.Unknown{Err: errNeverSettles}, nil
}

func (s unsettledStore) PutRecordAgain(ctx context.Context, owner *store.Owner, w store.MarkWrite, expected uint64) (store.WriteResult, error) {
	if w.Session != s.sid || !s.stuck.Load() {
		return s.MarkStore.PutRecordAgain(ctx, owner, w, expected)
	}
	return store.Unknown{Err: errNeverSettles}, nil
}

// An end whose record write never settles holds up no other session's end: the ends apply in order
// within a session alone, so while one session's end (a) resends its put, another session's end
// key, put after it, is applied and answered.
func TestAnUnsettledEndHoldsNoOtherSessionsEnd(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	stuck, other := w.sessionIn(t, "ses_end_stuck", 0), w.sessionIn(t, "ses_end_free", 0)
	w.owned(t, stuck, ctxN(1), 1)
	w.owned(t, other, ctxN(2), 1)
	var never atomic.Bool
	cfg := w.marksConfig("fanout-a", marksOn())
	cfg.MarksHooks.MarkStore = func(_ uint32, s scan.MarkStore) scan.MarkStore {
		return unsettledStore{MarkStore: s, sid: stuck, stuck: &never}
	}
	w.startMarked(t, cfg)
	for _, sid := range []string{stuck, other} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}
	never.Store(true)
	w.putOwnerEnd(t, stuck, native.MarkEndCaseA, 1, 1)
	w.requireNoEndAnswer(t, "while its record put never settles", stuck, ownerEndKey(t, stuck), 2*time.Second)
	w.putOwnerEnd(t, other, native.MarkEndCaseA, 1, 1)
	if answer := w.awaitEndAnswer(t, other, ownerEndKey(t, other)); !endedBy(answer, native.MarkEndCaseA, 1) {
		t.Errorf("the other session's end is answered %+v, want ended (a) at N 1", answer)
	}
	w.awaitEnded(t, other, native.MarkEndCaseA, 1)
	w.requireStanding(t, "while its end's put never settles", stuck, 1)
}

// An entry of prior_ends goes with its end key: once fan-out deletes the end key EndKeyKeep after
// its answer, the next record write drops the entry, while a record write before the delete keeps
// it.
func TestAnEntryGoesWithItsEndKey(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_entry_goes", 0)
	w.owned(t, sid, ctxN(1), 1)
	w.startMarked(t, w.endKeysConfig("fanout-a"))
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark of N 1 is answered %+v, want applied", answer)
	}
	seq := w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
	w.awaitEndAnswer(t, sid, ownerEndKey(t, sid))
	w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
		t.Fatalf("the mark of N 2 is answered %+v, want applied", answer)
	}
	entry := func(rec native.MarkRecord) bool {
		return slices.ContainsFunc(rec.PriorEnds, func(e native.MarkPriorEnd) bool {
			return e.Case == native.MarkEndCaseA && e.N == 1 && e.BindingGeneration == 1
		})
	}
	if rec := w.awaitRecord(t, sid, 2); !entry(rec) {
		t.Fatalf("the mark of N 2 written while the end key stands is %+v, want it to keep the end (a)'s entry", rec)
	}
	w.awaitEndKeyGone(t, "the end key's delete at its keep", seq)
	if answer := w.markAnswered(t, sid, 1, 3); answer.Applied == nil {
		t.Fatalf("the mark of N 3 is answered %+v, want applied", answer)
	}
	if rec := w.awaitRecord(t, sid, 3); entry(rec) {
		t.Errorf("the mark of N 3 written after the end key's delete is %+v, want the end (a)'s entry gone", rec)
	}
}
