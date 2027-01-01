package mergebotstore_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStalledEndingRejectsProgressBeyondItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"control_unchanged", "build", "send", "completion", "control_completed", "lost_work", "timeout"} {
		t.Run(phase, func(t *testing.T) {
			s, _, st := stagingFixture(t)
			completed := phase == "control_completed" || phase == "lost_work" || phase == "timeout"
			if phase == "send" || phase == "completion" || completed {
				if ok, err := s.RecordStagingBuild(t.Context(), st.Repo, st.ID, "sha", "tree", []string{"c1", "sha"}); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.IntendPush(t.Context(), st.Repo, st.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + st.ID.String() + "/1", Reason: mergebot.PushFirst}); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if phase == "completion" || completed {
				if ok, err := s.MarkPushSent(t.Context(), st.Repo, st.ID, 1); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.RecordStagingRun(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if completed {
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
			case "lost_work":
				if _, ok, err := s.ObserveCancels(t.Context(), st.Repo, st.ID, 1, 101, []string{"start"}, []int{}, mergebot.PushOutsideCancel); err != nil || !ok {
					t.Fatal(ok, err)
				}
			case "timeout":
				if ok, err := s.RecordStagingTimeout(t.Context(), st.Repo, st.ID, 1, 101, []string{"slow test"}); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			ended, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, before.Progress(), "expired snapshot", mergebot.ModeLand, nil)
			if err != nil || ended != strings.HasPrefix(phase, "control_") {
				t.Fatalf("stalled fence after %s = %v %v", phase, ended, err)
			}
			if !strings.HasPrefix(phase, "control_") {
				got, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active || got.Verdict != "" {
					t.Fatalf("stale stall overwrote progress: %+v %v %v", got, active, err)
				}
			}
		})
	}
}

func TestStalledEndingRejectsATerminalResultRecordedAfterItsSnapshot(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"control_unchanged", "green", "red"} {
		t.Run(phase, func(t *testing.T) {
			s, _, st := stagingFixture(t)
			recordedResult := phase == "green" || phase == "red"
			if phase == "send" || phase == "completion" || recordedResult {
				if ok, err := s.RecordStagingBuild(t.Context(), st.Repo, st.ID, "sha", "tree", []string{"c1", "sha"}); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.IntendPush(t.Context(), st.Repo, st.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + st.ID.String() + "/1", Reason: mergebot.PushFirst}); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if phase == "completion" || recordedResult {
				if ok, err := s.MarkPushSent(t.Context(), st.Repo, st.ID, 1); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.RecordStagingRun(t.Context(), st.Repo, st.ID, 1, 101); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			if recordedResult {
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
			case "green", "red":
				result := mergebot.StagingRunResult{State: mergebot.RunState(phase)}
				if phase == "red" {
					result.Cause.Unknown = "job timed out"
				}
				if ok, err := s.RecordStagingResult(t.Context(), st.Repo, st.ID, 1, 102, result); err != nil || ok {
					t.Fatalf("wrong run recorded a staging result: %v %v", ok, err)
				}
				if ok, err := s.RecordStagingResult(t.Context(), st.Repo, st.ID, 1, 101, result); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := s.RecordStagingResult(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingRunResult{State: mergebot.RunGreen}); err != nil || ok {
					t.Fatalf("a second observation replaced the stored result: %v %v", ok, err)
				}
			}
			ended, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, before.Progress(), "expired snapshot", mergebot.ModeLand, nil)
			if err != nil || ended != (phase == "control_unchanged") {
				t.Fatalf("stalled fence after %s = %v %v", phase, ended, err)
			}
			if phase != "control_unchanged" {
				got, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active || got.Verdict != "" {
					t.Fatalf("stale stall overwrote progress: %+v %v %v", got, active, err)
				}
				if recordedResult {
					result := got.Pushes[0].Result
					if result == nil || result.State != mergebot.RunState(phase) || phase == "red" && result.Cause.Unknown != "job timed out" {
						t.Fatalf("stored %s outcome = %+v", phase, result)
					}
				}
			}
		})
	}
}
