package delivery

// reads_owed.go holds the reads of GitHub the delivery timeline is owed (delivery_reads_owed,
// migration 20261215051201): the GitHub intake owes one where it would otherwise acknowledge a
// merged pull request's or a deploy repository's run's envelope whose read it could not finish
// (Intake.readOwing), and, with the CI intake on, one for each envelope of a deploy or PR-checks run
// (Intake.oweLaneRun); the CI intake owes one where a completed run's delivery asks for a listing of
// its jobs it could not finish (readOwing), where a job comes before its attempt's run delivery
// (ciIntake.holdJob), where it stores the start of a run GitHub's lane relays nothing of
// (oweRunEnd), or where a write failed at every delivery the cap allows (ciIntake.oweSpent); and the
// delivery reconcile's repair reads each row that is due (Reconcile.repairOwedReads), unless the
// stored run already meets it (storedRunMeets). The repair and the GitHub intake make the read
// through the same two functions, Attributor.readMerge and readDeliveryRun.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwedReadSubject is what an owed read reads: a merged pull request or a workflow run.
type OwedReadSubject string

const (
	OwedReadMerge OwedReadSubject = "merge"
	OwedReadRun   OwedReadSubject = "run"
)

// OwedReadSubjects are the subjects delivery_reads_owed holds.
var OwedReadSubjects = []OwedReadSubject{OwedReadMerge, OwedReadRun}

// OwedReadReason is what the last read of an owed row found, which the row keeps until a read
// finishes.
type OwedReadReason string

const (
	// OwedReadFailure: GitHub did not answer (a 5xx, a timeout, a rate limit), or a write of what
	// it answered failed.
	OwedReadFailure OwedReadReason = "failure"
	// OwedReadRefusal: GitHub answered that it cannot give the pull request or the run (a 404 or
	// 410, a 403 that is no rate limit, a repository the App cannot read). A moment after the
	// event that named it, that can be GitHub not yet caught up, so it is read again too.
	OwedReadRefusal OwedReadReason = "refusal"
	// OwedReadUnmerged: GitHub does not report merged a pull request its event reported merged.
	OwedReadUnmerged OwedReadReason = "unmerged"
	// OwedReadUnlabeled: a pull request of the deploy repository carries neither task label, so
	// whether it belongs to the population waits for its classifier (IsTaskPR).
	OwedReadUnlabeled OwedReadReason = "unlabeled"
	// OwedReadBehind: GitHub's answer for a run is behind what an envelope reported of it
	// (runObligation.metBy): an earlier attempt than the envelope named, or the run still running
	// after an envelope reported its attempt completed.
	OwedReadBehind OwedReadReason = "behind"
	// OwedReadLane: no read was made. The read is owed so that the repair reads GitHub only where the
	// CI lane has not stored what was reported (storedRunMeets): with the CI intake on, the GitHub
	// intake owes the read of a deploy or PR-checks run for each envelope of it, due ciLaneReadGrace
	// later (Intake.oweLaneRun); the CI intake owes the read of a run at the attempt of a job that came
	// before that attempt's run delivery, due ciLaneReadGrace later (ciIntake.holdJob), and the read
	// of the end of a run it stores running whose end GitHub's lane relays nothing of, due
	// ciRunEndGrace later (oweRunEnd).
	OwedReadLane OwedReadReason = "lane"
)

// OwedReadReasons are the reasons delivery_reads_owed holds.
var OwedReadReasons = []OwedReadReason{OwedReadFailure, OwedReadRefusal, OwedReadUnmerged, OwedReadUnlabeled, OwedReadBehind, OwedReadLane}

// owedReadBackoffLimit is the longest the repair waits to read an owed row again
// (owedReadBackoff).
const owedReadBackoffLimit = 6 * time.Hour

// owedReadBackoff is how long after a repair read that left a row owed the repair reads it next,
// where that read was the row's reads-th: ReconcileInterval doubled for each, from 10 minutes, to
// at most owedReadBackoffLimit. An owe of a read that did not finish is due at once, since most of
// what leaves a read owed (a 5xx, a label the classifier adds a minute after the merge) lasts
// minutes; a cause that lasts costs a few reads in its first hours and at most four a day after
// that.
func owedReadBackoff(reads int64) time.Duration {
	// Saturate before converting or adding one. Even a one-nanosecond
	// initial delay would reach the cap within 63 doublings.
	return (retry.Backoff{Base: ReconcileInterval, Cap: owedReadBackoffLimit}).Ceiling(int(min(reads, 63)) + 1)
}

