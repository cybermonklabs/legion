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

func runJobLayout(jobs []delivery.FetchedJob, staging bool, config mergebot.StagingConfig) ([]mergebot.RunJob, int) {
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
	return out, config.StagingCIIndex(out)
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
	out, ciIndex := runJobLayout(jobs, r.staging, r.stagingConfig)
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
		summary.FailedInGroupsStep = explains(job, r.stagingConfig)
		summary.FailedInSetupStep = failedInSetup(job, ciIndex >= 0, r.stagingConfig)
	}
	return out, nil
}

const mainRunEvent = "workflow_dispatch"

func (r Reads) MainRunsAt(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, r.stagingConfig.Workflow, mainRunEvent, sha)
	if err != nil {
		return nil, err
	}
	var out []mergebot.GroupRun
	for _, run := range runs {
		if run.HeadSHA == sha && run.HeadBranch != nil && *run.HeadBranch == "main" &&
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
	if run.RunID != id || run.HeadSHA != sha || run.Path != ".github/workflows/"+r.stagingConfig.Workflow ||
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
	if fields.SHA != sha || fields.Ref != "refs/heads/main" || fields.Event != mainRunEvent {
		return nil, fmt.Errorf("run %d's event fields do not identify a dispatch of main at %s", run, sha)
	}
	return fields.Inputs, nil
}
