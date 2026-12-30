package cireconcile

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	UnrecordedRetry    = 10 * time.Minute
	UnrecordedRetryMax = 6 * time.Hour
	MarkWindow         = time.Hour
)

var unrecordedBackoff = retry.Backoff{Base: UnrecordedRetry, Cap: UnrecordedRetryMax}

type headKey struct {
	repo    string
	number  int
	sha     string
	version pgtype.Int8
}

func (h unreadHead) key() headKey {
	return headKey{repo: h.repo, number: h.number, sha: h.sha, version: h.headVersion}
}

type headWait struct {
	failures         int
	unrecorded       int
	workflowFailures int
	readAt           time.Time
	retryAt          time.Time
	shared           bool
}

func (w headWait) dueAt(marks bool) time.Time {
	switch {
	case w.failures > 0 || w.workflowFailures > 0:
		return w.retryAt
	case marks:
		return w.readAt.Add(unrecordedRetryAfter(w.unrecorded))
	default:
		return w.readAt
	}
}

func unrecordedRetryAfter(reads int) time.Duration {
	return unrecordedBackoff.Ceiling(reads)
}

func (r *Reconciler) besideMarks(now time.Time) bool {
	return !r.markedAt.IsZero() && now.Sub(r.markedAt) < MarkWindow
}

type pendingHeads struct {
	waitRepos    []string
	waitNumbers  []int64
	waitSHAs     []string
	waitVersions []pgtype.Int8
	waitSeconds  []float64
	readRepos    []string
	readNumbers  []int64
	readSHAs     []string
	readVersions []pgtype.Int8
	readTimes    []time.Time
}

func (r *Reconciler) waitingHeads(now time.Time, marks bool) pendingHeads {
	var pending pendingHeads
	for key, wait := range r.headWaits {
		due := wait.dueAt(marks)
		forgetAt := due.Add(verifyForget)
		if !marks {
			floor := wait.readAt.Add(UnrecordedRetryMax)
			if wait.workflowFailures == 0 || floor.After(forgetAt) {
				forgetAt = floor
			}
		}
		if now.After(forgetAt) {
			delete(r.headWaits, key)
			continue
		}
		if now.Before(due) {
			if wait.shared {
				continue
			}
			pending.waitRepos = append(pending.waitRepos, key.repo)
			pending.waitNumbers = append(pending.waitNumbers, int64(key.number))
			pending.waitSHAs = append(pending.waitSHAs, key.sha)
			pending.waitVersions = append(pending.waitVersions, key.version)
			recheckAt := due
			if marks && wait.failures == 0 && wait.workflowFailures == 0 && r.markedAt.Add(MarkWindow).Before(due) {
				recheckAt = r.markedAt.Add(MarkWindow)
			}
			pending.waitSeconds = append(pending.waitSeconds, recheckAt.Sub(now).Seconds())
			continue
		}
		if !marks {
			pending.readRepos = append(pending.readRepos, key.repo)
			pending.readNumbers = append(pending.readNumbers, int64(key.number))
			pending.readSHAs = append(pending.readSHAs, key.sha)
			pending.readVersions = append(pending.readVersions, key.version)
			pending.readTimes = append(pending.readTimes, wait.readAt)
		}
	}
	return pending
}

func (r *Reconciler) headFailed(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaitForFailure(head)
	wait.failures++
	retry := verifyRetryAfter(wait.failures)
	wait.readAt, wait.retryAt = now, now.Add(retry)
	remember(&r.headWaits, head.key(), wait)
	return retry
}

func (r *Reconciler) headWorkflowFailed(head unreadHead, now time.Time) {
	wait := r.headWaitForFailure(head)
	wait.workflowFailures++
	wait.readAt = now
	wait.retryAt = now.Add(unrecordedRetryAfter(wait.workflowFailures))
	remember(&r.headWaits, head.key(), wait)
}

func (r *Reconciler) headWaitForFailure(head unreadHead) headWait {
	wait := r.headWaits[head.key()]
	if wait.shared {
		wait.failures, wait.workflowFailures = 0, 0
	}
	wait.shared = false
	wait.failures = max(head.readFailures, wait.failures)
	wait.workflowFailures = max(head.workflowFailures, wait.workflowFailures)
	return wait
}

func (r *Reconciler) holdHeadAfterFailure(ctx context.Context, head unreadHead, workflows bool) time.Duration {
	now := r.clock()
	if workflows {
		r.headWorkflowFailed(head, now)
	} else {
		r.headFailed(head, now)
	}
	wait := r.headWaits[head.key()]
	retry := wait.retryAt.Sub(now)
	wait.shared = r.writeHeadRetry(ctx, head, &retry, wait.failures, wait.workflowFailures)
	r.headWaits[head.key()] = wait
	return retry
}

func (r *Reconciler) clearHeadRetry(ctx context.Context, head unreadHead) {
	if head.readFailures != 0 || head.workflowFailures != 0 {
		r.writeHeadRetry(ctx, head, nil, 0, 0)
	}
}

func (r *Reconciler) retryClock() *time.Time {
	if r.retryNow == nil {
		return nil
	}
	now := r.retryNow()
	return &now
}

func (r *Reconciler) writeHeadRetry(ctx context.Context, head unreadHead, after *time.Duration, failures, workflowFailures int) bool {
	tag, err := duty.ExecFenced(ctx, r.Pool, `
		update pull_request_heads
		set ci_reconcile_retry_at = coalesce($5::timestamptz, clock_timestamp()) + $6::interval,
		    ci_reconcile_read_failures = $7, ci_reconcile_workflow_failures = $8
		where repo = $1 and number = $2 and head_sha = $3
		  and state = 'open' and ci_head_version is not distinct from $4::bigint
	`, head.repo, head.number, head.sha, head.headVersion, r.retryClock(), after, failures, workflowFailures)
	if err != nil && ctx.Err() == nil {
		r.Logger.Warn("ci reconcile did not record a head's retry deadline", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
	return err == nil && tag.RowsAffected() != 0
}

func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.key())
}

func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.workflowFailures = 0
	wait.shared = false
	wait.unrecorded++
	wait.readAt = now
	remember(&r.headWaits, head.key(), wait)
	if !marks {
		return 0
	}
	return unrecordedRetryAfter(wait.unrecorded)
}
