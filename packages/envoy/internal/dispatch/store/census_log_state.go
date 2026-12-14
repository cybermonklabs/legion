package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// census_log_state.go holds the reads and writes of the version census log runner's one progress
// row (capture_census_log_state, migration 20261214094409). The row's totals are the census's own
// encoding, which the store keeps as bytes and never reads.

// CensusLogOutcome is what ClaimCensusLog found of the row.
type CensusLogOutcome int

const (
	// CensusLogClaimed is a claim taken: the pass reads the walk's next page and records it.
	CensusLogClaimed CensusLogOutcome = iota
	// CensusLogHeld is a row another transaction locks or another pass's claim holds.
	CensusLogHeld
	// CensusLogDone is a row whose walk for the claim's UTC day, or a later one, is complete.
	CensusLogDone
)

// CensusLogClaim is what a claim of the row found, and for CensusLogClaimed the walk it took: its
// cycle and UTC day, the last document it passed ("" at its start), its encoded totals (nil at its
// start), and the version and token its record names.
type CensusLogClaim struct {
	Outcome CensusLogOutcome
	Token   string
	Cycle   int64
	Day     time.Time
	After   string
	Totals  []byte
	Version int64
}

// CensusLogBeginner is what ClaimCensusLog opens its transaction on: the shared pool.
type CensusLogBeginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// ClaimCensusLog claims the row at now, the claiming pass's own clock, for token until until, in
// one short READ COMMITTED transaction. It takes the row for update skip locked, so a row another
// transaction locks is CensusLogHeld, as is a row whose claim has not expired by now. A row whose
// walk is complete for now's UTC day or a later one is CensusLogDone, and the claim writes
// nothing. Otherwise it claims the row: where no walk has started, or the walk complete is an
// earlier day's, it first replaces that walk with a new one for now's UTC day, at the next cycle.
// Both times go into the SQL, so the claim judges the pass's clock and never the database's.
func ClaimCensusLog(ctx context.Context, db CensusLogBeginner, token string, now, until time.Time) (CensusLogClaim, error) {
	if !until.After(now) {
		return CensusLogClaim{}, fmt.Errorf("claim the census log at %s: its claim's expiry %s must be after it",
			now.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	}
	var claim CensusLogClaim
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var (
			day                    *time.Time
			today                  time.Time
			done, claimedElsewhere bool
		)
		err := tx.QueryRow(ctx, `
			select cycle_day, completed_at is not null, coalesce(claim_expires_at > $1, false),
				($1::timestamptz at time zone 'UTC')::date
			from capture_census_log_state
			for update skip locked`, now).Scan(&day, &done, &claimedElsewhere, &today)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			claim.Outcome = CensusLogHeld
			return nil
		case err != nil:
			return err
		case claimedElsewhere:
			claim.Outcome = CensusLogHeld
			return nil
		case done && day != nil && !day.Before(today):
			claim.Outcome = CensusLogDone
			return nil
		}
		renew := day == nil || done
		var after *string
		err = tx.QueryRow(ctx, `
			update capture_census_log_state
			set cycle = case when $3 then cycle + 1 else cycle end,
				cycle_day = case when $3 then ($4::timestamptz at time zone 'UTC')::date else cycle_day end,
				after_artifact_id = case when $3 then null else after_artifact_id end,
				totals = case when $3 then null else totals end,
				completed_at = case when $3 then null else completed_at end,
				claim_token = $1::uuid, claim_expires_at = $2
			returning cycle, cycle_day, after_artifact_id::text, totals, version`,
			token, until, renew, now).Scan(&claim.Cycle, &claim.Day, &after, &claim.Totals, &claim.Version)
		if err != nil {
			return err
		}
		claim.Outcome, claim.Token, claim.After = CensusLogClaimed, token, deref(after)
		return nil
	})
	if err != nil {
		return CensusLogClaim{}, fmt.Errorf("claim the census log: %w", err)
	}
	return claim, nil
}

// CensusLogWriter is what RecordCensusLogPage writes on: the shared pool.
type CensusLogWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RecordCensusLogPage records, in one statement, the page claim's pass read: the walk passed after
// (left as it stood where after is "") and its totals are now totals, completed at at where
// complete. It ends the claim and adds one to the version. It writes only where claim's token,
// version and cycle still hold the row, and answers false where they do not: the claim lapsed
// and another pass took the walk on, so this pass's page counts for nothing.
func RecordCensusLogPage(ctx context.Context, db CensusLogWriter, claim CensusLogClaim, after string, totals []byte, complete bool, at time.Time) (bool, error) {
	var completedAt *time.Time
	if complete {
		completedAt = &at
	}
	tag, err := db.Exec(ctx, `
		update capture_census_log_state
		set after_artifact_id = coalesce(nullif($4, '')::uuid, after_artifact_id), totals = $5, completed_at = $6,
			version = version + 1, claim_token = null, claim_expires_at = null
		where claim_token = $1::uuid and version = $2 and cycle = $3`,
		claim.Token, claim.Version, claim.Cycle, after, totals, completedAt)
	if err != nil {
		return false, fmt.Errorf("record the census log's page: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
