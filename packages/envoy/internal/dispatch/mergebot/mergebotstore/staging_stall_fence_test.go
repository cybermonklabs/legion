package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStalledEndingRejectsProgressBeyondItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"control_unchanged", "build", "send", "completion", "wait"} {
		t.Run(phase, func(t *testing.T) {
			s, _, st := stagingFixture(t)
			if phase == "send" || phase == "completion" || phase == "wait" {
				if ok, err := s.RecordStagingBuild(t.Context(), st.Repo, st.ID, "sha", "tree", []string{"c1", "sha"}); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.IntendPush(t.Context(), st.Repo, st.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + st.ID.String() + "/1", Reason: mergebot.PushFirst}); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if phase == "completion" || phase == "wait" {
				if ok, err := s.MarkPushSent(t.Context(), st.Repo, st.ID, 1); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.RecordStagingRun(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if phase == "wait" {
				if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			before, _, ok, err := s.InFlightStaging(t.Context(), st.Repo)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			switch phase {
			case "build":
				if ok, err := s.RecordStagingBuild(t.Context(), st.Repo, st.ID, "sha", "tree", []string{"c1", "sha"}); err != nil || !ok {
					t.Fatal(ok, err)
				}
			case "send":
				if ok, err := s.MarkPushSent(t.Context(), st.Repo, st.ID, 1); err != nil || !ok {
					t.Fatal(ok, err)
				}
			case "completion":
				if ok, err := s.RecordStagingCompletion(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			case "wait":
				if ok, err := s.RecordStagingWait(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			ended, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, before.Progress(), "expired snapshot", mergebot.ModeLand)
			if err != nil || ended != (phase == "control_unchanged") {
				t.Fatalf("stalled fence after %s = %v %v", phase, ended, err)
			}
			if phase != "control_unchanged" {
				got, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active || got.Verdict != "" {
					t.Fatalf("stale stall overwrote progress: %+v %v %v", got, active, err)
				}
			}
		})
	}
}