// owedReadKey names one owed read: the repository as the envelope names it, which
// delivery_pull_requests and delivery_runs key their rows by, the subject, and the pull request's
// number or the run's id.
type owedReadKey struct {
	repo    string
	subject OwedReadSubject
	number  int64
}

// runObligation is what a read of a run must find for the facts its envelopes reported: the attempt
// they named, nil where none named one, and whether they reported that attempt completed. A merge
// owes no run, and its obligation is the zero value.
type runObligation struct {
	attempt   *int64
	completed bool
}

// with is the obligation of o and other together: the later attempt's where they name two, since
// a run's row holds its latest attempt alone, and where they name the same attempt, or either
// names none, that attempt with the completion either reported. writeOwedRead's statement merges an
// owe into a row already owed the same way.
func (o runObligation) with(other runObligation) runObligation {
	switch {
	case o.attempt != nil && other.attempt != nil && *other.attempt > *o.attempt:
		return other
	case o.attempt != nil && other.attempt != nil && *other.attempt < *o.attempt:
		return o
	case o.attempt == nil:
		return runObligation{attempt: other.attempt, completed: o.completed || other.completed}
	default:
		return runObligation{attempt: o.attempt, completed: o.completed || other.completed}
	}
}

// ahead reports whether o names a later attempt than attempt, GitHub's answer, does: an answer
// that names no attempt, or an obligation that names none, is behind in no attempt.
func (o runObligation) ahead(attempt *int) bool {
	return o.attempt != nil && attempt != nil && int64(*attempt) < *o.attempt
}

// metBy reports whether GitHub's answer for the run, the attempt it names (nil for none) and
// whether it reports the run completed, meets o. An earlier attempt than o names never does (ahead).
// A later one does whatever its state: the run's row holds its latest attempt alone, and GitHub's
// read of a run answers that attempt, so no read can bring the earlier one's completion. The
// attempt o names, or any attempt where either names none, meets o once completed, and at once
// where o reports no completion.
func (o runObligation) metBy(attempt *int, completed bool) bool {
	switch {
	case o.ahead(attempt):
		return false
	case o.attempt != nil && attempt != nil && int64(*attempt) > *o.attempt:
		return true
	default:
		return completed || !o.completed
	}
}

// owedRead is one owe of a read: its key; for a run, the workflow kind the settings named it a run
// of and what its reads must find (need); what the read found; and the GitHub delivery that owed
// it, "" where its envelope named none.
type owedRead struct {
	owedReadKey
	runKind    DeliveryRunKind
	need       runObligation
	reason     OwedReadReason
	deliveryID string
}

// owedReadState is what a reader takes of an owed row before it reads GitHub, and what settling
// the read compares (settleOwedRead): its revision, and the obligation its read must meet.
type owedReadState struct {
	revision int64
	need     runObligation
}

// owedReadRow is a row of delivery_reads_owed as the repair reads it.
type owedReadRow struct {
	owedRead
	reads              int64
	owedAt, lastOwedAt time.Time
	revision           int64
}

// state is the row's owedReadState.
func (row owedReadRow) state() owedReadState {
	return owedReadState{revision: row.revision, need: row.need}
}

// owedReadColumns is the select list scanOwedRead reads, in its order.
const owedReadColumns = `repo, subject, number, coalesce(run_kind, ''), run_attempt, completed, reason, delivery_id,
	reads, owed_at, last_owed_at, revision`

func scanOwedRead(row pgx.CollectableRow) (owedReadRow, error) {
	var owed owedReadRow
	var subject, runKind, reason string
	err := row.Scan(&owed.repo, &subject, &owed.number, &runKind, &owed.need.attempt, &owed.need.completed, &reason,
		&owed.deliveryID, &owed.reads, &owed.owedAt, &owed.lastOwedAt, &owed.revision)
	owed.subject, owed.runKind, owed.reason = OwedReadSubject(subject), DeliveryRunKind(runKind), OwedReadReason(reason)
	return owed, err
}

