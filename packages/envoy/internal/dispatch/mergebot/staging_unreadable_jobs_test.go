package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type unreadableCompletedJobs struct{ mergebot.StagingReads }

func (g *unreadableCompletedJobs) RunJobs(context.Context, string, int64) ([]mergebot.RunJob, error) {
	return nil, errors.New("permanent attempt-jobs refusal")
}

type onceRunListing struct {
	mergebot.StagingReads
	listed bool
}

func (d *onceRunListing) EventRuns(ctx context.Context, repo, sha, event, ref string) ([]mergebot.StagingRun, error) {
	if d.listed {
		return nil, errors.New("run listing is temporarily unavailable")
	}
	d.listed = true
	return d.StagingReads.EventRuns(ctx, repo, sha, event, ref)
}

func (d *onceRunListing) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	if d.listed {
		return nil, errors.New("run listing is temporarily unavailable")
	}
	d.listed = true
	return d.StagingReads.EventRun(ctx, repo, sha, event, run)
}

func TestStagingCompletedRunStartsItsBoundBeforeUnreadableJobs(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{true, false} {
		t.Run(map[bool]string{true: "control_existing_stamp", false: "observed_completion"}[control], func(t *testing.T) {
			r := newStagingRig(t)
			r.g.noRuns = true
			r.step(t)
			r.g.noRuns = false
			// ci-ok failed: the bot reads the run's jobs for a lost or cancelled job that explains it
			// before the failure decides (spec R3), and here GitHub refuses them.
			r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"),
				check(2, "pr-title", actionsApp, "success")}, verdictStatus)
			r.b.StagingGitHub = &unreadableCompletedJobs{StagingReads: r.g}
			r.step(t)
			s := stagingForTimeout(t, r)
			if control {
				if _, err := r.s.RecordStagingCompletion(t.Context(), stagingRepo, s.ID, 1, 100); err != nil {
					t.Fatal(err)
				}
			}
			s = stagingForTimeout(t, r)
			if s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("unreadable jobs prevented recording an observed completion: %+v", s)
			}
			// Both waits after the completion end the wait for the jobs: the run has no result, and
			// the bot tests the same commit again, rather than stall the staging on its first run.
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '21 minutes' where staging=$1`, s.ID); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if got := stagingForTimeout(t, r); got.Verdict != "" || len(got.Pushes) != 2 || got.Cancels["the push run's jobs could not be read"] != 1 {
				t.Fatalf("a completed run whose jobs stay unreadable did not end with no result: %+v", got)
			}
		})
	}
}
func TestStagingBindingPersistsTheFirstCompletedObservation(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	r.g.noRuns = false
	r.b.StagingGitHub = &onceRunListing{StagingReads: &unreadableCompletedJobs{StagingReads: r.g}}
	r.step(t)
	if s := stagingForTimeout(t, r); s.Pushes[0].Run != 100 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("binding discarded its completed observation: %+v", s)
	}
}

func TestStagingCancelRecoverySurvivesAnUnreadableCompletionListing(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("run listing unavailable")}
	r.step(t)
	if got := stagingForTimeout(t, r); len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("completion-listing error stopped cancellation recovery: %+v", got)
	}
}
