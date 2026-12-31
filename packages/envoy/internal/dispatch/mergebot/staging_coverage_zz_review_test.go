package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestZZReviewACompletedStagingThatWaitsForCoverageEndsAtTheStallLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		lost               mergewindow.HeadRef
		current, wantSaved bool
	}{
		{name: "another_unjudged_input"},
		{name: "coverage_lost", lost: mergewindow.HeadRef{Number: 1, Head: "head-1"}, wantSaved: true},
		{name: "current_coverage_lost", lost: mergewindow.HeadRef{Number: 1, Head: "head-1"}, current: true, wantSaved: true},
		{name: "another_pull_at_the_same_head", lost: mergewindow.HeadRef{Number: 2, Head: "head-1"}},
		{name: "same_pull_at_an_older_head", lost: mergewindow.HeadRef{Number: 1, Head: "older-head"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:1]
			r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[:1]
			r.readiness.Evaluation.Admissions = r.readiness.Evaluation.Admissions[:1]
			r.recordGroup(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			first := r.first(t)
			_, finish := stagingCoverageGitHub(t, first, false)
			r.b.StagingGitHub = finish.reads
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			snapshot, evaluation := r.readiness.Snapshot, r.readiness.Evaluation
			pull := snapshot.PullRequests[0]
			pull.ChecksHead, pull.Unread = "", []string{mergewindow.UnreadChecks}
			snapshot.PullRequests = []mergewindow.PullRequest{pull}
			if !tc.current {
				evaluation.InputFingerprint += "-other"
			}
			evaluation.Admissions = nil
			if tc.lost.Head != "" {
				evaluation.Heads = []mergewindow.HeadVerdict{{Head: tc.lost.Head, PullRequests: []mergewindow.PullRequestVerdict{{
					Number: tc.lost.Number, Kind: mergewindow.NotJudged, UnreadRequiredStatus: mergebot.CIOKCheck,
				}}}}
			}
			mergebot.StagingEvaluationForTest(r.b, stagingRepo, snapshot, evaluation)
			finish.completed.Store(true)
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if got := r.first(t); got.Pushes[0].CompletedAt.IsZero() || got.Verdict != "" {
				t.Fatalf("premise: want the run's completion stored and no verdict: %+v", got)
			}
			staging, found, err := r.s.Staging(t.Context(), stagingRepo, first.ID)
			if err != nil || !found || len(staging.Pushes) != 1 {
				t.Fatalf("read the exact staging: found=%t pushes=%+v err=%v", found, staging.Pushes, err)
			}
			if got := staging.Pushes[0].Result; (got != nil) != tc.wantSaved {
				t.Fatalf("saved run result = %+v, want one only when a member lost a required status", got)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '5 hours' where staging=$1`, first.ID); err != nil {
				t.Fatal(err)
			}
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
			if got := r.first(t); got.Verdict != mergebot.StagingStalled {
				t.Fatalf("five hours after its run completed the staging has verdict %q, want %q", got.Verdict, mergebot.StagingStalled)
			}
		})
	}
}
