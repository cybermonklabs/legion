package cireconcile

import (
	"strconv"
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

// headWait is what the pass remembers of one head it left to read again, or stamped beside the
// older listener: how many reads in a row failed, how many in a row left no record that carries
// it, when the pass last read the head, or tried to (readAt), when it reads again a head whose
// read failed or a rate limit stopped (retryAt, zero for any other head), when the rate limit that
// stopped its last read ends (limitUntil, zero where none did), and whether its row is stamped at
// that read (stamped), which only the round beside the older listener reads again. No cut-off and
// no expiry of the head's record forgets a wait whose limit has not ended (held).
type headWait struct {
	failures   int
	unrecorded int
	readAt     time.Time
	retryAt    time.Time
	limitUntil time.Time
	stamped    bool
}

// held is whether a rate limit that stopped the head's last read still holds it at now.
func (w headWait) held(now time.Time) bool {
	return now.Before(w.limitUntil)
}

// dueAt is when the pass reads the head again, beside a listener that marks records or not
// (marks): a read that failed or a rate limit stopped at its retry, beside either; a head whose
// read left a record that carries nothing, beside a listener that marks records
// unrecordedRetryAfter its read, and beside the older listener at its read itself, so the next
// pass reads it again.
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

// unrecordedRetryAfter is how long the pass waits after the reads-th read in a row of a head that
// left no record that carries it: UnrecordedRetry, doubled at each read after the first, up to
// UnrecordedRetryMax (unrecordedBackoff).
func unrecordedRetryAfter(reads int) time.Duration {
	return unrecordedBackoff.Ceiling(reads)
}

// besideMarks reports whether the pass runs at now beside a listener that marks records rather
// than one that writes no mark: a listener's webhook wrote the mark of a record the bucket holds
// less than MarkWindow before now (markedAt), as this process's reads of the bucket's marks found
// it (readMarks). It is told by what the listener writes, with no setting.
func (r *Reconciler) besideMarks(now time.Time) bool {
	return !r.markedAt.IsZero() && now.Sub(r.markedAt) < MarkWindow
}

// serve records that this process serves the period at now (Pass, before anything can end it). A
// period goes to one process (Lease), so a pass that comes more than a period and a half after this
// process's pass before it (period) follows a period another process served, or a restart:
// servingSince, when this process began to serve each period with no gap, starts again there.
func (r *Reconciler) serve(now time.Time) {
	period := r.period()
	if r.servedAt.IsZero() || now.Sub(r.servedAt) > period+period/2 {
		r.servingSince = now
	}
	r.servedAt = now
}

// knowsTheLastHour reports whether this process knows at now which listener ran in the last
// MarkWindow, which decides, beside the older listener, whether the pass reads the stamped open
// heads too (headsToTakeUp): its last read of the marks that succeeded began less than MarkWindow
// ago, or it has served every period of the last MarkWindow, in which every read of the marks
// failed, an hour with no mark this process could read, which runs the older listener's round. A
// process none of whose reads has succeeded, and one back from a gap, whose reads fail, does not
// know, and reads no stamped head until a read succeeds or it has served a whole MarkWindow. It
// decides only which heads a pass reads, and no stamp, so a wrong answer costs reads and loses no
// record.
func (r *Reconciler) knowsTheLastHour(now time.Time) bool {
	read := !r.markCursor.At.IsZero() && now.Sub(r.markCursor.At) < MarkWindow
	return read || now.Sub(r.servingSince) >= MarkWindow
}

// pendingHeads is what the pass's read of the heads is told of the heads the pass remembers
// (unreadHeadsQuery, openHeadsQuery): the heads it waits on, which the read leaves out, and,
// beside the older listener alone, the heads it read before that are due again, each with when it
// read it, which the read takes after every head the pass has not read, the one read longest ago
// first.
type pendingHeads struct {
	waitRepos   []string
	waitNumbers []int64
	waitSHAs    []string
	readRepos   []string
	readNumbers []int64
	readSHAs    []string
	readTimes   []time.Time
}

// waitingHeads answers the heads the pass remembers at now, beside a listener that marks records
// or not (marks): those it waits on, and beside the older listener those due again with when it
// read each (pendingHeads). It forgets a head no pass has taken up for long enough: beside a
// listener that marks records verifyForget past the time it was due at, and beside the older
// listener UnrecordedRetryMax after its last read, but never one a rate limit still holds (held),
// whose hold can outlast either, a stamped head's among them: the pass waits on it until the limit
// ends. A head a limit holds that another reader met, the verify loop's (heldHeads; shared, a
// snapshot of those holds read at now), is waited on too, by its repository lower-cased, which the
// read of the heads compares without case, and counted once where the pass waits on it as well.
func (r *Reconciler) waitingHeads(now time.Time, marks bool, shared []heldKey) pendingHeads {
	var pending pendingHeads
	waited := map[heldKey]bool{}
	for key, wait := range r.headWaits {
		if wait.stamped && marks && !wait.held(now) {
			// Beside a listener that marks records no read takes up a stamped head, so the pass
			// neither waits on it nor orders it.
			if now.Sub(wait.readAt) > UnrecordedRetryMax {
				delete(r.headWaits, key)
			}
			continue
		}
		due := wait.dueAt(marks)
		if !wait.held(now) && ((marks && now.Sub(due) > verifyForget) || (!marks && now.Sub(wait.readAt) > UnrecordedRetryMax)) {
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

// headFailed remembers that a read of head failed at now for a reason a later read may mend, and
// answers how long the pass waits before it reads the head again.
func (r *Reconciler) headFailed(head unreadHead, now time.Time) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures++
	retry := verifyRetryAfter(wait.failures)
	wait.readAt, wait.retryAt = now, now.Add(retry)
	remember(&r.headWaits, head.key(), wait)
	return retry
}

// headHeld remembers that the rate limit at stopped a read of head, where it is a limit on the
// head's installation or one of its windows (holdUntil): the pass reads the head again when the
// limit ends, with no failure of the head's counted, and the verify loop reads it no sooner
// (heldHeads). A limit on the App's ends the pass, and the check before every read (limited) sees
// it, so it leaves the head's wait as it was.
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

// headDeferred remembers that the pass left head unread until until, when a start read's rollup of
// it a rate limit deferred is due (dueRollups), with no failure counted: the pass leaves it out of
// its read of the heads until then, and takes it up at the first pass at or after it, whose start
// read asks its rollup. It holds no other reader of the head: the limit that deferred the rollup
// held no read of the head itself.
func (r *Reconciler) headDeferred(head unreadHead, until time.Time) {
	wait := r.headWaits[head.key()]
	wait.failures = 0
	wait.readAt, wait.retryAt = r.clock(), until
	remember(&r.headWaits, head.key(), wait)
}

// headRetryNextPass forgets any wait for head after a refused verify-stop clear, so the next pass
// reads its carriage again without the unrecorded heads' wait.
func (r *Reconciler) headRetryNextPass(head unreadHead) {
	delete(r.headWaits, head.key())
}

// headUnrecorded remembers that a read of head at now left no record that carries it, which leaves
// it unread, and answers how long the pass waits before it reads the head again:
// unrecordedRetryAfter beside a listener that marks records, and nothing beside the older listener,
// where the next pass reads it (marks, the listener the pass runs beside as it began).
func (r *Reconciler) headUnrecorded(head unreadHead, now time.Time, marks bool) time.Duration {
	wait := r.headWaits[head.key()]
	wait.failures, wait.retryAt = 0, time.Time{}
	wait.unrecorded++
	wait.readAt = now
	wait.stamped = false
	remember(&r.headWaits, head.key(), wait)
	if !marks {
		return 0
	}
	return unrecordedRetryAfter(wait.unrecorded)
}

// headStamped remembers that the pass stamped head at now beside the older listener, whose round
// reads every open head stamped or not, so the round reads it again only after every head read
// before it, rather than as a head the pass has not read.
func (r *Reconciler) headStamped(head unreadHead, now time.Time) {
	remember(&r.headWaits, head.key(), headWait{readAt: now, stamped: true})
}
