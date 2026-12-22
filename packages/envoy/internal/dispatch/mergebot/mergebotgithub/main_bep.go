package mergebotgithub

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// MainTargetsAt reports the latest completed one-job main push in the recent CI listing at the
// cutoff. Missing evidence is not a pass, and these outcomes do not authorize a keyed retry.
func (f *FlakyRecord) MainTargetsAt(ctx context.Context, repo string, through time.Time) ([]mergebot.ExecutedTarget, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	reads := f.reads
	runs, err := delivery.ListRecentMainCIPushes(ctx, reads.clock, reads.client, owner, name, through)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(runs, func(a, b delivery.FetchedRun) int {
		if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
			return order
		}
		return cmp.Compare(b.RunID, a.RunID)
	})
	for _, run := range runs {
		if run.HeadRepository != repo || run.HeadBranch == nil || *run.HeadBranch != "main" ||
			run.Event == nil || *run.Event != "push" || run.Path != ".github/workflows/ci.yaml" ||
			run.HeadSHA == "" || run.RunID <= 0 || run.RunAttempt == nil || *run.RunAttempt < 1 ||
			run.CompletedAt == nil || run.CompletedAt.IsZero() || run.CompletedAt.After(through) {
			continue
		}
		jobs, err := reads.listAttemptJobs(ctx, owner, name, run.RunID, *run.RunAttempt)
		if err != nil {
			return nil, err
		}
		if len(jobs) != 1 || jobs[0].Name != mergebot.CICheck {
			continue
		}
		job := jobs[0]
		if job.HeadSHA != run.HeadSHA || job.Status != "completed" || job.Conclusion == nil ||
			(cievidence.Conclusion(*job.Conclusion).Class() != cievidence.ClassPass && !failedExactly(job.Conclusion)) {
			return nil, nil
		}
		artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, reads.clock, reads.client, owner, name, run.RunID, mergebot.BazelBEPArtifact)
		if err != nil {
			return nil, err
		}
		return reads.bepTargets(ctx, owner, name, run.RunID, *run.RunAttempt, soleBEP(artifacts))
	}
	return nil, nil
}
