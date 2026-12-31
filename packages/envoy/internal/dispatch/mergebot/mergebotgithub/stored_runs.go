package mergebotgithub

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// CIWorkflow is the workflow file whose runs the bot reads: GitHub's ci.yaml, the file its runs
// listings name.
const CIWorkflow = ".github/workflows/ci.yaml"

const mergeGroupEvent = "merge_group"

// StoredRunsReader reads the CI record's attempts of CIWorkflow's runs that event started at sha
// in repo (cievents.WorkflowRunsAt).
type StoredRunsReader func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error)

// WithStoredRuns makes OwnCI, MergeGroupRuns and EventRun take run state from stored where its
// answer is whole and holds each run's attempts from attempt 1 with that attempt's start;
// MergeGroupRuns also needs each run's newest attempt completed, and keeps the completed attempts
// it takes as it keeps those GitHub answers. Any other answer, or a failed read, reads GitHub as the
// reads without a store do.
func (r Reads) WithStoredRuns(stored StoredRunsReader) Reads {
	r.stored = stored
	return r
}

func (r Reads) storedAttempts(ctx context.Context, repo, sha, event string) ([][]cievents.StoredAttempt, bool) {
	if r.stored == nil {
		return nil, false
	}
	stored, err := r.stored(ctx, repo, sha, event)
	if err != nil {
		r.logger().WarnContext(ctx, "dispatch: merge bot: unreadable stored workflow runs; reading GitHub",
			"repo", repo, "sha", sha, "event", event, "error", err)
		return nil, false
	}
	if !stored.Whole || len(stored.Attempts) == 0 {
		return nil, false
	}
	var runs [][]cievents.StoredAttempt
	for i, attempt := range stored.Attempts {
		if i == 0 || attempt.RunID != stored.Attempts[i-1].RunID {
			runs = append(runs, nil)
		}
		run := &runs[len(runs)-1]
		if attempt.Attempt != len(*run)+1 || len(*run) == 0 && attempt.RunStartedAt == nil {
			return nil, false
		}
		*run = append(*run, attempt)
	}
	return runs, true
}

func storedRun(sha, event string, attempts []cievents.StoredAttempt) delivery.FetchedRun {
	newest := attempts[len(attempts)-1]
	attempt, created := newest.Attempt, attempts[0].RunStartedAt.UTC()
	run := delivery.FetchedRun{RunID: newest.RunID, RunAttempt: &attempt, HeadSHA: sha, Event: &event, Path: CIWorkflow,
		Status: newest.Status, CreatedAt: created, StartedAt: created}
	if newest.Conclusion != "" {
		conclusion := newest.Conclusion
		run.Conclusion = &conclusion
	}
	if newest.HeadBranch != "" {
		branch := newest.HeadBranch
		run.HeadBranch = &branch
	}
	if newest.RunStartedAt != nil {
		started := newest.RunStartedAt.UTC()
		run.RunStartedAt, run.StartedAt = &started, started
	}
	if newest.Status == "completed" {
		completed := newest.UpdatedAt.UTC()
		run.CompletedAt = &completed
	}
	return run
}

func (r Reads) runsAt(ctx context.Context, repo, owner, name, event, sha string) ([]delivery.FetchedRun, error) {
	if runs, ok := r.storedAttempts(ctx, repo, sha, event); ok {
		out := make([]delivery.FetchedRun, len(runs))
		for i, attempts := range runs {
			out[i] = storedRun(sha, event, attempts)
		}
		return out, nil
	}
	return delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, event, sha)
}

func (r Reads) storedGroupRuns(ctx context.Context, repo, sha string, now time.Time) ([]mergebot.GroupRun, bool) {
	runs, ok := r.storedAttempts(ctx, repo, sha, mergeGroupEvent)
	if !ok {
		return nil, false
	}
	for _, attempts := range runs {
		if attempts[len(attempts)-1].Status != "completed" {
			return nil, false
		}
	}
	var out []mergebot.GroupRun
	for _, attempts := range runs {
		for n := range attempts {
			run := groupRunOf(storedRun(sha, mergeGroupEvent, attempts[:n+1]))
			key := attemptKey{repo, run.ID, run.Attempt}
			if cached, held := r.attempts.runs[key]; held {
				run = cached.run
			}
			if run.Completed {
				r.attempts.runs[key] = completedAttempt{run: run, used: now}
			}
			out = append(out, run)
		}
	}
	return out, true
}

// EventRun is the bot's run among EventRuns' answer whose id is run, as its first attempt. It takes
// that attempt from the stored runs (WithStoredRuns) where their answer is whole and holds the run
// with a head branch; otherwise it reads EventRuns. The stored runs name no actor, so EventRuns
// alone finds which runs are the bot's.
func (r Reads) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	if runs, ok := r.storedAttempts(ctx, repo, sha, event); ok {
		for _, attempts := range runs {
			if attempts[0].RunID == run && attempts[0].HeadBranch != "" {
				return []mergebot.StagingRun{stagingRunOf(storedRun(sha, event, attempts[:1]))}, nil
			}
		}
	}
	runs, err := r.EventRuns(ctx, repo, sha, event)
	if err != nil {
		return nil, err
	}
	var out []mergebot.StagingRun
	for _, listed := range runs {
		if listed.ID == run {
			out = append(out, listed)
		}
	}
	return out, nil
}
