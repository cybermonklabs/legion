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
	"log/slog"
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
	// OwedReadBehind: what is stored is behind what the read must find. For a run, GitHub's answer
	// or the row it leaves is behind what an envelope reported of it (runObligation.metBy): an
	// earlier attempt than the envelope named, or the run still running after an envelope reported
	// its attempt completed. For a merge, the row as stored disagrees with GitHub's answer after a
	// read that began later wrote it, or after the delivery applied its write before
	// (mergeStoredAs).
	OwedReadBehind OwedReadReason = "behind"
)

// OwedReadReasons are the reasons delivery_reads_owed holds.
var OwedReadReasons = []OwedReadReason{OwedReadFailure, OwedReadRefusal, OwedReadUnmerged, OwedReadUnlabeled, OwedReadBehind}

// owedReadBackoffLimit is the longest the repair waits to read an owed row again
// (owedReadBackoff).
const owedReadBackoffLimit = 6 * time.Hour

// owedReadBackoff is how long after a repair read that left a row owed the repair reads it next,
// where that read was the row's reads-th: ReconcileInterval doubled for each, from 10 minutes, to
// at most owedReadBackoffLimit. An owe is due at once, since most of what leaves a read owed (a
// 5xx, a label the classifier adds a minute after the merge) lasts minutes; a cause that lasts
// costs a few reads in its first hours and at most four a day after that.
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

// writeOwedRead owes the read owe names, at at. An owe of a row already owed makes it due at at,
// takes owe's reason, run kind and delivery, merges owe's obligation into the row's as
// runObligation.with does, and gives the row a new revision, so a reader that took the row's state
// before this owe deletes nothing and moves nothing (settleOwedRead). It keeps the row's reads, and
// its owed_at unless owe advances the obligation, to a later attempt, or to the completion of the
// attempt owed, an owe of a completion that names no attempt included, which completes the attempt
// the row owes: such an owe is a fact the row did not owe before, so its 28 days start at at
// (dropOwedReadsBefore), and an older obligation's age never drops it unread. Then, in the same
// transaction, it merges the run's stored version into the row (advanceOwedRun): a read that stored
// a later attempt than the envelopes named, or its completion, but did not finish, as one whose
// jobs listing failed, so owes what it stored, and no failure between two writes leaves the owe
// behind the run. The envelopes' obligation meets the row's before the stored run does, since a
// completion that names no attempt completes the attempt the row owes, not the one stored.
func writeOwedRead(ctx context.Context, pool *store.Pool, owe owedRead, at time.Time) error {
	var runKind *string
	if owe.subject == OwedReadRun {
		kind := string(owe.runKind)
		runKind = &kind
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// A comparison with a null attempt is null, so the case falls to its else: either names none.
		if _, err := tx.Exec(ctx, `
		insert into delivery_reads_owed as o (repo, subject, number, run_kind, run_attempt, completed, reason, delivery_id,
			owed_at, last_owed_at, next_read_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $9)
		on conflict (repo, subject, number) do update set
			owed_at = case
				when coalesce(excluded.run_attempt > o.run_attempt, o.run_attempt is null and excluded.run_attempt is not null)
					or ((excluded.run_attempt is null or excluded.run_attempt is not distinct from o.run_attempt) and excluded.completed and not o.completed)
				then excluded.owed_at else o.owed_at end,
			run_kind = excluded.run_kind,
			completed = case
				when o.run_attempt > excluded.run_attempt then o.completed
				when o.run_attempt < excluded.run_attempt then excluded.completed
				else o.completed or excluded.completed end,
			run_attempt = greatest(o.run_attempt, excluded.run_attempt),
			reason = excluded.reason, delivery_id = excluded.delivery_id,
			last_owed_at = excluded.last_owed_at, next_read_at = excluded.next_read_at, revision = excluded.revision`,
			owe.repo, string(owe.subject), owe.number, runKind, owe.need.attempt, owe.need.completed, string(owe.reason), owe.deliveryID, at); err != nil {
			return err
		}
		return advanceOwedRun(ctx, tx, owe.owedReadKey, at)
	})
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

