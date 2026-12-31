package cireconcile

import (
	"strconv"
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
	limitUntil       time.Time
	stamped          bool
}

func (w headWait) held(now time.Time) bool {
	return now.Before(w.limitUntil)
}

func (w headWait) dueAt(marks bool) time.Time {
	switch {
	case !w.retryAt.IsZero():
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

func (r *Reconciler) serve(now time.Time) {
	period := r.period()
	if r.servedAt.IsZero() || now.Sub(r.servedAt) > period+period/2 {
		r.servingSince = now
	}
	r.servedAt = now
}

func (r *Reconciler) knowsTheLastHour(now time.Time) bool {
	read := now.Sub(r.markCursor.At) < MarkWindow && now.Sub(r.marksUnreadAt) >= MarkWindow
	return read || now.Sub(r.servingSince) >= MarkWindow
}

type pendingHeads struct {
	waitRepos   []string
	waitNumbers []int64
	waitSHAs    []string
	readRepos   []string
	readNumbers []int64
	readSHAs    []string
	readTimes   []time.Time
}

func (r *Reconciler) waitingHeads(now time.Time, marks bool, shared []heldKey) pendingHeads {
	var pending pendingHeads
	waited := map[heldKey]bool{}
	for key, wait := range r.headWaits {
		if wait.stamped && marks && !wait.held(now) {
			if now.Sub(wait.readAt) > UnrecordedRetryMax {
				delete(r.headWaits, key)
			}
			continue
		}
		due := wait.dueAt(marks)
		forgetAt := due.Add(verifyForget)
		if !marks {
			floor := wait.readAt.Add(UnrecordedRetryMax)
			if wait.workflowFailures == 0 || floor.After(forgetAt) {
				forgetAt = floor
			}
		}
		if !wait.held(now) && now.After(forgetAt) {
			delete(r.headWaits, key)
			continue
		}
		if now.Before(due) {
			pending.waitRepos = append(pending.waitRepos, key.repo)
			pending.waitNumbers = append(pending.waitNumbers, int64(key.number))
			pending.waitSHAs = append(pending.waitSHAs, key.sha)
			waited[heldKeyOf(key.repo, strconv.Itoa(key.number), key.sha)] = true
			continue
		}
		if !marks {
			pending.readRepos = append(pending.readRepos, key.repo)
			pending.readNumbers = append(pending.readNumbers, int64(key.number))
			pending.readSHAs = append(pending.readSHAs, key.sha)
			pending.readTimes = append(pending.readTimes, wait.readAt)
		}
	}
	for _, key := range shared {
		number, err := strconv.ParseInt(key.number, 10, 64)
		if err != nil || waited[key] {
			continue
		}
		pending.waitRepos = append(pending.waitRepos, key.repo)
		pending.waitNumbers = append(pending.waitNumbers, number)
		pending.waitSHAs = append(pending.waitSHAs, key.sha)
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
	wait.stamped = false
	remember(&r.headWaits, head.key(), wait)
}

func (r *Reconciler) headHeld(head unreadHead, at *stop) {
	until := holdUntil(at)
	if until.IsZero() {
		return
	}
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.readAt, wait.retryAt, wait.limitUntil = r.clock(), until, until
	remember(&r.headWaits, head.key(), wait)
	r.noteHeld(head.heldKey(), at)
}

func (r *Reconciler) headDeferred(head unreadHead, until time.Time) {
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.readAt, wait.retryAt = r.clock(), until
	remember(&r.headWaits, head.key(), wait)
}

func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.key())
}

func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures, wait.workflowFailures, wait.retryAt = 0, 0, time.Time{}
	wait.unrecorded++
	wait.readAt = now
	wait.stamped = false
	remember(&r.headWaits, head.key(), wait)
	if !marks {
		return 0
	}
	return unrecordedRetryAfter(wait.unrecorded)
}

func (r *Reconciler) headStamped(head unreadHead, now time.Time) {
	remember(&r.headWaits, head.key(), headWait{readAt: now, stamped: true})
}
