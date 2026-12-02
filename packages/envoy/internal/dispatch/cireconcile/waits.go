package cireconcile

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

// What the pass remembers of a head it left unread on purpose, to read again after a wait.
//
// A pass leaves a head unread, and remembers it here, for two reasons:
//
//   - its read failed for a reason a later read may mend (a 502, a token GitHub would not mint, a
//     record write that did not land). The head is read again after verifyRetryAfter, the verify
//     loop's own wait: 1 minute, doubled at each failure in a row up to 8 minutes.
//   - its read left no record that carries the head on by itself (cistore's CarriesHead): no
//     webhook has marked the record (cistore's State.Webhook), or it holds no check run and no
//     suite that holds the head. A read never marks a record, so a head whose record no webhook
//     writes waits here after every read: a fork's head, whose check runs' webhooks name no pull
//     request, so the listener makes it no record, never holds it, and never asks for a read of
//     it; a head whose every delivery was lost; and a head whose record was written before the
//     mark, until a webhook of the head marks it. Such a head is read again after
//     unrecordedRetryAfter: UnrecordedRetry, doubled at each such read in a row up to
//     UnrecordedRetryMax, for as long as it stays open at that commit and its record carries
//     nothing.
//
// A head is stamped once a read, or the pass's look before one, finds its record carrying it: a
// webhook marked it, and it holds a check run, finished or not, or GitHub Actions' suite waiting
// for a person to approve its run. Its record then carries it on: it settles, or the listener
// holds it and asks Dispatch to read it on the listener's own doubling wait (cistore's read
// requests) until the run ends or is approved. So the waits here stand only for a head whose record
// carries nothing, and a restart that forgets them reads each such head once more at once, since
// the next pass finds its record carrying nothing still.
//
// A head the pass waits on is left out of its read of the unread heads (unreadHeadsQuery), so a
// head waiting holds no place of the UnreadPerPass a pass takes up. The memory is this process's
// own and is written nowhere, and a deployment of more than one process reads such a head at most
// once a wait for each process the lease hands the pass to. A head is forgotten when the pass
// stamps it, and verifyForget after a wait it was due at, when no pass has taken it up since: it
// closed, moved to another commit, or another process stamped it.
const (
	// UnrecordedRetry is how long the pass waits before it reads again, the first time, a head
	// whose read left no record that carries it (unrecordedBackoff). It bounds how long such a
	// head, one whose every delivery was lost among them, stays unread after its first read, at
	// the cost of one more read of each head that waits.
	UnrecordedRetry = 10 * time.Minute
	// UnrecordedRetryMax is the longest the pass waits between two reads of such a head. Each
	// head that waits, every open fork head among them, costs a read at 10, 30, 70, 150, 310 and
	// 630 minutes after its first one, and then one each 6 hours, about 3 requests each, while its
	// pull request is open at that commit. The change that moved this doubling onto retry.Backoff
	// keeps both values.
	UnrecordedRetryMax = 6 * time.Hour
)

// unrecordedBackoff is the schedule of the pass's reads again of a head whose reads left no
// record that carries it, read by the reads in a row (Ceiling): UnrecordedRetry doubling up to
// UnrecordedRetryMax.
var unrecordedBackoff = retry.Backoff{Base: UnrecordedRetry, Cap: UnrecordedRetryMax}

// headKey is one head as the pass remembers it: the row's repository and number, and the commit.
// A new commit of the pull request is another head, which waits on nothing.
type headKey struct {
	repo   string
	number int
	sha    string
}

func (h unreadHead) key() headKey {
	return headKey{repo: h.repo, number: h.number, sha: h.sha}
}

// headWait is what the pass remembers of one head it left unread to read again: how many reads in
// a row failed, how many in a row left no record that carries it, and when it reads the head again.
type headWait struct {
	failures   int
	unrecorded int
	retryAt    time.Time
}

// unrecordedRetryAfter is how long the pass waits after the reads-th read in a row of a head that
// left no record that carries it: UnrecordedRetry, doubled at each read after the first, up to
// UnrecordedRetryMax (unrecordedBackoff).
func unrecordedRetryAfter(reads int) time.Duration {
	return unrecordedBackoff.Ceiling(reads)
}

// waitingHeads answers the heads the pass waits on at now, as the three arrays unreadHeadsQuery
// leaves out, and forgets each head verifyForget past the wait it was due at.
func (r *Reconciler) waitingHeads(now time.Time) (repos []string, numbers []int64, shas []string) {
	for key, wait := range r.headWaits {
		if now.Sub(wait.retryAt) > verifyForget {
			delete(r.headWaits, key)
			continue
		}
		if now.Before(wait.retryAt) {
			repos = append(repos, key.repo)
			numbers = append(numbers, int64(key.number))
			shas = append(shas, key.sha)
		}
	}
	return repos, numbers, shas
}

// headFailed remembers that a read of head failed at now for a reason a later read may mend, and
// answers how long the pass waits before it reads the head again.
func (r *Reconciler) headFailed(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures++
	retry := verifyRetryAfter(wait.failures)
	wait.retryAt = now.Add(retry)
	remember(&r.headWaits, head.key(), wait)
	return retry
}

// headUnrecorded remembers that a read of head at now left no record that carries it, and answers
// how long the pass waits before it reads the head again.
func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.unrecorded++
	retry := unrecordedRetryAfter(wait.unrecorded)
	wait.retryAt = now.Add(retry)
	remember(&r.headWaits, head.key(), wait)
	return retry
}
