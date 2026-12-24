//go:build natslive

package scan_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantEnded puts sid's record ended (m) at N 1 of binding into envoy_session_marks and its copy
// into envoy_fanout, as a move back's retire leaves them.
func (w *marksWorld) plantEnded(t *testing.T, sid string, binding uint64) native.MarkRecord {
	t.Helper()
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	rec := native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: 1, PublicationID: strings.Repeat("b", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: w.notifications, Seq: 1}, MarkedAt: at,
		StoredVisibility: &native.Visibility{Known: true, Projects: []string{project}},
		Ended:            &native.MarkEnded{Case: native.MarkEndCaseM, N: 1, Applied: native.MarkPosition{StreamID: w.notifications, Seq: 2}, At: at, Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}},
		Version:          2, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the ended record: %v", err)
	}
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, value)
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	if err != nil {
		t.Fatalf("encode the ended record's copy: %v", err)
	}
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, copyValue)
	return rec
}

// A retake of a record a move back ended (m) takes the record, so it reads the session's heads and
// needs every live context to name the mark's owner: one whose contexts name the owner is applied
// as a retake, the ended mark kept among the record's earlier ends, and one whose context names
// another owner is refused not_owner with the ended record unchanged.
func TestARetakeAfterAMoveBackReadsTheHeads(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	owned, other := w.sessionIn(t, "ses_retake", 0), w.sessionIn(t, "ses_retake_other", 0)
	w.owned(t, owned, ctxN(1), 1)
	w.heads.ContextOf(other, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), "another-owner", 1)).Register()
	w.plantEnded(t, owned, 1)
	ended := w.plantEnded(t, other, 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))

	if answer := w.markAnswered(t, owned, 1, 2); answer.Applied == nil {
		t.Fatalf("the retake of the owner's own context is answered %+v, want applied", answer)
	}
	rec := w.awaitRecord(t, owned, 2)
	if rec.Ended != nil || len(rec.PriorEnds) != 1 || rec.PriorEnds[0].Case != native.MarkEndCaseM || rec.PriorEnds[0].N != 1 {
		t.Errorf("the retaken record is %+v, want standing at N 2 with the end (m) of N 1 kept", rec)
	}

	answer := w.markAnswered(t, other, 1, 2)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Fatalf("the retake over a context of another owner is answered %+v, want refused: not_owner", answer)
	}
	if got, _, ok := w.record(t, other); !ok || got.Version != ended.Version || got.Ended == nil {
		t.Errorf("after the refused retake the record is %+v (found %t), want the ended record unchanged", got, ok)
	}
}