// writeOwedRead owes the read owe names, at at, due at due. An owe of a row already owed keeps the
// earlier of the row's due time and due, so an owe due later (Intake.oweLaneRun) never delays a
// read already due; it takes owe's reason, run kind and delivery, merges owe's obligation into the
// row's as runObligation.with does, and gives the row a new revision, so a reader that took the
// row's state before this owe deletes nothing and moves nothing (settleOwedRead). It keeps the
// row's owed_at and reads.
func writeOwedRead(ctx context.Context, pool *store.Pool, owe owedRead, at, due time.Time) error {
	return writeOwe(ctx, pool, owe, at, due, false)
}

// oweRunEnd owes on q, as writeOwedRead does, the read of the end of the attempt owe names, of a
// run the same transaction stored running at that attempt, whose end GitHub's lane relays nothing
// of (upsertRun). A row that already owes that end, or any of a later attempt, is left as it
// stands, revision and all, so a read that took it settles it as it would have. A row owed no
// more than the run's start, at that attempt or an earlier one, is met by the stored run: it takes
// due outright and counts its reads and its age from this owe, since the read it owes is a new
// fact's, and an earlier due would read the run while it runs.
func oweRunEnd(ctx context.Context, q dbWriter, owe owedRead, at, due time.Time) error {
	return writeOwe(ctx, q, owe, at, due, true)
}

// writeOwe is writeOwedRead, and oweRunEnd where startMet is set.
func writeOwe(ctx context.Context, q dbWriter, owe owedRead, at, due time.Time, startMet bool) error {
	var runKind *string
	if owe.subject == OwedReadRun {
		kind := string(owe.runKind)
		runKind = &kind
	}
	// A comparison with a null attempt is null, so the case falls to its else: either names none.
	const owedStartAlone = `$11 and (o.run_attempt < excluded.run_attempt or (o.run_attempt = excluded.run_attempt and not o.completed))`
	_, err := q.Exec(ctx, `
		insert into delivery_reads_owed as o (repo, subject, number, run_kind, run_attempt, completed, reason, delivery_id,
			owed_at, last_owed_at, next_read_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $10)
		on conflict (repo, subject, number) do update set
			run_kind = excluded.run_kind,
			completed = case
				when o.run_attempt > excluded.run_attempt then o.completed
				when o.run_attempt < excluded.run_attempt then excluded.completed
				else o.completed or excluded.completed end,
			run_attempt = greatest(o.run_attempt, excluded.run_attempt),
			reason = excluded.reason, delivery_id = excluded.delivery_id, last_owed_at = excluded.last_owed_at,
			next_read_at = case when `+owedStartAlone+` then excluded.next_read_at else least(o.next_read_at, excluded.next_read_at) end,
			reads = case when `+owedStartAlone+` then 0 else o.reads end,
			owed_at = case when `+owedStartAlone+` then excluded.owed_at else o.owed_at end,
			revision = excluded.revision
		where not $11 or not coalesce(o.run_attempt > excluded.run_attempt or (o.run_attempt = excluded.run_attempt and o.completed), false)`,
		owe.repo, string(owe.subject), owe.number, runKind, owe.need.attempt, owe.need.completed, string(owe.reason), owe.deliveryID, at, due, startMet)
	return err
}

// owedStateOf is the state of key's owed row, and whether a read of key is owed.
func owedStateOf(ctx context.Context, q store.Queryer, key owedReadKey) (owedReadState, bool, error) {
	var state owedReadState
	err := q.QueryRow(ctx, `select revision, run_attempt, completed from delivery_reads_owed where repo = $1 and subject = $2 and number = $3`,
		key.repo, string(key.subject), key.number).Scan(&state.revision, &state.need.attempt, &state.need.completed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return owedReadState{}, false, nil
	case err != nil:
		return owedReadState{}, false, err
	}
	return state, true, nil
}

