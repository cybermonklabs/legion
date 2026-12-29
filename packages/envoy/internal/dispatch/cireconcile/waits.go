package cireconcile

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	UnrecordedRetry    = 10 * time.Minute
	UnrecordedRetryMax = 6 * time.Hour
	MarkWindow         = time.Hour
)

var unrecordedBackoff = retry.Backoff{Base: UnrecordedRetry, Cap: UnrecordedRetryMax}

type headKey struct {
	repo   string
	number int
	sha    string
}

func (h unreadHead) key() headKey {
	return headKey{repo: h.repo, number: h.number, sha: h.sha}
}

type headWait struct {
	failures         int
	unrecorded       int
	workflowFailures int
	readAt           time.Time
	retryAt          time.Time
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
	waitRepos   []string
	waitNumbers []int64
	waitSHAs    []string
	waitSeconds []float64
	readRepos   []string
	readNumbers []int64
	readSHAs    []string
	readTimes   []time.Time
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
			pending.waitRepos = append(pending.waitRepos, key.repo)
			pending.waitNumbers = append(pending.waitNumbers, int64(key.number))
			pending.waitSHAs = append(pending.waitSHAs, key.sha)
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
			pending.readTimes = append(pending.readTimes, wait.readAt)
		}
	}
	return pending
}

func (r *Reconciler) headFailed(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures++
	retry := verifyRetryAfter(wait.failures)
	wait.readAt, wait.retryAt = now, now.Add(retry)
	remember(&r.headWaits, head.key(), wait)
	return retry
}

func (r *Reconciler) headWorkflowFailed(head unreadHead, now time.Time) {
	wait := r.headWaits[head.key()]
	wait.workflowFailures++
	wait.readAt = now
	wait.retryAt = now.Add(unrecordedRetryAfter(wait.workflowFailures))
	remember(&r.headWaits, head.key(), wait)
}

func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.key())
}

func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.workflowFailures = 0
	wait.unrecorded++
	wait.readAt = now
	remember(&r.headWaits, head.key(), wait)
	if !marks {
		return 0
	}
	return unrecordedRetryAfter(wait.unrecorded)
}