// settleOwedRead settles the read of key that a reader made after it took state, the row's state
// then: where again is "" it deletes the row, and otherwise it keeps the row for a read
// owedReadBackoff after now, reads, the row's count when the reader took it, plus one, with again
// as its reason. Either applies only while the row still holds state's revision and obligation: an
// owe made during the read gave the row another revision, and maybe another obligation
// (writeOwedRead), so a read made for the obligation before it neither ends nor moves it, and its
// row stands as that owe wrote it. Unless it deleted the row, it then advances the row's obligation
// to the stored run where that is later (advanceOwedRun), whatever revision the row holds by then,
// since an advance only moves an obligation forward: an owe made during the read, which kept the
// row from this settle, may name only the attempt the read had passed. It answers whether the row
// held state.
func settleOwedRead(ctx context.Context, pool *store.Pool, key owedReadKey, state owedReadState, again OwedReadReason, reads int64, now time.Time) (bool, error) {
	var (
		tag pgconn.CommandTag
		err error
	)
	const matches = `repo = $1 and subject = $2 and number = $3 and revision = $4 and run_attempt is not distinct from $5 and completed = $6`
	if again == "" {
		tag, err = pool.Exec(ctx, `delete from delivery_reads_owed where `+matches,
			key.repo, string(key.subject), key.number, state.revision, state.need.attempt, state.need.completed)
	} else {
		tag, err = pool.Exec(ctx, `update delivery_reads_owed set reads = $7, reason = $8, next_read_at = $9 where `+matches,
			key.repo, string(key.subject), key.number, state.revision, state.need.attempt, state.need.completed,
			reads+1, string(again), now.Add(owedReadBackoff(reads+1)))
	}
	if err != nil {
		return false, err
	}
	held := tag.RowsAffected() == 1
	if again == "" && held {
		return held, nil
	}
	return held, advanceOwedRun(ctx, pool, key, now)
}

// advanceOwedRun merges the version the run's stored row holds into the obligation of key's owed
// row, a run's, where that is later: the later attempt, with the stored completion, or the attempt
// owed completed; an obligation naming no attempt takes the stored attempt and keeps its own
// completion, which completes the attempt the run stands at. A read that stored a re-run but did not
// finish, as one whose jobs listing failed, owes the stored attempt then, and its 28 days start at
// at, as writeOwedRead starts them for an owe that advances: the re-run is a fact the row did not
// owe, and the run's listing window, which runs from its creation, may never reach it again.
func advanceOwedRun(ctx context.Context, q dbWriter, key owedReadKey, at time.Time) error {
	if key.subject != OwedReadRun {
		return nil
	}
	_, err := q.Exec(ctx, `
		update delivery_reads_owed o
		set run_attempt = r.run_attempt,
			completed = case when o.run_attempt is null then o.completed or r.completed_at is not null else r.completed_at is not null end,
			owed_at = $3
		from delivery_runs r
		where o.repo = $1 and o.subject = 'run' and o.number = $2 and r.repo = o.repo and r.run_id = o.number
			and (coalesce(r.run_attempt > o.run_attempt, o.run_attempt is null and r.run_attempt is not null)
				or (r.run_attempt is not distinct from o.run_attempt and r.completed_at is not null and not o.completed))`,
		key.repo, key.number, at)
	return err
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

// errMergeReadOvertaken is the answer of a write of a merged pull request's row where a read of it
// that began later has written the row already (mergeRead.claim): this read's answer is not
// stored, and the read finishes only where the row as stored agrees with it (readMerge).
var errMergeReadOvertaken = errors.New("a later read of the merged pull request has written it")

// mergeRead is one read of a merged pull request, with the ticket it took before it asked GitHub
// (takeMergeRead).
type mergeRead struct {
	repo   string
	number int
	ticket int64
}

// takeMergeRead takes a ticket for a read of merged pull request number of repo before the read
// asks GitHub, so tickets rise with the moment a read began. The read writes or deletes the pull
// request's delivery row only where no read that began after it has written that row
// (mergeRead.claim): the intake's read, the repair's, the reconcile's completion of a partial row,
// its merged-PR search and its attribution backfill can read one pull request at once, the answer
// of the one that began first can land last, and the delivery row carries no order of its own, a
// read deleting it for a pull request outside the population.
func takeMergeRead(ctx context.Context, pool *store.Pool, repo string, number int) (mergeRead, error) {
	ticket, err := mergeReadTicket(ctx, pool)
	return mergeRead{repo: repo, number: number, ticket: ticket}, err
}

// mergeReadTicket is the next ticket of the reads of merged pull requests (takeMergeRead).
func mergeReadTicket(ctx context.Context, pool *store.Pool) (int64, error) {
	var ticket int64
	err := pool.QueryRow(ctx, `select nextval('delivery_merge_read_tickets')`).Scan(&ticket)
	return ticket, err
}

// claim records, in q's transaction, that read writes its pull request's row, and answers
// errMergeReadOvertaken where a whole read that began after it has written the row already. It
// answers too whether an attribution backfill that began after it has stored the row's attribution
// inputs (claimInputs), whose inputs, sessions and issue the write then keeps. A failed read, a
// delivery's effect already applied (appliedInTx), a backfill's store its updated_at guard voids
// (StoreAttributionInputs) and the backfill's store-back of a row's own inputs claim nothing, so
// they overtake no read. The search's partial row over a complete one claims its ticket though it
// changes nothing, since its answer still orders the pull request's membership in the population
// (upsertPullRequestAsRead). The row lock it takes holds every other claim of the pull request until
// the transaction ends.
func (read mergeRead) claim(ctx context.Context, q dbWriter) (keepInputs bool, err error) {
	err = q.QueryRow(ctx, `
		insert into delivery_merge_reads (repo, number, written) values ($1, $2, $3)
		on conflict (repo, number) do update set written = excluded.written
		where delivery_merge_reads.written < excluded.written
		returning inputs_written > $3`, read.repo, read.number, read.ticket).Scan(&keepInputs)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errMergeReadOvertaken
	}
	return keepInputs, err
}

