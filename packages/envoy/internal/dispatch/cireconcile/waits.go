package cireconcile

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

// What the pass remembers of a head it reads again on purpose, and when it reads it again beside
// each of the two listeners it may run beside.
//
// A pass leaves a head to read again for these reasons:
//
//   - its read failed for a reason a later read may mend (a 502, a token GitHub would not mint, a
//     record write that did not land). The head is read again after verifyRetryAfter, the verify
//     loop's own wait: 1 minute, doubled at each failure in a row up to 8 minutes.
//   - its read left no records that carry the head on by itself (cistore's CarriesHead, which
//     reads them under every case spelling of the repository's name within one RecordWait), and
//     its read did not show that later CI reaches the head without a read (takeUpHead,
//     stampAnswered). No record carries the head where no webhook has marked the record (cistore's
//     State.Webhook), it holds no check run and no suite that holds the head, or the head's
//     records, folded as the check states settler folds them, wait on an end and none of those
//     records is both webhook-marked and itself waiting on an end. A read written into an unmarked
//     record can leave that state. A read never marks a record. Beside a listener that marks
//     records, a whole read whose answer names the head's pull request in the repository read in
//     every run and suite, or holds nothing at all, stamps a head whose record then waits on no end
//     and holds no verify stop, and whose answer holds no pending status. So the heads whose record
//     no webhook marks that stay unread after every read are: a fork's head whose answer holds a
//     run or a suite that names no pull request, since those runs' webhooks name none, so the
//     listener makes them no record, never holds them or asks for a read of them; a head whose run
//     or suite lists only other pull requests, whose deliveries the listener records under those;
//     a head named only by another repository's pull request, as a parent's pull request a fork's
//     suites list; a head whose CI still runs, whose answer holds a pending status, or whose CI
//     posts commit statuses alone where the token holds Commit statuses, which no webhook carries;
//     a head whose status listing failed; and a head whose record a listener that does not mark
//     records wrote last, until a webhook of the head marks it. A
//     fork's head GitHub answered nothing for is stamped, so a run that starts on it later with no
//     push reaches its record at the stamp's deadline.
//   - a current named-pull read permitted a verify-stop clear, but the record no longer matched
//     the revision or stop read before the whole read, or the bucket's stream changed. If the
//     record still carries nothing, the pass forgets any wait for that head (headRetryNextPass).
//     The next pass reads its carriage again with no unrecorded retry wait.
//
// When the pass reads a failed or unrecorded head again depends on the listener it runs beside,
// which it tells by what that listener writes into the bucket (besideMarks, MarkWindow), with no setting:
//
//   - Beside a listener that marks records, which marks the record at every webhook write and asks
//     Dispatch to read a head it holds on a run whose end may be lost (cistore's read requests),
//     the pass reads such a head again after unrecordedRetryAfter: UnrecordedRetry, doubled at each
//     such read in a row up to UnrecordedRetryMax, for as long as it stays open at that commit and
//     its records carry nothing. Only a head whose records carry nothing waits so: one no webhook
//     marked, one whose marked record holds no check run and no suite that holds it, and one whose
//     records' fold waits on an end and no webhook-marked record itself waits on one.
//   - Beside a listener that writes no mark, which neither writes the mark nor keeps it, and asks
//     Dispatch for no read, a held head whose end webhook was lost reaches its record only through
//     the pass's own read, and only an overflowed record carries its head (carriesHead). The pass
//     that listed every open pull request read every open head at each pass, so the pass reads
//     every open head again in its round, stamped or not (openHeadsQuery): it takes first those it
//     has not read, the newest event first, and then those it read longest ago. A head whose read
//     failed waits the failed read's retry and then rejoins the round as read at its failed read,
//     so it is read again after every head read before it, as the listing pass reached such a head
//     only in its next round; a head it stamps is remembered as read when it stamped it
//     (headStamped). That round is bound by each pass's own bound and by RequestPace, about what
//     the listing pass spent: some 200 heads a pass, so some 2,700 open heads in about 70 minutes.
//     A process that does not know which listener ran in the last MarkWindow (knowsTheLastHour)
//     reads the unread heads by that rule and no stamped head.
//
// Beside a listener that marks records, a head is stamped once a read, or the pass's look before
// one, finds its records carrying it (carriesHead), by the record and fold rules above. Beside the
// older listener only an overflowed record is stamped so. Its records then carry it
// on: it settles, or the listener holds it and asks Dispatch to read it on the listener's own
// doubling wait (cistore's read requests) until the run ends or is approved. Beside a listener
// that marks records, a head whose read shows that later CI reaches it without a read is stamped
// too, its row holding when the pass reads it again (stampAnswered), so a restart does not read it
// again before then. A head the pass gives up, for a failure no later read mends, is stamped too,
// and marked given up (ci_gave_up_sha): no pass takes it up again
// at that commit, beside either listener, the older listener's round included. So the waits
// here stand only for a head whose records carry nothing and whose read stamped nothing, and a
// restart that forgets them reads each such head once more, since the next pass finds its records
// carrying nothing still, after the heads pushed since, which the newest-first order takes first.
//
// A head the pass waits on is left out of its read of the heads (unreadHeadsQuery,
// openHeadsQuery), so a head waiting holds no place of the UnreadPerPass a pass takes up. The
// memory is this process's own and is written nowhere, and a deployment of more than one process
// reads such a head at most once a wait for each process the lease hands the pass to. A head is
// forgotten when the pass stamps it beside a listener that marks records, and when no pass has
// taken it up for long enough, because it closed, moved to another commit, or another process
// stamped it: beside a listener that marks records verifyForget after the time it was due at, and
// beside the older listener UnrecordedRetryMax after its last read, longer than a round can take,
// so the round's order outlives a round of more than an hour.
const (
	// UnrecordedRetry is how long the pass waits, beside a listener that marks records, before it
	// reads again, the first time, a head whose read left no record that carries it
	// (unrecordedBackoff). It bounds how long such a head, one whose every delivery was lost among
	// them, stays unread after its first read, at the cost of one more read of each head that waits.
	UnrecordedRetry = 10 * time.Minute
	// UnrecordedRetryMax is the longest the pass waits, beside a listener that marks records,
	// between two reads of such a head. Each head that waits, every open fork head among them,
	// costs a read at 10, 30, 70, 150, 310 and 630 minutes after its first one, and then one each 6
	// hours, about 3 requests each, while its pull request is open at that commit. Beside the
	// older listener it is how long the pass remembers a head no pass has read since.
	UnrecordedRetryMax = 6 * time.Hour
	// MarkWindow is how long after the newest time a listener's webhook wrote the mark of a record
	// the bucket holds (markedAt, cistore's State.WebhookAt) the pass still runs beside a listener
	// that marks records (besideMarks). A listener that marks records writes the mark at every
	// webhook write, many in any hour of work; a listener that writes no mark drops it at its
	// writes, and no read or write of Dispatch's makes a mark newer. So a pass runs beside the older
	// listener after an hour in which no webhook wrote a mark, at the older listener's round of
	// every open head where the process knows which listener ran in the last hour
	// (knowsTheLastHour), and from an hour after the last mark a rolled-back listener wrote, however
	// long its marks stay in the bucket. A restart is no such hour: a new process reads the marks
	// of the records written in the last MarkWindow before its first pass (readMarks). An hour is
	// the bound the server keeps a held head on the marking listener's wait after such a rollback.
	MarkWindow = time.Hour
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
	failures   int
	unrecorded int
	readAt     time.Time
	retryAt    time.Time
	stamped    bool
}

func (w headWait) dueAt(marks bool) time.Time {
	switch {
	case w.failures > 0:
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
	read := !r.markCursor.At.IsZero() && now.Sub(r.markCursor.At) < MarkWindow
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
	for key, wait := range r.headWaits {
		if wait.stamped && marks {
			if now.Sub(wait.readAt) > UnrecordedRetryMax {
				delete(r.headWaits, key)
			}
			continue
		}
		due := wait.dueAt(marks)
		if (marks && now.Sub(due) > verifyForget) || (!marks && now.Sub(wait.readAt) > UnrecordedRetryMax) {
			delete(r.headWaits, key)
			continue
		}
		if now.Before(due) {
			pending.waitRepos = append(pending.waitRepos, key.repo)
			pending.waitNumbers = append(pending.waitNumbers, int64(key.number))
			pending.waitSHAs = append(pending.waitSHAs, key.sha)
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

func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.key())
}

func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures = 0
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
