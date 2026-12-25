//go:build natslive

package scan_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type conflictCopyWrites struct {
	mu     sync.Mutex
	values [][]byte
}

func (w *conflictCopyWrites) all() [][]byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.values)
}

type conflictCopyStore struct {
	scan.MarkStore
	sid    string
	writes *conflictCopyWrites
}

func (s conflictCopyStore) WriteBack(ctx context.Context, owner *store.Owner, sid string, value []byte, last uint64) (uint64, error) {
	if sid == s.sid {
		s.writes.mu.Lock()
		s.writes.values = append(s.writes.values, slices.Clone(value))
		s.writes.mu.Unlock()
	}
	return s.MarkStore.WriteBack(ctx, owner, sid, value, last)
}

func TestACASConflictingCreateReanswersTheStandingMark(t *testing.T) {
	t.Parallel()
	casConflictReanswer(t, false, "")
}

func TestACASConflictingRaiseReanswersTheStandingMark(t *testing.T) {
	t.Parallel()
	casConflictReanswer(t, true, "")
}

func TestACASConflictPreservesANewerCopy(t *testing.T) {
	t.Parallel()
	casConflictReanswer(t, false, "newer")
}

func TestACASConflictPreservesAnUnlandedEnd(t *testing.T) {
	t.Parallel()
	casConflictReanswer(t, true, "ended")
}

func casConflictReanswer(t *testing.T, raise bool, replace string) {
	t.Helper()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_cas_same", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	cfg, hooks := heldMarks()
	steps, copies := &markSteps{}, &conflictCopyWrites{}
	config := w.marksConfig("fanout-a", cfg)
	config.MarksHooks.MarkStore = func(_ uint32, adapter scan.MarkStore) scan.MarkStore {
		return conflictCopyStore{MarkStore: steppingStore{MarkStore: adapter, sid: sid, steps: steps}, sid: sid, writes: copies}
	}
	w.startMarked(t, config)
	w.awaitRegistered(t, c)
	var expected uint64
	n := uint64(1)
	if raise {
		id, _ := w.mark(t, sid, 1, 1)
		if a := w.awaitAnswer(t, sid, id); a.Applied == nil {
			t.Fatalf("the first mark is answered %+v, want applied", a)
		}
		_, expected, _ = w.record(t, sid)
		n = 2
	}
	before := len(steps.puts())
	held := hooks.HoldRecordWrite(sid)
	t.Cleanup(held.Release)
	id, _ := w.mark(t, sid, 1, n)
	testwait.Receive(t, "the record put held after its copy write", held.Held())
	ownCopy, ok := w.copyOf(t, sid)
	if !ok || ownCopy.Record == nil {
		t.Fatalf("with the record put held the copy is %+v (found %t), want its mark", ownCopy, ok)
	}
	landed := *ownCopy.Record
	landed.Term = earlierTerm
	at, err := w.deposedPut(t, sid, landed, expected)
	if err != nil {
		t.Fatalf("the twin's record put before this process's put: %v", err)
	}
	wantCopy := native.MarkCopy{Record: &landed}
	if replace != "" {
		replacement := *ownCopy.Record
		replacement.Version++
		if replace == "ended" {
			replacement.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: n, Applied: replacement.Source, At: replacement.MarkedAt, Snapshot: native.MarkPosition{StreamID: w.streamIdentity(t, "KV_envoy_context_records"), Seq: 1}}
		} else {
			replacement.N++
		}
		wantCopy = native.MarkCopy{Record: &replacement}
		w.putCopy(t, sid, wantCopy)
	}
	held.Release()
	if a := w.awaitAnswer(t, sid, id); a.Applied == nil {
		t.Errorf("the CAS-conflicting mark is answered %+v, want applied from the standing record", a)
	}
	if got, revision, found := w.record(t, sid); !found || revision != at || !reflect.DeepEqual(got, landed) {
		t.Errorf("after the answer the record is %+v at %d (found %t), want the twin's unchanged record %+v at %d", got, revision, found, landed, at)
	}
	if got, found := w.copyOf(t, sid); !found || !reflect.DeepEqual(got, wantCopy) {
		t.Errorf("after the CAS conflict the copy is %+v (found %t), want %+v", got, found, wantCopy)
	}
	if got := steps.puts()[before:]; !slices.Equal(got, []string{"write refused 10071"}) {
		t.Errorf("the mark's record puts are %v, want one CAS refusal and no record rewrite", got)
	}
	writes := copies.all()
	if replace != "" {
		if len(writes) != 0 {
			t.Errorf("a replacement copy caused %d copy rewrites, want none", len(writes))
		}
	} else if len(writes) != 1 {
		t.Errorf("the CAS conflict caused %d copy rewrites, want only the rewrite from the leader-read record", len(writes))
	} else if got, err := native.DecodeMarkCopy(writes[0]); err != nil || !reflect.DeepEqual(got, wantCopy) {
		t.Errorf("the copy rewrite is %+v, %v, want only the leader-read record, with no refusal write-back", got, err)
	}
}