// claimInputs is claim for the attribution backfill, which reads the pull request's attribution
// inputs alone: it records read as the read whose inputs the row holds, and answers
// errMergeReadOvertaken where a read that began after it, a whole read or another backfill, has
// written the row already. A whole read that began before it still writes every other fact (claim).
func (read mergeRead) claimInputs(ctx context.Context, q dbWriter) error {
	tag, err := q.Exec(ctx, `
		insert into delivery_merge_reads (repo, number, inputs_written) values ($1, $2, $3)
		on conflict (repo, number) do update set inputs_written = excluded.inputs_written
		where delivery_merge_reads.written < excluded.inputs_written
			and delivery_merge_reads.inputs_written < excluded.inputs_written`, read.repo, read.number, read.ticket)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errMergeReadOvertaken
	}
	return nil
}

// deletePullRequestAsRead deletes the delivery row of read's pull request, outside the population,
// where no whole read of it that began after read has written it (mergeRead.claim), and answers
// errMergeReadOvertaken where one has. It deletes rather than flags the row: a pull request
// outside the population is no row of the timeline, and a flag would be a second way of saying so.
// It answers too whether it deleted a row while no read of the pull request was owed, decided in
// the delete's transaction, which the merged-PR search counts as a removal no event made
// (scanWindow.noteRemoval).
func deletePullRequestAsRead(ctx context.Context, pool *store.Pool, read mergeRead) (removed bool, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := read.claim(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			with deleted as (delete from delivery_pull_requests where repo = $1 and number = $2 returning 1)
			select exists (select 1 from deleted)
				and not exists (select 1 from delivery_reads_owed where repo = $1 and subject = 'merge' and number = $2)`,
			read.repo, read.number).Scan(&removed)
	})
	return removed, err
}

// readMerge reads merged pull request number of repoFull (owner/repo) from GitHub and stores what
// the timeline keeps of it by settings, the same decision the merged-PR search makes: the complete
// row of a pull request in the population (completePullRequest, with messages, its commit
// messages where the caller has paged them, else nil), and none of one outside it, whose stored row
// it deletes. It takes a ticket first (takeMergeRead), and where a read of the pull request that
// began after it has written the row by the time it writes, it writes nothing. Tickets order the
// moments reads began, not the answers GitHub gave, so the read is then held to the row as stored:
// it finishes where the row agrees with its own answer (mergeStoredAs), and otherwise stays owed
// (OwedReadBehind) for a read that takes a later ticket. The same holds where its delivery applied
// the row's write before (appliedInTx), since a later read may have deleted that row since. It
// answers whether it stored the complete row and, where the read did not finish, the reason it
// stays owed (OwedReadReason), with the read's error: a read GitHub failed or refused, a pull
// request GitHub does not report merged, one of the deploy repository with neither task label, a
// row as stored that disagrees with GitHub's answer, and a write that failed. A rate limit is among
// the failures, and its *githubapp.RateLimitError answers errors.As through the error.
func (a *Attributor) readMerge(ctx context.Context, waits pageClock, pool *store.Pool, github *githubapp.Client, settings DeliverySettings, owner, repo, repoFull string, number int, messages []string) (bool, OwedReadReason, error) {
	read, err := takeMergeRead(ctx, pool, repoFull, number)
	if err != nil {
		return false, OwedReadFailure, fmt.Errorf("take a read of merged PR %s#%d: %w", repoFull, number, err)
	}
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
		_, err = deletePullRequestAsRead(ctx, pool, read)
	} else {
		err = a.completePullRequest(ctx, waits, pool, github, owner, repo, repoFull, number, fetched, messages, read)
	}
	switch {
	case err == nil, errors.Is(err, errMergeReadOvertaken):
	case !isPopulation:
		return false, OwedReadFailure, fmt.Errorf("delete %s#%d, which is outside the population: %w", repoFull, number, err)
	default:
		return false, owedReasonOf(err), err
	}
	wrote := isPopulation && err == nil
	behind, err := mergeStoredAs(ctx, pool, repoFull, number, isPopulation)
	if err != nil {
		return false, OwedReadFailure, err
	}
	if behind != nil {
		return false, OwedReadBehind, behind
	}
	return wrote, "", nil
}

// mergeStoredAs reads repo#number's delivery row back after a read of it wrote, or wrote nothing,
// and answers an error naming the disagreement where the row is not as GitHub's answer to that
// read makes it: the complete row where GitHub answered the pull request in the population
// (population), and no row where it answered it outside; and nil where it is.
func mergeStoredAs(ctx context.Context, pool *store.Pool, repo string, number int, population bool) (behind error, err error) {
	var partial bool
	err = pool.QueryRow(ctx, `select partial from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&partial)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if population {
			return fmt.Errorf("%s#%d: GitHub answers it in the population, and no row of it is stored", repo, number), nil
		}
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read %s#%d back: %w", repo, number, err)
	case !population:
		return fmt.Errorf("%s#%d: GitHub answers it outside the population, and a row of it is stored", repo, number), nil
	case partial:
		return fmt.Errorf("%s#%d: GitHub answers it in the population, and only a partial row of it is stored", repo, number), nil
	}
	return nil, nil
}

