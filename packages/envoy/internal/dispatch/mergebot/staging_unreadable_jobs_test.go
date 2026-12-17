package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type unreadableCompletedJobs struct {
	mergebot.StagingReads
	listingOnce bool
	listed      bool
}

func (g *unreadableCompletedJobs) RunJobs(context.Context, string, int64) ([]mergebot.RunJob, error) {
	return nil, errors.New("permanent attempt-jobs refusal")
}
func (g *unreadableCompletedJobs) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	if g.listingOnce && g.listed {
		return nil, errors.New("run listing is temporarily unavailable")
	}
	g.listed = true
	return g.StagingReads.StagingRuns(ctx, repo, sha)
}
func TestStagingCompletedRunStartsItsBoundBeforeUnreadableJobs(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{true, false} {
		t.Run(map[bool]string{true: "control_existing_stamp", false: "observed_completion"}[control], func(t *testing.T) {
			r := newStagingRig(t)
			r.g.noRuns = true
			r.step(t)
			r.g.noRuns = false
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
			if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes' where staging=$1`, s.ID); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if got := stagingForTimeout(t, r); got.Verdict != mergebot.StagingStalled {
				t.Fatalf("completed unreadable run retained repository authority: %+v", got)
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
	r.b.StagingGitHub = &unreadableCompletedJobs{StagingReads: r.g, listingOnce: true}
	r.step(t)
	if s := stagingForTimeout(t, r); s.Pushes[0].Run != 100 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("binding discarded its completed observation: %+v", s)
	}
}

type missingStagingRunListing struct{ *stagingReads }

func (missingStagingRunListing) StagingRuns(context.Context, string, string) ([]mergebot.StagingRun, error) {
	return nil, errors.New("run listing unavailable")
}
func TestStagingCancelRecoverySurvivesAnUnreadableCompletionListing(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	r.g.noRuns = false
	r.g.runs = []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 100, Attempt: 1}, Branch: s.Pushes[0].Ref}}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.b.StagingGitHub = missingStagingRunListing{r.g}
	r.step(t)
	if got := stagingForTimeout(t, r); len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("completion-listing error stopped cancellation recovery: %+v", got)
	}
}
