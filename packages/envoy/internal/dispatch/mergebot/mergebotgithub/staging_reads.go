package mergebotgithub

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// stagingStatusPages bounds the pages of 100 statuses that ChecksAt reads at a commit. A commit
// with more answers an error, and the landing asks again at its next step.
const stagingStatusPages = 10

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

// ChecksAt reads, at the commit sha of repo, the newest run of each of names from each App: the
// largest id of GitHub's listing of every attempt of that name (CheckRunsAt, filter=all). Each name
// is its own listing, so the runs of other names, however many, cost no page. The statuses are
// those of names in the commit's combined status, which holds the newest status of each context.
func (r Reads) ChecksAt(ctx context.Context, repo, sha string, names []string) ([]mergebot.StagingCheck, []mergewindow.CommitStatus, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return nil, nil, err
	}
	type key struct {
		name string
		app  int64
	}
	newest := map[key]mergebot.StagingCheck{}
	for _, check := range names {
		listed, err := r.client.CheckRunsAt(ctx, token, owner, name, sha, check)
		if err != nil {
			return nil, nil, err
		}
		for _, run := range listed {
			k := key{run.Name, run.AppID}
			if earlier, found := newest[k]; found && earlier.ID > run.ID {
				continue
			}
			newest[k] = mergebot.StagingCheck{ID: run.ID, Name: k.name, App: k.app, Status: run.Status, Conclusion: run.Conclusion, CompletedAt: run.CompletedAt}
		}
	}
	runs := slices.Collect(maps.Values(newest))
	slices.SortFunc(runs, func(a, b mergebot.StagingCheck) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.App, b.App))
	})
	combined, err := r.client.CommitStatuses(ctx, token, owner, name, sha, stagingStatusPages, nil)
	if err != nil {
		return nil, nil, err
	}
	var statuses []mergewindow.CommitStatus
	for _, status := range combined {
		if slices.Contains(names, status.GetContext()) {
			statuses = append(statuses, mergewindow.CommitStatus{Context: status.GetContext(), State: status.GetState()})
		}
	}
	return runs, statuses, nil
}

// ActionsRunsOfChecks is the Actions run and attempt behind each check run of checks at the commit
// sha of repo, each run and attempt once, in order of run and attempt. It lists every Actions run of
// the commit, of any workflow and event, and the jobs of each attempt of each run; a job whose
// check_run_url names one of checks gives its run and attempt (delivery.FetchedJob.CheckRunID).
// GitHub does not document that a job's id is its check run's, so the match reads that URL alone.
// A check run that no job names, such as one another App posted, gives none. The newest attempt of
// a run carries the run's conclusion where the run completed; an earlier attempt carries none.
func (r Reads) ActionsRunsOfChecks(ctx context.Context, repo, sha string, checks []int64) ([]mergebot.GroupRun, error) {
	if len(checks) == 0 {
		return nil, nil
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	runs, err := delivery.ListActionsRunsAt(ctx, r.clock, r.client, owner, name, sha)
	if err != nil {
		return nil, err
	}
	var out []mergebot.GroupRun
	for _, run := range runs {
		if run.HeadSHA != sha {
			continue
		}
		last := 1
		if run.RunAttempt != nil {
			last = max(*run.RunAttempt, 1)
		}
		for attempt := 1; attempt <= last; attempt++ {
			jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, name, run.RunID, attempt)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(jobs, func(job delivery.FetchedJob) bool { return job.CheckRunID > 0 && slices.Contains(checks, job.CheckRunID) }) {
				found := mergebot.GroupRun{ID: run.RunID, Attempt: attempt, HeadSHA: sha}
				if attempt == last && run.Status == "completed" && run.Conclusion != nil {
					found.Completed, found.Conclusion = true, *run.Conclusion
				}
				out = append(out, found)
			}
		}
	}
	slices.SortFunc(out, func(a, b mergebot.GroupRun) int { return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Attempt, b.Attempt)) })
	return out, nil
}