// storedRunMeets reports whether the run delivery_runs holds already meets what row owes, so the
// repair settles the owe with no read of GitHub: the stored run holds an attempt that meets the
// obligation (runObligation.metBy), and, where that attempt has ended, a final listing of its jobs
// stands under production's rule (runJobsProved), whatever attempt and completion the row owes: a
// completed run's row is written before its listing, and a listing that did not finish is owed
// under the same row, whose obligation an owe of the run's start, made before or after, leaves
// short of the end. A run that ran some jobs again never proves its listing (finalListingAttempt),
// so every owe of such an ended run is read. An obligation that names no attempt is met by no
// stored row, since an earlier attempt's ended row would meet it while the envelope may have
// reported a later one; nor is a merge. Before it reports a row met, it writes the jobs the CI
// intake holds for the stored attempt (applyHeldJobs), since the write of the run that stored that
// attempt may have stopped short of them, and no read follows to write them; where that fails the
// row is not met.
func storedRunMeets(ctx context.Context, pool *store.Pool, production Production, row owedReadRow) (bool, error) {
	if row.subject != OwedReadRun || row.need.attempt == nil {
		return false, nil
	}
	stored, found, err := storedRun(ctx, pool, row.repo, row.number)
	if err != nil || !found || stored.RunAttempt == nil || !row.need.metBy(stored.RunAttempt, stored.CompletedAt != nil) {
		return false, err
	}
	if stored.CompletedAt != nil {
		proved, err := runJobsProved(ctx, pool, row.repo, FetchedRun{RunID: row.number, RunAttempt: stored.RunAttempt, CompletedAt: stored.CompletedAt}, production)
		if err != nil || !proved {
			return false, err
		}
	}
	if err := applyHeldJobs(ctx, pool, row.repo, row.number); err != nil {
		return false, err
	}
	return true, nil
}

// settleOwedRead settles the read of key that a reader made after it took state, the row's state
// then: where again is "" it deletes the row, and otherwise it keeps the row for a read
// owedReadBackoff after now, reads, the row's count when the reader took it, plus one, with again
// as its reason. Either applies only while the row still holds state's revision and obligation: an
// owe made during the read gave the row another revision, and maybe another obligation
// (writeOwedRead), so a read made for the obligation before it neither ends nor moves it, and its
// row stands as that owe wrote it. It answers whether the row held state.
func settleOwedRead(ctx context.Context, pool *store.Pool, key owedReadKey, state owedReadState, again OwedReadReason, reads int64, now time.Time) (bool, error) {
	var (
		tag pgconn.CommandTag
		err error
	)
	const held = `repo = $1 and subject = $2 and number = $3 and revision = $4 and run_attempt is not distinct from $5 and completed = $6`
	if again == "" {
		tag, err = pool.Exec(ctx, `delete from delivery_reads_owed where `+held,
			key.repo, string(key.subject), key.number, state.revision, state.need.attempt, state.need.completed)
	} else {
		tag, err = pool.Exec(ctx, `update delivery_reads_owed set reads = $7, reason = $8, next_read_at = $9 where `+held,
			key.repo, string(key.subject), key.number, state.revision, state.need.attempt, state.need.completed,
			reads+1, string(again), now.Add(owedReadBackoff(reads+1)))
	}
	return tag.RowsAffected() == 1, err
}

