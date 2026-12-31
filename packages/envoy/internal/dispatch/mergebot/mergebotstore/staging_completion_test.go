package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// A wait at a completed run's conclusion is a database-time stamp on that push alone: no stamp
// before the completion, for another run, for an older push or for a push whose lost work is
// stored, and each later wait moves it on.
func TestStagingWaitStampsOnlyTheCompletedRunOfTheNewestPush(t *testing.T) {
	t.Parallel()
	s, _, st := pushStaging(t)
	if _, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 0); err == nil {
		t.Fatal("a wait with no selected run was recorded")
	}
	if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 101); err != nil || ok {
		t.Fatalf("a wait before the run's completion was recorded: %v %v", ok, err)
	}
	if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 102); err != nil || ok {
		t.Fatalf("a wait for another run was recorded: %v %v", ok, err)
	}
	if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
		t.Fatalf("the wait at the completed run was not recorded: %v %v", ok, err)
	}
	first, now, ok, err := s.InFlightStaging(t.Context(), st.Repo)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if p := first.Pushes[0]; p.WaitedAt.IsZero() || p.WaitedAt.Before(p.CompletedAt) || p.WaitedAt.After(now) {
		t.Fatalf("the wait is not a database-time stamp at or after the completion: %+v, database time %v", p, now)
	}
	if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
		t.Fatalf("a later wait was not recorded: %v %v", ok, err)
	}
	again, _, _, err := s.InFlightStaging(t.Context(), st.Repo)
	if err != nil || !again.Pushes[0].WaitedAt.After(first.Pushes[0].WaitedAt) || !again.Pushes[0].CompletedAt.Equal(first.Pushes[0].CompletedAt) {
		t.Fatalf("a later wait did not move the stamp on, or changed the completion: %+v after %+v, %v", again.Pushes[0], first.Pushes[0], err)
	}
	if ok, err := s.IntendPush(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingPush{N: 2, Ref: "automation/merge-bot/" + st.ID.String() + "/2", Reason: mergebot.PushOutsideCancel}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 101); err != nil || ok {
		t.Fatalf("a wait at an older push was recorded: %v %v", ok, err)
	}
	lost, _, lostStaging := pushStaging(t)
	if ok, err := lost.RecordStagingCompletion(t.Context(), lostStaging.Repo, lostStaging.ID, 1, 101); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, ok, err := lost.ObserveCancels(t.Context(), lostStaging.Repo, lostStaging.ID, 1, 101, []string{"start"}, []int{}, mergebot.PushOutsideCancel); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := lost.RecordStagingWait(t.Context(), lostStaging.Repo, lostStaging.ID, 1, 101); err != nil || ok {
		t.Fatalf("a wait at a push whose lost work is stored was recorded: %v %v", ok, err)
	}
}