func TestACASConflictingCreateRaisesALowerN(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{n: 2, binding: 1, landedN: 1, landedBinding: 1, answer: "applied"})
}

func TestACASConflictingRaiseRaisesALowerN(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{base: 1, n: 3, binding: 1, landedN: 2, landedBinding: 1, answer: "applied"})
}

func TestACASConflictWithALaterNAnswersStale(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{n: 1, binding: 1, landedN: 2, landedBinding: 1, answer: "stale"})
}

func TestACASConflictWithAnOlderBindingTakesTheRecord(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{n: 1, binding: 2, landedN: 1, landedBinding: 1, answer: "applied"})
}

func TestACASConflictWithANewerBindingAnswersEnded(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{n: 1, binding: 1, landedN: 1, landedBinding: 2, answer: "ended"})
}

func TestACASConflictWithAnotherOwnerAnswersNotOwner(t *testing.T) {
	t.Parallel()
	casConflictOther(t, casOther{n: 1, binding: 1, landedN: 1, landedBinding: 1, otherOwner: true, answer: "not_owner"})
}

type casOther struct {
	base, n, binding       uint64
	landedN, landedBinding uint64
	otherOwner             bool
	answer                 string
}

func casConflictOther(t *testing.T, row casOther) {
	t.Helper()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_cas_other", 0)
	c := w.owned(t, sid, ctxN(1), row.binding)
	cfg, hooks := heldMarks()
	steps := &markSteps{}
	config := w.marksConfig("fanout-a", cfg)
	config.MarksHooks.MarkStore = func(_ uint32, adapter scan.MarkStore) scan.MarkStore {
		return steppingStore{MarkStore: adapter, sid: sid, steps: steps}
	}
	w.startMarked(t, config)
	w.awaitRegistered(t, c)
	var expected uint64
	if row.base != 0 {
		id, _ := w.mark(t, sid, row.binding, row.base)
		if a := w.awaitAnswer(t, sid, id); a.Applied == nil {
			t.Fatalf("the first mark is answered %+v, want applied", a)
		}
		_, expected, _ = w.record(t, sid)
	}
	before := len(steps.puts())
	held := hooks.HoldRecordWrite(sid)
	t.Cleanup(held.Release)
	id, _ := w.mark(t, sid, row.binding, row.n)
	testwait.Receive(t, "the record put held after its copy write", held.Held())
	copy, ok := w.copyOf(t, sid)
	if !ok || copy.Record == nil {
		t.Fatalf("with the record put held the copy is %+v (found %t), want its mark", copy, ok)
	}
	landed := *copy.Record
	landed.N, landed.BindingGeneration, landed.Term = row.landedN, row.landedBinding, earlierTerm
	if row.otherOwner {
		landed.Owner, landed.Lane = "other-owner", native.OwnerWakePrefix+"other-owner"
	}
	at, err := w.deposedPut(t, sid, landed, expected)
	if err != nil {
		t.Fatalf("the other mark's record put before this process's put: %v", err)
	}
	held.Release()
	a := w.awaitAnswer(t, sid, id)
	wantPuts := []string{"write refused 10071"}
	switch row.answer {
	case "applied":
		if a.Applied == nil {
			t.Errorf("the CAS-conflicting mark is answered %+v, want applied", a)
		}
		wantPuts = append(wantPuts, "write store.Stored")
		if rec, revision, found := w.record(t, sid); !found || revision <= at || rec.N != row.n || rec.BindingGeneration != row.binding || rec.Version != landed.Version+1 || rec.PublicationID != id || rec.Ended != nil {
			t.Errorf("after the answer the record is %+v at %d (found %t), want the requested mark over %+v at %d", rec, revision, found, landed, at)
		} else if got, found := w.copyOf(t, sid); !found || got.Record == nil || !reflect.DeepEqual(*got.Record, rec) {
			t.Errorf("after the answer the copy is %+v (found %t), want the applied record %+v", got, found, rec)
		}
	case "stale":
		if a.Stale == nil || a.Stale.StandingN != row.landedN {
			t.Errorf("the CAS-conflicting mark is answered %+v, want stale at N %d", a, row.landedN)
		}
	case "ended":
		if a.Ended == nil || a.Ended.Case != native.MarkEndCaseB || a.Ended.N != row.n {
			t.Errorf("the CAS-conflicting mark is answered %+v, want its older binding ended (b) at N %d", a, row.n)
		}
	case "not_owner":
		if a.Refused == nil || a.Refused.Reason != native.MarkRefusalNotOwner {
			t.Errorf("the CAS-conflicting mark is answered %+v, want refused: not_owner from the standing owner", a)
		}
	}
	if row.answer != "applied" {
		if got, revision, found := w.record(t, sid); !found || revision != at || !reflect.DeepEqual(got, landed) {
			t.Errorf("after the answer the record is %+v at %d (found %t), want the unchanged record %+v at %d", got, revision, found, landed, at)
		}
	}
	if got := steps.puts()[before:]; !slices.Equal(got, wantPuts) {
		t.Errorf("the mark's record puts are %v, want %v", got, wantPuts)
	}
}
