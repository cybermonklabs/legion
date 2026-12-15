package delivery

// reads_owed.go holds the reads of GitHub the delivery timeline is owed (delivery_reads_owed,
// migration 20261215051201): the GitHub intake owes one where it would otherwise acknowledge a
// merged pull request's or a deploy repository's run's envelope whose read it could not finish
// (Intake.readOwing), and the delivery reconcile's repair reads each row that is due
// (Reconcile.repairOwedReads). Both make the read through the same two functions,
// Attributor.readMerge and readDeliveryRun.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	// OwedReadRunning: GitHub does not report completed a run an envelope reported completed.
	OwedReadRunning OwedReadReason = "running"
)

// OwedReadReasons are the reasons delivery_reads_owed holds.
var OwedReadReasons = []OwedReadReason{OwedReadFailure, OwedReadRefusal, OwedReadUnmerged, OwedReadUnlabeled, OwedReadRunning}

// owedReadBackoffLimit is the longest the repair waits to read an owed row again
// (owedReadBackoff).
const owedReadBackoffLimit = 6 * time.Hour

// owedReadBackoff is how long after a repair read that left a row owed the repair reads it next,
// where that read was the row's reads-th: ReconcileInterval doubled for each, from 10 minutes, to
// at most owedReadBackoffLimit. An owe is due at once, since most of what leaves a read owed (a
// 5xx, a label the classifier adds a minute after the merge) lasts minutes; a cause that lasts
// costs a few reads in its first hours and at most four a day after that.
func owedReadBackoff(reads int64) time.Duration {
	wait := ReconcileInterval
	for range reads {
		wait *= 2
		if wait >= owedReadBackoffLimit {
			return owedReadBackoffLimit
		}
	}
	return wait
}

// owedReadKey names one owed read: the repository as the envelope names it, which
// delivery_pull_requests and delivery_runs key their rows by, the subject, and the pull request's
// number or the run's id.
type owedReadKey struct {
	repo    string
	subject OwedReadSubject
	number  int64
}

// owedRead is one owe of a read: its key; for a run, the workflow kind the settings named it a run
// of, the highest attempt an owing envelope named (nil for none), and whether an owing envelope
// reported it completed; what the read found; and the GitHub delivery that owed it, "" where its
// envelope named none.
type owedRead struct {
	owedReadKey
	runKind    DeliveryRunKind
	runAttempt *int64
	completed  bool
	reason     OwedReadReason
	deliveryID string
}

// owedReadRow is a row of delivery_reads_owed as the repair reads it.
type owedReadRow struct {
	owedRead
	reads              int64
	owedAt, lastOwedAt time.Time
	revision           int64
}

// owedReadColumns is the select list scanOwedRead reads, in its order.
const owedReadColumns = `repo, subject, number, coalesce(run_kind, ''), run_attempt, completed, reason, delivery_id,
	reads, owed_at, last_owed_at, revision`

func scanOwedRead(row pgx.CollectableRow) (owedReadRow, error) {
	var owed owedReadRow
	var subject, runKind, reason string
	err := row.Scan(&owed.repo, &subject, &owed.number, &runKind, &owed.runAttempt, &owed.completed, &reason,
		&owed.deliveryID, &owed.reads, &owed.owedAt, &owed.lastOwedAt, &owed.revision)
	owed.subject, owed.runKind, owed.reason = OwedReadSubject(subject), DeliveryRunKind(runKind), OwedReadReason(reason)
	return owed, err
}

// writeOwedRead owes the read owe names, at at. An owe of a row already owed makes it due at at,
// takes owe's reason, run kind and delivery, the higher of the two attempts, and the completion
// either reported, and gives the row a new revision, so a reader that took the row's revision before
// this owe deletes nothing and moves nothing (settleOwedRead). It keeps the row's owed_at and
// reads.
func writeOwedRead(ctx context.Context, pool *store.Pool, owe owedRead, at time.Time) error {
	var runKind *string
	if owe.subject == OwedReadRun {
		kind := string(owe.runKind)
		runKind = &kind
	}
	_, err := pool.Exec(ctx, `
		insert into delivery_reads_owed as o (repo, subject, number, run_kind, run_attempt, completed, reason, delivery_id,
			owed_at, last_owed_at, next_read_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $9)
		on conflict (repo, subject, number) do update set
			run_kind = excluded.run_kind, run_attempt = greatest(o.run_attempt, excluded.run_attempt),
			completed = o.completed or excluded.completed, reason = excluded.reason, delivery_id = excluded.delivery_id,
			last_owed_at = excluded.last_owed_at, next_read_at = excluded.next_read_at, revision = excluded.revision`,
		owe.repo, string(owe.subject), owe.number, runKind, owe.runAttempt, owe.completed, string(owe.reason), owe.deliveryID, at)
	return err
}