// readDeliveryRun reads run runID of repoFull (owner/repo) from GitHub and stores it as a run of
// kind, and, once GitHub reports it concluded, its jobs under production's rule, recording the final
// listing of its attempt where the listing is one (finalListingAttempt); where that final listing
// of the attempt GitHub names still stands (runJobsProved), it reads no jobs. Every stored field comes
// from GitHub's answer, never from an envelope, which any Envoy /v1 bearer can publish. need is what
// the envelopes reported of the run, the attempt they named and whether they reported it completed.
// An answer behind it (runObligation.metBy) leaves the read owed (OwedReadBehind), since that fact
// is what those envelopes brought: an earlier attempt than need names is stored not at all, since it
// would move the run's row back an attempt, and the attempt need names, still running, is stored as
// GitHub reports it for no delivery (withoutDeliveryID), so a later read of the same delivery, a
// redelivery or a replay, still stores the completion GitHub reports by then. An answer that lands
// after another read stored a later attempt, or this attempt completed, leaves that row as it is
// (UpsertRun) and counts as stored, since the row holds what the answer reported or later. The
// read is held to the row its write leaves, not to GitHub's answer alone: an answer naming no
// attempt leaves a row that names one as it is, and where that row is behind need the read stays
// owed (OwedReadBehind). The jobs are held the same way, to the rows the write leaves: the stored
// run must hold the answer's attempt, completed, before the jobs are listed and after their write,
// or the read stays owed, since the stored jobs would be no listing of the stored attempt; where
// the write left a stored job of a later version than the listing's (upsertRunJobs) it stays owed;
// and so it does where the listing of the completed run is not settled (jobsListingSettled). Every
// write of the read records its delivery, a record that decides nothing (appliedMonotonic), so a
// later read of the same delivery writes what GitHub reports by then. It answers whether it stored
// the run, and, where the read did not finish, the reason it stays owed, with the read's error, as
// readMerge does.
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
	var storedAttempt *int
	var storedCompleted bool
	if err := pool.QueryRow(ctx, `select run_attempt, completed_at is not null from delivery_runs where repo = $1 and run_id = $2`,
		repoFull, runID).Scan(&storedAttempt, &storedCompleted); err != nil {
		return false, OwedReadFailure, fmt.Errorf("read run %d back: %w", runID, err)
	}
	if !need.metBy(storedAttempt, storedCompleted) {
		return false, OwedReadBehind, fmt.Errorf("run %d of %s: the stored row holds attempt %s, completed %t, behind the envelopes' attempt %s, completed %t, after GitHub reported attempt %s %q",
			runID, repoFull, attemptText(storedAttempt), storedCompleted, attemptText(need.attempt), need.completed, attemptText(fetched.RunAttempt), fetched.Status)
	}
	if fetched.CompletedAt == nil {
		return true, "", nil
	}
	if !sameAttempt(storedAttempt, fetched.RunAttempt) || !storedCompleted {
		return true, OwedReadBehind, fmt.Errorf("run %d of %s: the stored row holds attempt %s, completed %t, not the attempt %s GitHub reported completed, whose jobs it would list",
			runID, repoFull, attemptText(storedAttempt), storedCompleted, attemptText(fetched.RunAttempt))
	}
	if proved, err := runJobsProved(ctx, pool, repoFull, fetched, production); err != nil {
		slog.Warn("dispatch delivery: read whether a run's jobs are proved; reading them", "repo", repoFull, "run_id", runID, "error", err)
	} else if proved {
		return true, "", nil
	}
	fetchedJobs, whole, err := listWorkflowRunJobs(ctx, waits, github, owner, repo, runID)
	if err != nil {
		return true, owedReasonOf(err), fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := jobsOfAttempt(RunJobs(repoFull, runID, fetchedJobs, production), fetched.RunAttempt)
	_, err = upsertRunJobs(ctx, pool, repoFull, runID, jobs, JobsComplete(jobs), finalListingAttempt(fetched, fetchedJobs, whole), jobsRule(production))
	switch {
	case errors.Is(err, errJobsSuperseded):
		return true, OwedReadBehind, fmt.Errorf("jobs of run %d of %s listed after attempt %s: %w", runID, repoFull, attemptText(fetched.RunAttempt), err)
	case err != nil:
		return true, OwedReadFailure, fmt.Errorf("upsert jobs of run %d: %w", runID, err)
	case !jobsListingSettled(jobs, whole, fetched.RunAttempt):
		return true, OwedReadBehind, fmt.Errorf("jobs of run %d of %s, which GitHub reports completed at attempt %s: the listing of %d jobs is short of its total, changed its total between pages, lists an unfinished job, or lists a job of another attempt",
			runID, repoFull, attemptText(fetched.RunAttempt), len(jobs))
	}
	if err := pool.QueryRow(ctx, `select run_attempt from delivery_runs where repo = $1 and run_id = $2`, repoFull, runID).Scan(&storedAttempt); err != nil {
		return true, OwedReadFailure, fmt.Errorf("read run %d back after its jobs: %w", runID, err)
	}
	if !sameAttempt(storedAttempt, fetched.RunAttempt) {
		return true, OwedReadBehind, fmt.Errorf("run %d of %s: the stored row moved to attempt %s while the jobs of attempt %s were listed",
			runID, repoFull, attemptText(storedAttempt), attemptText(fetched.RunAttempt))
	}
	return true, "", nil
}