// dueOwedReads is at most limit rows whose read is due at now, the longest due first.
func dueOwedReads(ctx context.Context, q store.Queryer, now time.Time, limit int) ([]owedReadRow, error) {
	rows, err := q.Query(ctx, `select `+owedReadColumns+` from delivery_reads_owed
		where next_read_at <= $1
		order by next_read_at, repo, subject, number
		limit $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanOwedRead)
}

// dropOwedReadsBefore deletes every row first owed before floor, and answers what it deleted.
func dropOwedReadsBefore(ctx context.Context, q store.Queryer, floor time.Time) ([]owedReadRow, error) {
	rows, err := q.Query(ctx, `delete from delivery_reads_owed where owed_at < $1 returning `+owedReadColumns, floor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanOwedRead)
}

// countOwedReads is how many rows delivery_reads_owed holds, or "unknown" where Postgres did not
// answer, so a count that failed never reads as none owed.
func countOwedReads(ctx context.Context, q store.Queryer) any {
	var owed int64
	if err := q.QueryRow(ctx, `select count(*) from delivery_reads_owed`).Scan(&owed); err != nil {
		return "unknown"
	}
	return owed
}

// owedReasonOf is the reason a read of GitHub that failed with err leaves its row owed for: a
// refusal where GitHub answered that it cannot give the pull request or the run, and a failure
// otherwise.
func owedReasonOf(err error) OwedReadReason {
	if errors.Is(err, ErrPullRequestNotFound) || errors.Is(err, ErrRunNotFound) || errors.Is(err, ErrRunRefused) || RepositoryUnreadable(err) {
		return OwedReadRefusal
	}
	return OwedReadFailure
}

// runAttemptOf is the attempt a workflow envelope's run_attempt names, nil where it names no
// positive number: an older listener's envelope carries none.
func runAttemptOf(payload map[string]string) *int64 {
	attempt, err := strconv.ParseInt(payload["run_attempt"], 10, 64)
	if err != nil || attempt <= 0 {
		return nil
	}
	return &attempt
}

// readMerge reads merged pull request number of repoFull (owner/repo) from GitHub and stores what
// the timeline keeps of it by settings, the same decision the merged-PR search makes: the complete
// row of a pull request in the population (completePullRequest, with messages, its commit
// messages where the caller has paged them, else nil), and none of one outside it, whose stored row
// it deletes. It answers whether it stored the complete row and, where the read did not finish,
// the reason it stays owed (OwedReadReason), with the read's error: a read GitHub failed or refused,
// a pull request GitHub does not report merged, one of the deploy repository with neither task
// label, and a write that failed. A rate limit is among the failures, and its
// *githubapp.RateLimitError answers errors.As through the error.
func (a *Attributor) readMerge(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, owner, repo, repoFull string, number int, messages []string) (bool, OwedReadReason, error) {
	fetched, err := FetchPullRequest(ctx, waits, github, owner, repo, number)
	if err != nil {
		return false, owedReasonOf(err), fmt.Errorf("complete merged PR %s#%d: %w", repoFull, number, err)
	}
	if fetched.MergedAt == nil {
		return false, OwedReadUnmerged, fmt.Errorf("merged PR %s#%d, but GitHub reports it unmerged", repoFull, number)
	}
	raw := RawPullRequest{Repo: repoFull, Number: number, Title: fetched.Title, Author: fetched.Author, Labels: fetched.Labels, MergedAt: *fetched.MergedAt}
	isPopulation, err := IsPopulationPR(raw, settings, liveIntakeWindow())
	if err != nil {
		// IsTaskPR's "neither label" error: a deploy-repo PR GitHub's own classifier workflow has
		// not labelled yet. Surfaced, not guessed: the read stays owed until the label decides.
		return false, OwedReadUnlabeled, fmt.Errorf("classify %s#%d: %w", repoFull, number, err)
	}
	if !isPopulation {
		if err := DeletePullRequest(ctx, pool, repoFull, number); err != nil {
			return false, OwedReadFailure, fmt.Errorf("delete %s#%d, which is outside the population: %w", repoFull, number, err)
		}
		return false, "", nil
	}
	if err := a.completePullRequest(ctx, waits, pool, github, owner, repo, repoFull, number, fetched, messages); err != nil {
		return false, owedReasonOf(err), err
	}
	return true, "", nil
}

// readDeliveryRun reads run runID of repoFull (owner/repo) from GitHub and stores it as a run of
// kind, and, once GitHub reports it concluded, its jobs under production's rule (readEndedRunJobs),
// unless a final listing of the attempt GitHub reports still stands under that rule
// (runJobsProved), as it does for a redelivery or a repair of a read that listed them already.
// Every stored field comes from GitHub's answer, never from an envelope, which any Envoy /v1
// bearer can publish. need is what the envelopes reported of the run, the attempt they named and
// whether they reported it completed.
// An answer behind it (runObligation.metBy) leaves the read owed (OwedReadBehind), since that fact
// is what those envelopes brought: an earlier attempt than need names is stored not at all, since it
// would move the run's row back an attempt, and the attempt need names, still running, is stored as
// GitHub reports it for no delivery (withoutDeliveryID), so a later read of the same delivery, a
// redelivery or a replay, still stores the completion GitHub reports by then. A run whose end
// GitHub's lane relays nothing of has that end owed by the write that stores it running (upsertRun),
// and the write fails with its owe. It answers whether it stored the run, and, where the read did
// not finish, the reason it stays owed, with the read's error, as readMerge does.
func readDeliveryRun(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, kind DeliveryRunKind, production Production, runID int64, need runObligation) (bool, OwedReadReason, error) {
	fetched, err := FetchWorkflowRun(ctx, waits, github, owner, repo, runID)
	if err != nil {
		return false, owedReasonOf(err), fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}
	if !need.metBy(fetched.RunAttempt, fetched.CompletedAt != nil) {
		behind := fmt.Errorf("run %d of %s: GitHub reports attempt %s %q, behind the envelopes' attempt %s, completed %t",
			runID, repoFull, attemptText(fetched.RunAttempt), fetched.Status, attemptText(need.attempt), need.completed)
		if need.ahead(fetched.RunAttempt) {
			return false, OwedReadBehind, behind
		}
		if err := UpsertRun(withoutDeliveryID(ctx), pool, StoredRun(repoFull, kind, fetched)); err != nil {
			return false, OwedReadFailure, fmt.Errorf("upsert run %d: %w", runID, err)
		}
		return true, OwedReadBehind, behind
	}
	if err := UpsertRun(ctx, pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, OwedReadFailure, fmt.Errorf("upsert run %d: %w", runID, err)
	}
	if fetched.CompletedAt == nil {
		return true, "", nil
	}
	proved, err := runJobsProved(ctx, pool, repoFull, fetched, production)
	if err != nil {
		return true, OwedReadFailure, fmt.Errorf("read whether a final listing of run %d's jobs stands: %w", runID, err)
	}
	if proved {
		return true, "", nil
	}
	reason, err := readEndedRunJobs(ctx, waits, pool, github, owner, repo, repoFull, production, fetched)
	return true, reason, err
}

// readEndedRunJobs lists the jobs of run, which has ended, of repoFull (owner/repo) from GitHub and
// stores them under production's rule, recording the final listing of the run's attempt where the
// listing is one (finalListingAttempt). It answers, where the read did not finish, the reason it
// stays owed, with the read's error. A listing shorter than the count GitHub gave, or one that
// holds a job GitHub has not finished, as it can just after a run ends, stores what it holds and
// stays owed as OwedReadBehind, since the jobs it lacks are what the read was for; it stores them
// for no delivery (withoutDeliveryID), so the same delivery read again stores the listing that
// finishes the read.
func readEndedRunJobs(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, production Production, run FetchedRun) (OwedReadReason, error) {
	fetchedJobs, whole, err := listWorkflowRunJobs(ctx, waits, github, owner, repo, run.RunID)
	if err != nil {
		return owedReasonOf(err), fmt.Errorf("fetch jobs of run %d: %w", run.RunID, err)
	}
	jobs := RunJobs(repoFull, run.RunID, fetchedJobs, production)
	var behind error
	switch unfinished := slices.IndexFunc(jobs, jobUnfinished); {
	case !whole:
		behind = fmt.Errorf("run %d of %s: GitHub listed %d of its jobs, fewer than the count it gave", run.RunID, repoFull, len(fetchedJobs))
	case unfinished >= 0:
		behind = fmt.Errorf("run %d of %s: GitHub lists job %q of the ended run unfinished", run.RunID, repoFull, jobs[unfinished].Name)
	}
	write := ctx
	if behind != nil {
		write = withoutDeliveryID(ctx)
	}
	if err := upsertRunJobs(write, pool, repoFull, run.RunID, jobs, JobsComplete(jobs), finalListingAttempt(run, fetchedJobs, whole), jobsRule(production), nil); err != nil {
		return OwedReadFailure, fmt.Errorf("upsert jobs of run %d: %w", run.RunID, err)
	}
	if behind != nil {
		return OwedReadBehind, behind
	}
	return "", nil
}

// attemptText is attempt for a log line or an error, "none" where it is nil.
func attemptText[N int | int64](attempt *N) string {
	if attempt == nil {
		return "none"
	}
	return strconv.FormatInt(int64(*attempt), 10)
}
