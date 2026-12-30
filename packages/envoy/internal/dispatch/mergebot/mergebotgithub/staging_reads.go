package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func stagingRunOf(run delivery.FetchedRun) mergebot.StagingRun {
	s := mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: run.RunID, Attempt: 1, Completed: run.Status == "completed"}}
	if run.HeadBranch != nil {
		s.Branch = *run.HeadBranch
	}
	if run.Conclusion != nil {
		s.Conclusion = *run.Conclusion
	}
	if run.CompletedAt != nil {
		s.CompletedAt = *run.CompletedAt
	}
	return s
}

func runJobLayout(jobs []delivery.FetchedJob, staging bool) ([]mergebot.RunJob, int) {
	out := make([]mergebot.RunJob, len(jobs))
	for index, job := range jobs {
		out[index] = mergebot.RunJob{CheckRunID: job.CheckRunID, Name: job.Name, HeadSHA: job.HeadSHA, Status: job.Status, Steps: len(job.Steps)}
		if job.Conclusion != nil {
			out[index].Conclusion = *job.Conclusion
		}
	}
	if !staging && len(jobs) != 1 {
		return out, -1
	}
	return out, mergebot.StagingCIIndex(out)
}

func (r Reads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	jobs, err := r.listAttemptJobs(ctx, owner, name, run, 1)
	if err != nil {
		return nil, err
	}
	out, ciIndex := runJobLayout(jobs, r.staging)
	for index, job := range jobs {
		summary := &out[index]
		if job.CompletedAt != nil {
			summary.CompletedAt = *job.CompletedAt
		}
		for _, step := range job.Steps {
			if step.Conclusion != nil && cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				summary.FailedSteps++
			}
		}
		summary.FailedInGroupsStep = explains(job)
		summary.FailedInSetupStep = failedInSetup(job, ciIndex >= 0)
	}
	return out, nil
}
