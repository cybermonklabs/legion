package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errWorkflowPayload = errors.New("workflow envelope: a run fact is missing or malformed")

func storeChecksDelivery(ctx context.Context, clock pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, payload map[string]string, relayed relayedCompletions) error {
	if payload["kind"] != "workflow" {
		return nil
	}
	repoFull := settings.DeployRepo
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return err
	}
	run, err := checksRunFromPayload(payload)
	if err != nil {
		return err
	}
	row := StoredRun(repoFull, DeliveryRunKindPRChecks, run)
	row.keepCreatedAt, row.keepHeadCommitAt = payload["created_at"] == "", payload["head_commit_at"] == ""
	stored, err := storeCheckRun(ctx, pool, row, run.Status, run.UpdatedAt)
	if err != nil || !stored.jobsDue {
		return err
	}
	if stored.accepted {
		relayed.accepted(repoFull, run)
	}
	jobsErr := storeAttemptJobs(ctx, pageRetry(clock), pool, github, repoFull, settings.Production(), owner, repo, run)
	if !errors.Is(jobsErr, ErrRunNotFound) {
		return jobsErr
	}
	_, readErr := FetchWorkflowRun(ctx, clock, github, owner, repo, run.RunID)
	switch {
	case readErr == nil:
		return fmt.Errorf("%w: %v", errAttemptJobsNotFound, jobsErr)
	case !errors.Is(readErr, ErrRunNotFound):
		return fmt.Errorf("%w: %v; the run's read: %v", errAttemptJobsNotFound, jobsErr, readErr)
	}
	if err := MarkRunJobsUnfetchable(ctx, pool, repoFull, run.RunID, run.RunAttempt, readErr.Error()); err != nil {
		return fmt.Errorf("mark the jobs of run %d attempt %d unfetchable: %w", run.RunID, *run.RunAttempt, err)
	}
	return fmt.Errorf("run %d attempt %d: %w", run.RunID, *run.RunAttempt, readErr)
}

func checksRunFromPayload(payload map[string]string) (FetchedRun, error) {
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return FetchedRun{}, fmt.Errorf("%w %q: %w", errWorkflowRunID, payload["run_id"], err)
	}
	attempt, err := strconv.Atoi(payload["run_attempt"])
	if err != nil || attempt < 1 {
		return FetchedRun{}, fmt.Errorf("%w: run %d: run_attempt %q", errWorkflowPayload, runID, payload["run_attempt"])
	}
	status := payload["status"]
	if status == "" || payload["head_sha"] == "" {
		return FetchedRun{}, fmt.Errorf("%w: run %d: status %q, head_sha %q", errWorkflowPayload, runID, status, payload["head_sha"])
	}
	at := func(field string) (time.Time, bool, error) {
		raw := payload[field]
		if raw == "" {
			return time.Time{}, false, nil
		}
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("%w: run %d: %s %q", errWorkflowPayload, runID, field, raw)
		}
		return parsed, true, nil
	}
	started, haveStarted, err := at("run_started_at")
	if err != nil {
		return FetchedRun{}, err
	}
	updated, haveUpdated, err := at("updated_at")
	if err != nil {
		return FetchedRun{}, err
	}
	created, haveCreated, err := at("created_at")
	if err != nil {
		return FetchedRun{}, err
	}
	headCommit, haveHeadCommit, err := at("head_commit_at")
	if err != nil {
		return FetchedRun{}, err
	}
	if !haveStarted || !haveUpdated {
		return FetchedRun{}, fmt.Errorf("%w: run %d: run_started_at %q, updated_at %q", errWorkflowPayload, runID, payload["run_started_at"], payload["updated_at"])
	}
	if !haveCreated {
		created = started
	}
	if !haveHeadCommit {
		headCommit = created
	}
	run := FetchedRun{
		RunID: runID, RunAttempt: &attempt, HeadSHA: payload["head_sha"], HeadCommitAt: headCommit,
		StartedAt: started, CreatedAt: created, UpdatedAt: updated, Conclusion: nonEmpty(payload["conclusion"]),
		URL: payload["url"], HeadBranch: nonEmpty(payload["head_branch"]), Event: nonEmpty(payload["event"]),
		Path: payload["path"], Status: status, Repository: payload["repo"],
	}
	if status == "in_progress" || status == "completed" {
		run.AttemptStartedAt = &started
	}
	if status == "completed" {
		run.CompletedAt = &updated
	} else {
		run.Conclusion = nil
	}
	if numbers := strings.Split(payload["pr_numbers"], ","); len(numbers) == 1 && numbers[0] != "" {
		if number, err := strconv.Atoi(numbers[0]); err == nil {
			run.PRNumber = &number
		}
	}
	return run, nil
}

var checkRunNewer = `
		where (delivery_runs.run_attempt is null and excluded.run_attempt is not null)
			or excluded.run_attempt > delivery_runs.run_attempt
			or (excluded.run_attempt is not distinct from delivery_runs.run_attempt and (
				` + checkRunRank("excluded") + ` > ` + checkRunRank("delivery_runs") + `
				or (` + checkRunRank("excluded") + ` = ` + checkRunRank("delivery_runs") + ` and (
					excluded.run_updated_at > coalesce(delivery_runs.run_updated_at, delivery_runs.completed_at, '-infinity')
					or (delivery_runs.run_status is null and excluded.run_updated_at >= delivery_runs.completed_at)))))`

func checkRunRank(row string) string {
	return `(case when ` + row + `.completed_at is not null then 3 when ` + row + `.run_status = 'in_progress' then 2
		when ` + row + `.run_status is not null then 1 else 0 end)`
}

func upsertCheckRun(ctx context.Context, db windowDB, run DeliveryRun, status string, updatedAt time.Time) (bool, error) {
	var updated *time.Time
	if !updatedAt.IsZero() {
		updated = &updatedAt
	}
	return upsertRun(ctx, db, run, &runOrder{status: nonEmpty(status), updatedAt: updated}, checkRunNewer)
}

func storeCheckRun(ctx context.Context, db windowDB, run DeliveryRun, status string, updatedAt time.Time) (runStored, error) {
	written, err := upsertCheckRun(ctx, db, run, status, updatedAt)
	return storedAfterWrite(ctx, db, run, written, err)
}
