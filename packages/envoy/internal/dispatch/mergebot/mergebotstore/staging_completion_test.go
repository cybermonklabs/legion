package mergebotstore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestStagingCompletionObservationKeepsTheFirstDatabaseStamp(t *testing.T) {
	t.Parallel()
	s, _, st := pushStaging(t)
	if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 102); err != nil || ok {
		t.Fatalf("another run stamped completion: %v %v", ok, err)
	}
	if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
		t.Fatalf("selected run did not stamp completion: %v %v", ok, err)
	}
	first, now, ok, err := s.InFlightStaging(t.Context(), st.Repo)
	if err != nil || !ok || first.Pushes[0].CompletedAt.IsZero() || first.Pushes[0].CompletedAt.After(now) {
		t.Fatalf("completion is not a database-time observation: %+v %v %v", first, now, err)
	}
	if changed, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || changed {
		t.Fatalf("completion observation was replaced: %v %v", changed, err)
	}
	again, _, _, err := s.InFlightStaging(t.Context(), st.Repo)
	if err != nil || !again.Pushes[0].CompletedAt.Equal(first.Pushes[0].CompletedAt) {
		t.Fatalf("first observation changed: %+v %v", again, err)
	}
	if ok, err := s.IntendPush(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + st.ID.String() + "/2", Reason: mergebot.PushOutsideCancel}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || ok {
		t.Fatalf("stale push stamped a newer state: %v %v", ok, err)
	}
}
