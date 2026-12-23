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

const mainRunEvent = "workflow_dispatch"

// MainRunsAt lists CI dispatches of main at an exact commit. Unlike EventRuns,
// a full dispatch may be started by an identity other than the merge bot.
func (r Reads) MainRunsAt(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, mainRunEvent, sha)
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

// RunState reads the newest attempt, not attempt 1 as staging verdicts do.
func (r Reads) RunState(ctx context.Context, repo, sha string, id int64) (mergebot.GroupRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	run, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, name, id)
	if err != nil {
		return mergebot.GroupRun{}, err
	}
	if run.RunID != id || run.HeadSHA != sha || run.Path != ".github/workflows/ci.yaml" ||
		!strings.EqualFold(run.Repository, repo) || run.RunAttempt == nil || *run.RunAttempt <= 0 {
		return mergebot.GroupRun{}, fmt.Errorf("run %d does not identify a CI attempt at %s", id, sha)
	}
	state := stagingRunOf(run).GroupRun
	state.Attempt = *run.RunAttempt
	return state, nil
}

// MainRunInputs reads the input object that CI copied from the dispatch event.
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
