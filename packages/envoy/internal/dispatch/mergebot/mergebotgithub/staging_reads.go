package mergebotgithub

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (r Reads) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	runs, err := delivery.ListStagingRuns(ctx, r.clock, r.client, owner, name, sha)
	if err != nil {
		return nil, err
	}
	out := make([]mergebot.StagingRun, 0, len(runs))
	for _, run := range runs {
		if run.HeadSHA != sha {
			continue
		}
		if run.RunAttempt == nil || *run.RunAttempt != 1 {
			run, err = delivery.FetchMergeGroupAttempt(ctx, r.clock, r.client, owner, name, run.RunID, 1)
			if err != nil {
				return nil, err
			}
		}
		out = append(out, stagingRunOf(run))
	}
	return out, nil
}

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

func (r Reads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	jobs, err := r.listAttemptJobs(ctx, owner, name, run, 1)
	if err != nil {
		return nil, err
	}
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
		j.FailedInSetupStep = failedInSetup(job)
		out[i] = j
	}
	return out, nil
}
func (r Reads) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	jobs, err := r.listAttemptJobs(ctx, owner, name, run, 1)
	if err != nil {
		return nil, err
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run, "")
	if err != nil {
		return nil, err
	}
	byName := map[string]delivery.FetchedArtifact{}
	for _, a := range artifacts {
		byName[a.Name] = a
	}
	var out []mergebot.ExecutedTarget
	for _, job := range jobs {
		if job.CheckRunID == 0 {
			continue
		}
		a, ok := byName[mergebot.ExecutedTargetsArtifactPrefix+strconv.FormatInt(job.CheckRunID, 10)]
		if !ok {
			continue
		}
		data, err := delivery.ReadArtifactFile(ctx, r.clock, r.client, owner, name, a, mergebot.ExecutedTargetsName, cievidence.FailedTargetsLimit)
		if err != nil {
			if errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
				errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) ||
				errors.Is(err, delivery.ErrRunRefused) {
				// Permanent refusal is missing execution proof, not a reason to
				// retain this staging forever. Transient reads still retry.
				continue
			}
			return nil, err
		}
		// Unusable execution evidence denies pairs; it cannot clear on another read.
		out = append(out, executedTargetsOf(data)...)
	}
	return out, nil
}

// executedTargetsOf decodes one complete version-1 executed-targets.json, keeping only spawns
// with a complete key and a stated cache outcome. Any other file is no evidence.
func executedTargetsOf(data []byte) []mergebot.ExecutedTarget {
	var payload struct {
		Version  int  `json:"version"`
		Complete bool `json:"complete"`
		Targets  []struct {
			Label  string `json:"label"`
			Status string `json:"status"`
			Spawns []struct {
				Key      string `json:"key"`
				CacheHit *bool  `json:"cache_hit"`
			} `json:"spawns"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || payload.Version != 1 || !payload.Complete {
		return nil
	}
	out := make([]mergebot.ExecutedTarget, 0, len(payload.Targets))
	for _, target := range payload.Targets {
		t := mergebot.ExecutedTarget{Label: target.Label, Status: target.Status}
		for _, spawn := range target.Spawns {
			if spawn.CacheHit == nil || !lowerHex(spawn.Key, 64) {
				continue
			}
			t.Spawns = append(t.Spawns, mergebot.ExecutedSpawn{Key: spawn.Key, CacheHit: *spawn.CacheHit})
		}
		out = append(out, t)
	}
	return out
}
func (r Reads) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return time.Time{}, err
	}
	fetched, err := delivery.FetchMergeGroupAttempt(ctx, r.clock, r.client, owner, name, run, attempt)
	if err != nil {
		return time.Time{}, err
	}
	if fetched.StartedAt.IsZero() {
		return time.Time{}, errors.New("attempt has no GitHub start")
	}
	return fetched.StartedAt, nil
}