// sameAttempt reports whether a and b name one attempt, or both name none.
func sameAttempt(a, b *int) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// jobsListingSettled reports whether a jobs listing of a run GitHub reported completed at attempt is
// one a read may finish on: whole (every page named one total, and the pages held that many jobs),
// each job named once, with no job that has neither a completion time nor a conclusion
// (jobUnfinished), and every job naming exactly attempt. A name the pages repeat counts twice
// toward the total, so the pages held a job fewer than they meet, as when a job moved between pages
// while they were read. GitHub's latest listing (filter=latest, the one every read here makes)
// names the run's latest attempt on every job, a re-run of failed jobs included, whose kept jobs it
// lists under the new attempt with their first start; so a job of another attempt means the run was
// re-run while the pages were read, whichever way the pages straddle it. An empty whole listing
// settles too: a run that ended with no job, as one whose workflow could not start, has none to
// come.
func jobsListingSettled(jobs []DeliveryRunJob, whole bool, attempt *int) bool {
	named := make(map[string]bool, len(jobs))
	return whole && !slices.ContainsFunc(jobs, func(job DeliveryRunJob) bool {
		repeated := named[job.Name]
		named[job.Name] = true
		return repeated || jobUnfinished(job) || !sameAttempt(job.RunAttempt, attempt)
	})
}

// attemptText is attempt for a log line or an error, "none" where it is nil.
func attemptText[N int | int64](attempt *N) string {
	if attempt == nil {
		return "none"
	}
	return strconv.FormatInt(int64(*attempt), 10)
}
