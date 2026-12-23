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

func onlyCIJob(jobs []delivery.FetchedJob) bool {
	return len(jobs) == 1 && jobs[0].Name == mergebot.CICheck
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
	oneJob := onlyCIJob(jobs)
	out := make([]mergebot.RunJob, len(jobs))
	for i, job := range jobs {
		j := mergebot.RunJob{CheckRunID: job.CheckRunID, Name: job.Name, HeadSHA: job.HeadSHA, Status: job.Status, Steps: len(job.Steps)}
		if job.Conclusion != nil {
			j.Conclusion = *job.Conclusion
		}
		if job.CompletedAt != nil {
			j.CompletedAt = *job.CompletedAt
		}
		for _, step := range job.Steps {
			if step.Conclusion != nil && cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				j.FailedSteps++
			}
		}
		j.FailedInGroupsStep = explains(job)
		j.FailedInSetupStep = failedInSetup(job, oneJob)
		out[i] = j
	}
	return out, nil
}
