package mergebotgithub

import (
	"cmp"
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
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
func (r Reads) ChecksAt(ctx context.Context, repo, sha string, names []string) ([]mergewindow.CheckRun, []mergewindow.CommitStatus, error) {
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
	type held struct {
		id  int64
		run mergewindow.CheckRun
	}
	newest := map[key]held{}
	for _, check := range names {
		listed, err := r.client.CheckRunsAt(ctx, token, owner, name, sha, check)
		if err != nil {
			return nil, nil, err
		}
		for _, run := range listed {
			k := key{run.Name, run.AppID}
			if earlier, found := newest[k]; found && earlier.id > run.ID {
				continue
			}
			class := cievidence.Conclusion(run.Conclusion).Class()
			newest[k] = held{run.ID, mergewindow.CheckRun{Name: k.name, Conclusion: run.Conclusion, App: k.app,
				Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled, Running: run.Status != "completed"}}
		}
	}
	runs := make([]mergewindow.CheckRun, 0, len(newest))
	for _, h := range newest {
		runs = append(runs, h.run)
	}
	slices.SortFunc(runs, func(a, b mergewindow.CheckRun) int {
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
