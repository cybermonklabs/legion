package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

func onlyCIJob(jobs []delivery.FetchedJob, single string) bool {
	return single != "" && len(jobs) == 1 && jobs[0].Name == single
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
	_, single := r.stagingJobs()
	oneJob := onlyCIJob(jobs, single)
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
		j.FailedInGroupsStep = explains(job, single)
		j.FailedInSetupStep = failedInSetup(job, oneJob)
		out[i] = j
	}
	return out, nil
}

const mainRunEvent = "workflow_dispatch"

func (r Reads) defaultBranch(ctx context.Context, owner, name string) (string, error) {
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	answer, err := r.client.Repository(ctx, token, owner, name)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(answer.FullName, owner+"/"+name) {
		return "", fmt.Errorf("GitHub did not identify repository %s/%s", owner, name)
	}
	return answer.DefaultBranch, nil
}

func (r Reads) MainRunsAt(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	branch, err := r.defaultBranch(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, r.stagingWorkflow(), mainRunEvent, sha)
	if err != nil {
		return nil, err
	}
	var out []mergebot.GroupRun
	for _, run := range runs {
		if run.HeadSHA == sha && run.HeadBranch != nil && *run.HeadBranch == branch &&
			run.Event != nil && *run.Event == mainRunEvent {
			out = append(out, stagingRunOf(run).GroupRun)
		}
	}
	return out, nil
}

func (r Reads) RunState(ctx context.Context, repo, sha string, id int64) (mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	run, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, name, id)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	if run.RunID != id || run.HeadSHA != sha || run.Path != ".github/workflows/"+r.stagingWorkflow() ||
		!strings.EqualFold(run.Repository, repo) || run.RunAttempt == nil || *run.RunAttempt <= 0 {
		return mergebot.GroupRun{}, fmt.Errorf("run %d does not identify a CI attempt at %s", id, sha)
	}
	state := stagingRunOf(run).GroupRun
	state.Attempt = *run.RunAttempt
	return state, nil
}

func (r Reads) MainRunInputs(ctx context.Context, repo, sha string, run int64) (json.RawMessage, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	branch, err := r.defaultBranch(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	const artifact = "event-fields"
	list, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run, artifact)
	if err != nil {
		return nil, err
	}
	if len(list) != 1 || list[0].Name != artifact {
		return nil, fmt.Errorf("run %d has no unique %s artifact", run, artifact)
	}
	raw, err := delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, list[0], "event-fields.json", 64<<10)
	if err != nil {
		return nil, err
	}
	var fields struct {
		Event  string          `json:"event_name"`
		SHA    string          `json:"sha"`
		Ref    string          `json:"ref"`
		Inputs json.RawMessage `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields.SHA != sha || fields.Ref != "refs/heads/"+branch || fields.Event != mainRunEvent {
		return nil, fmt.Errorf("run %d's event fields do not identify a dispatch of %s at %s", run, branch, sha)
	}
	return fields.Inputs, nil
}
