package delivery

// ci_results_owed.go holds the reads of CI-results runs a failed read left owed
// (ci_results_runs_owed and ci_results_listings_owed, migration 20261215034029): the GitHub intake
// owes one where it acknowledges a completed run's envelope with no read recorded
// (Intake.readCIResultsRun), and the delivery reconcile's repair reads what each names and deletes
// it (repairCIResultsRuns).

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciResultsOwedBackoffLimit is the longest the repair waits to read an owed row again
// (ciResultsOwedBackoff).
const ciResultsOwedBackoffLimit = 6 * time.Hour

// ciResultsOwedWindowReach is how far before the run's completion the window of an owed listing
// starts (ciResultsOwedWindow): a day, which holds the creation of a first attempt that queued and
// ran for longer than any job of ci-results.yaml may (70 minutes at most). A re-run of a run created
// before it is outside the window: such an envelope named no run the repair could read.
const ciResultsOwedWindowReach = 24 * time.Hour

// ciResultsOwedBackoff is how long after a read that left a row owed the repair reads it next,
// where that read was the row's reads-th: ReconcileInterval doubled for each, from 10 minutes, to at
// most ciResultsOwedBackoffLimit. The intake owes a row for the next pass, since most failures it
// meets (a 5xx, an attempt GitHub's API does not yet name completed) last minutes. A cause that
// lasts (an outage, an attempt still running) then costs a few reads in its first hours rather
// than one each pass, and at most four a day after that, while a run whose cause has cleared waits
// at most the limit for its results.
func ciResultsOwedBackoff(reads int64) time.Duration {
	wait := ReconcileInterval
	for range reads {
		wait *= 2
		if wait >= ciResultsOwedBackoffLimit {
			return ciResultsOwedBackoffLimit
		}
	}
	return wait
}

// ciResultsOwedWindow is the window of creation times an envelope that names no run owes a
// listing over: the day before updated, GitHub's time of the run's completion as the envelope
// gives it, or before at, the moment the intake took the envelope, where updated is no RFC 3339
// time. updated makes the window the same at each delivery of the envelope, so its row is one.
func ciResultsOwedWindow(updated string, at time.Time) (since, until time.Time) {
	until = at
	if completed, err := time.Parse(time.RFC3339, updated); err == nil {
		until = completed
	}
	until = until.UTC().Truncate(time.Second)
	return until.Add(-ciResultsOwedWindowReach), until
}

// owedCIResultsRun is a row of ci_results_runs_owed.
type owedCIResultsRun struct {
	key    specresults.RunKey
	reads  int64
	owedAt time.Time
}

// owedCIResultsListing is a row of ci_results_listings_owed. from is where its next listing starts:
// listed_through, or created_since where no listing has gone past it.
type owedCIResultsListing struct {
	repository, path   string
	since, until, from time.Time
	reads              int64
}

// ciResultsSettleTimeout bounds each write that settles an owed row (settleOwedCIResultsRun,
// settleOwedCIResultsListing), which runs on a context of its own: the repair's bound is what cuts
// a read or a listing short, and what the write keeps must outlive it. A row the bound cut left due
// would be the first row of every pass and be cut again, so no row after it would be read, and a
// window longer than one pass's bound would be listed again from its start in every pass.
const ciResultsSettleTimeout = 5 * time.Second

// oweCIResultsRun owes the read of key from at. A read owed already stays as it is.
func oweCIResultsRun(ctx context.Context, pool *store.Pool, key specresults.RunKey, at time.Time) error {
	_, err := pool.Exec(ctx, `
		insert into ci_results_runs_owed (repository, run_id, attempt, owed_at, next_read_at)
		values ($1, $2, $3, $4, $4)
		on conflict (repository, run_id, attempt) do nothing`,
		strings.ToLower(key.Repository), key.RunID, key.Attempt, at)
	return err
}

// oweCIResultsListing owes a listing of the runs of path of repository created in [since, until],
// from at. A listing owed already stays as it is.
func oweCIResultsListing(ctx context.Context, pool *store.Pool, repository, path string, since, until, at time.Time) error {
	_, err := pool.Exec(ctx, `
		insert into ci_results_listings_owed (repository, workflow_path, created_since, created_until, owed_at, next_read_at)
		values ($1, $2, $3, $4, $5, $5)
		on conflict (repository, workflow_path, created_until) do nothing`,
		strings.ToLower(repository), path, since, until, at)
	return err
}

// owedCIResultsRuns is at most limit runs whose read is due at now, the longest due first.
func owedCIResultsRuns(ctx context.Context, q store.Queryer, now time.Time, limit int) ([]owedCIResultsRun, error) {
	rows, err := q.Query(ctx, `
		select repository, run_id, attempt, reads, owed_at from ci_results_runs_owed
		where next_read_at <= $1
		order by next_read_at, repository, run_id, attempt
		limit $2`, now, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedCIResultsRun, error) {
		var run owedCIResultsRun
		err := row.Scan(&run.key.Repository, &run.key.RunID, &run.key.Attempt, &run.reads, &run.owedAt)
		return run, err
	})
}