// owedRevision is the revision of key's owed row, and whether a read of key is owed.
func owedRevision(ctx context.Context, q store.Queryer, key owedReadKey) (int64, bool, error) {
	var revision int64
	err := q.QueryRow(ctx, `select revision from delivery_reads_owed where repo = $1 and subject = $2 and number = $3`,
		key.repo, string(key.subject), key.number).Scan(&revision)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, err
	}
	return revision, true, nil
}

// settleOwedRead settles the read of key that a reader made after it took revision, the row's
// revision then: where again is "" it deletes the row, and otherwise it keeps the row for a read
// owedReadBackoff after now, reads, the row's count when the reader took it, plus one, with again
// as its reason. Either applies only while the row still holds revision: an owe made during the
// read gave the row another (writeOwedRead), and its row stands as that owe wrote it. It answers
// whether the row held revision.
func settleOwedRead(ctx context.Context, pool *store.Pool, key owedReadKey, revision int64, again OwedReadReason, reads int64, now time.Time) (bool, error) {
	var (
		tag pgconn.CommandTag
		err error
	)
	if again == "" {
		tag, err = pool.Exec(ctx, `delete from delivery_reads_owed where repo = $1 and subject = $2 and number = $3 and revision = $4`,
			key.repo, string(key.subject), key.number, revision)
	} else {
		tag, err = pool.Exec(ctx, `update delivery_reads_owed set reads = $5, reason = $6, next_read_at = $7
			where repo = $1 and subject = $2 and number = $3 and revision = $4`,
			key.repo, string(key.subject), key.number, revision, reads+1, string(again), now.Add(owedReadBackoff(reads+1)))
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
// kind, and, once GitHub reports it concluded, its jobs under production's rule, recording the final
// listing of its attempt where the listing is one (finalListingAttempt). Every stored field comes
// from GitHub's answer, never from an envelope, which any Envoy /v1 bearer can publish. completed
// says an envelope reported the run completed: a run GitHub still reports running is then stored
// as GitHub reports it and stays owed (OwedReadRunning), since the run's completion is what that
// envelope brought. It answers whether it stored the run, and, where the read did not finish, the
// reason it stays owed, with the read's error, as readMerge does.
func readDeliveryRun(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, owner, repo, repoFull string, kind DeliveryRunKind, production Production, runID int64, completed bool) (bool, OwedReadReason, error) {
	fetched, err := FetchWorkflowRun(ctx, waits, github, owner, repo, runID)
	if err != nil {
		return false, owedReasonOf(err), fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}
	if err := UpsertRun(ctx, pool, StoredRun(repoFull, kind, fetched)); err != nil {
		return false, OwedReadFailure, fmt.Errorf("upsert run %d: %w", runID, err)
	}
	if fetched.CompletedAt == nil {
		if completed {
			return true, OwedReadRunning, fmt.Errorf("run %d of %s: an envelope reported it completed, but GitHub reports it %q", runID, repoFull, fetched.Status)
		}
		return true, "", nil
	}
	fetchedJobs, whole, err := listWorkflowRunJobs(ctx, waits, github, owner, repo, runID)
	if err != nil {
		return true, owedReasonOf(err), fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, production)
	if err := upsertRunJobs(ctx, pool, repoFull, runID, jobs, JobsComplete(jobs), finalListingAttempt(fetched, fetchedJobs, whole), jobsRule(production)); err != nil {
		return true, OwedReadFailure, fmt.Errorf("upsert jobs of run %d: %w", runID, err)
	}
	return true, "", nil
}
