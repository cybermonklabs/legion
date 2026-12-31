package cireconcile

import (
	"cmp"
	"strings"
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

// waitKey keys a read's wait: the row, its head, and the repository the read lists, lowercased: a
// scoped read's key, else the repository the row's own read lists (read_via for a whole read
// through it, else its ordinary CI record repository; ownReadRepo). A read of one repository keeps
// one wait whether the pass takes it up as the row's own read or as a scoped read, and a read of
// another repository waits apart, as main held one wait on each row it read a repository as.
// Example: a parent's pull request whose own read listed the fork while only the fork's CI was
// repaired, and failed, keeps the fork's wait; once the parent's own read lists the parent, that
// read is not held by the fork's wait, and a scoped read of the fork is. A row read through
// read_via was one row on main, with one wait: its own read, and a scoped read of read_via, keep
// the wait of the row's own repository (ownWaitRepo, scopedWaitRepo), so a read of the fork waits
// for the parent's retry and a failure counts on from the parent's.
type waitKey struct {
	repo   string
	number int
	sha    string
	read   string
}

func (h unreadHead) waitKey() waitKey {
	read := h.scopedKey
	switch {
	case read == "" && h.readVia != "":
		read = strings.ToLower(h.repo)
	case read == "":
		read = strings.ToLower(cmp.Or(h.via, h.ordinaryRecordRepo()))
	case h.readVia != "" && read == strings.ToLower(h.readVia):
		read = strings.ToLower(h.repo)
	}
	return waitKey{repo: h.repo, number: h.number, sha: h.sha, read: read}
}

// waitRepo is how the pass's queries name k's wait: the row's repo and the repository the read
// lists joined by '|', which no repository name holds (ownReadWaits, scopedReadWaits).
func (k waitKey) waitRepo() string {
	return k.repo + "|" + k.read
}

type headWait struct {
	failures         int
	unrecorded       int
	workflowFailures int
	readAt           time.Time
	retryAt          time.Time
	stamped          bool
	// own is whether the wait's last read was the row's own read, not a scoped read (scopedKey):
	// the read order joins a row by those alone.
	own bool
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

func (r *Reconciler) waitingHeads(now time.Time, marks bool) pendingHeads {
	var pending pendingHeads
	var order map[headKey]time.Time
	for key, wait := range r.headWaits {
		if wait.stamped && marks {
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
		if now.After(forgetAt) {
			delete(r.headWaits, key)
			continue
		}
		if now.Before(due) {
			pending.waitRepos = append(pending.waitRepos, key.waitRepo())
			pending.waitNumbers = append(pending.waitNumbers, int64(key.number))
			pending.waitSHAs = append(pending.waitSHAs, key.sha)
			continue
		}
		// The read order joins a row once, by the newest of its own read's waits.
		if !marks && wait.own {
			row := headKey{repo: key.repo, number: key.number, sha: key.sha}
			if readAt, held := order[row]; !held || wait.readAt.After(readAt) {
				remember(&order, row, wait.readAt)
			}
		}
	}
	for row, readAt := range order {
		pending.readRepos = append(pending.readRepos, row.repo)
		pending.readNumbers = append(pending.readNumbers, int64(row.number))
		pending.readSHAs = append(pending.readSHAs, row.sha)
		pending.readTimes = append(pending.readTimes, readAt)
	}
	return pending
}

func (r *Reconciler) headFailed(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaits[head.waitKey()]
	wait.failures++
	retry := verifyRetryAfter(wait.failures)
	wait.readAt, wait.retryAt, wait.own = now, now.Add(retry), head.scopedKey == ""
	remember(&r.headWaits, head.waitKey(), wait)
	return retry
}

func (r *Reconciler) headWorkflowFailed(head unreadHead, now time.Time) {
	wait := r.headWaits[head.waitKey()]
	wait.workflowFailures++
	wait.readAt = now
	wait.retryAt = now.Add(unrecordedRetryAfter(wait.workflowFailures))
	wait.stamped = false
	wait.own = head.scopedKey == ""
	remember(&r.headWaits, head.waitKey(), wait)
}

func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.waitKey())
}

func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.waitKey()]
	wait.failures = 0
	wait.workflowFailures = 0
	wait.unrecorded++
	wait.readAt = now
	wait.stamped = false
	wait.own = head.scopedKey == ""
	remember(&r.headWaits, head.waitKey(), wait)
	if !marks {
		return 0
	}
	return unrecordedRetryAfter(wait.unrecorded)
}

func (r *Reconciler) headStamped(head unreadHead, now time.Time) {
	remember(&r.headWaits, head.waitKey(), headWait{readAt: now, stamped: true, own: head.scopedKey == ""})
}