// owedCIResultsListings is every listing due at now, the longest due first.
func owedCIResultsListings(ctx context.Context, q store.Queryer, now time.Time) ([]owedCIResultsListing, error) {
	rows, err := q.Query(ctx, `
		select repository, workflow_path, created_since, created_until, coalesce(listed_through, created_since), reads
		from ci_results_listings_owed
		where next_read_at <= $1
		order by next_read_at, repository, workflow_path, created_until`, now)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedCIResultsListing, error) {
		var listing owedCIResultsListing
		err := row.Scan(&listing.repository, &listing.path, &listing.since, &listing.until, &listing.from, &listing.reads)
		return listing, err
	})
}

// settleOwedCIResultsRun deletes run's row, or, where again, keeps it for its next read: one more
// read, due ciResultsOwedBackoff after now. It writes on a context of its own
// (ciResultsSettleTimeout), so a read the repair's bound cut is owed again.
func settleOwedCIResultsRun(ctx context.Context, pool *store.Pool, run owedCIResultsRun, again bool, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ciResultsSettleTimeout)
	defer cancel()
	key := run.key
	if !again {
		_, err := pool.Exec(ctx, `delete from ci_results_runs_owed where repository = $1 and run_id = $2 and attempt = $3`,
			key.Repository, key.RunID, key.Attempt)
		return err
	}
	_, err := pool.Exec(ctx, `update ci_results_runs_owed set reads = $4, next_read_at = $5
		where repository = $1 and run_id = $2 and attempt = $3`,
		key.Repository, key.RunID, key.Attempt, run.reads+1, now.Add(ciResultsOwedBackoff(run.reads+1)))
	return err
}

// settleOwedCIResultsListing deletes listing's row, where done; or else keeps it with its listing
// done through through, a zero through where none of its windows was, never moving listed_through
// back; and, where again, makes one more read, due as settleOwedCIResultsRun makes a run's. It
// writes on a context of its own (ciResultsSettleTimeout), so the progress of a listing the
// repair's bound cut is kept, and the listing is owed again.
func settleOwedCIResultsListing(ctx context.Context, pool *store.Pool, listing owedCIResultsListing, done, again bool, through, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ciResultsSettleTimeout)
	defer cancel()
	if done {
		_, err := pool.Exec(ctx, `delete from ci_results_listings_owed where repository = $1 and workflow_path = $2 and created_until = $3`,
			listing.repository, listing.path, listing.until)
		return err
	}
	var progress *time.Time
	if through.After(listing.from) {
		progress = &through
	}
	reads, next := listing.reads, (*time.Time)(nil)
	if again {
		due := now.Add(ciResultsOwedBackoff(listing.reads + 1))
		reads, next = listing.reads+1, &due
	}
	_, err := pool.Exec(ctx, `update ci_results_listings_owed
		set listed_through = greatest(listed_through, $4::timestamptz), reads = $5, next_read_at = coalesce($6::timestamptz, next_read_at)
		where repository = $1 and workflow_path = $2 and created_until = $3`,
		listing.repository, listing.path, listing.until, progress, reads, next)
	return err
}

// dropOwedCIResultsBefore deletes every run owed before floor and every listing whose window ends
// before it, and answers what it deleted.
func dropOwedCIResultsBefore(ctx context.Context, q store.Queryer, floor time.Time) ([]owedCIResultsRun, []owedCIResultsListing, error) {
	rows, err := q.Query(ctx, `delete from ci_results_runs_owed where owed_at < $1 returning repository, run_id, attempt, reads, owed_at`, floor)
	if err != nil {
		return nil, nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedCIResultsRun, error) {
		var run owedCIResultsRun
		err := row.Scan(&run.key.Repository, &run.key.RunID, &run.key.Attempt, &run.reads, &run.owedAt)
		return run, err
	})
	if err != nil {
		return nil, nil, err
	}
	rows, err = q.Query(ctx, `delete from ci_results_listings_owed where created_until < $1
		returning repository, workflow_path, created_since, created_until, reads`, floor)
	if err != nil {
		return runs, nil, err
	}
	listings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedCIResultsListing, error) {
		var listing owedCIResultsListing
		err := row.Scan(&listing.repository, &listing.path, &listing.since, &listing.until, &listing.reads)
		return listing, err
	})
	return runs, listings, err
}

// countOwedCIResults is how many rows both tables hold, or "unknown" where Postgres did not answer,
// so a count that failed never reads as none owed.
func countOwedCIResults(ctx context.Context, q store.Queryer) any {
	var owed int64
	if err := q.QueryRow(ctx, `select (select count(*) from ci_results_runs_owed) + (select count(*) from ci_results_listings_owed)`).Scan(&owed); err != nil {
		return "unknown"
	}
	return owed
}
