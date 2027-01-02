package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// SearchWordChangesEvery is how old the oldest open row of search_word_changes is when the worker's
// pass adds the open rows to the totals. A shorter time writes each frequent word's total more often,
// and a longer one leaves the totals further behind.
const SearchWordChangesEvery = 10 * time.Second

// SearchWordChangesBatch is the most open rows that one transaction adds to the totals. The function
// takes fewer where they name many words (migration 20270102060000).
const SearchWordChangesBatch = 500

// searchWordChangesTimeout is how long the statement of one transaction of the pass may run. The
// function bounds the words it takes, but it takes at least one row, whatever that row names, and a pass
// that ended at the connection's shorter limit would fail at the same row every time.
const searchWordChangesTimeout = 5 * time.Minute

const searchWordChangesLease = "search-word-changes"

const (
	lockSearchWordChangesQuery    = `select pg_advisory_xact_lock(hashtext('dispatch-search-word-changes'), 0)`
	oldestSearchWordChangeQuery   = `select extract(epoch from clock_timestamp() - added_at)::float8 from search_word_changes order by id limit 1`
	newestSearchWordChangeQuery   = `select coalesce(max(id), 0) from search_word_changes`
	searchWordChangesOpenQuery    = `select exists (select from search_word_changes where id <= $1)`
	searchWordChangesTimeoutQuery = `select set_config('statement_timeout', $1, true)`
	applySearchWordChangesQuery   = `select public.search_word_changes_apply($1)`
	deleteSearchWordChangesQuery  = `delete from search_word_changes where project_key = $1`
)

// lockSearchWordChanges takes the lock of the pass. A transaction that takes the search items lock too
// takes this one first.
func lockSearchWordChanges(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, lockSearchWordChangesQuery); err != nil {
		return fmt.Errorf("take the lock of the search word changes: %w", err)
	}
	return nil
}

// TryApplySearchWordChanges is the worker's pass: where the oldest open row of search_word_changes is
// at least every old, it adds to the totals the open rows that stood there as it began, and it answers
// how many it added and how long to wait for the next pass. It takes as many transactions as the
// function's limits ask for (migration 20270102060000), and it leaves the rows that come meanwhile to
// the next pass.
//
// Each transaction tries for the lease search-word-changes (duty.TryTransactionLease) and reads the age
// under it, so several workers together make one pass every so often, and a worker that finds the
// lease held adds nothing and waits for nothing.
func (s *Store) TryApplySearchWordChanges(ctx context.Context, every time.Duration) (added int, next time.Duration, err error) {
	began, due := time.Now(), every
	for {
		taken, wait, err := s.applyDueSearchWordChanges(ctx, due)
		added += taken
		switch {
		case err != nil:
			return added, every, err
		case taken == 0 && added == 0:
			return 0, cmp.Or(wait, every), nil
		case taken == 0:
			return added, every, nil
		}
		due = time.Since(began)
	}
}

// ApplySearchWordChanges adds to the totals every open row of search_word_changes that stood there as it
// began, whatever its age. It waits for another pass and tries for no lease.
//
// It goes by the ids of the rows, and not by their age: the database's clock can stand still, or differ
// from this process's. Each transaction takes the lowest ids first and no id comes twice, so it ends. It
// fails where a transaction takes no row although one of those rows is still open.
func (s *Store) ApplySearchWordChanges(ctx context.Context) error {
	var newest int64
	if err := s.Pool.QueryRow(ctx, newestSearchWordChangeQuery).Scan(&newest); err != nil {
		return fmt.Errorf("read the newest search word change: %w", err)
	}
	for open := newest > 0; open; {
		var err error
		if open, err = s.applySearchWordChangesUpTo(ctx, newest); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applySearchWordChangesUpTo(ctx context.Context, newest int64) (open bool, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin a pass of the search word changes: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSearchWordChanges(ctx, tx); err != nil {
		return false, err
	}
	if err := tx.QueryRow(ctx, searchWordChangesOpenQuery, newest).Scan(&open); err != nil {
		return false, fmt.Errorf("read whether a search word change up to %d is open: %w", newest, err)
	}
	if !open {
		return false, nil
	}
	taken, err := applySearchWordChangesIn(ctx, tx)
	if err != nil {
		return false, err
	}
	if taken == 0 {
		return false, fmt.Errorf("a pass took no search word change, and one up to %d is still open", newest)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit a pass of the search word changes: %w", err)
	}
	return true, nil
}

func (s *Store) applyDueSearchWordChanges(ctx context.Context, due time.Duration) (taken int, wait time.Duration, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin a pass of the search word changes: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if held, err := duty.TryTransactionLease(ctx, tx, searchWordChangesLease); err != nil || !held {
		return 0, 0, err
	}
	var seconds float64
	err = tx.QueryRow(ctx, oldestSearchWordChangeQuery).Scan(&seconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the age of the oldest search word change: %w", err)
	}
	if age := time.Duration(seconds * float64(time.Second)); age < due {
		return 0, due - age, nil
	}
	if taken, err = applySearchWordChangesIn(ctx, tx); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit a pass of the search word changes: %w", err)
	}
	return taken, 0, nil
}

func applySearchWordChangesIn(ctx context.Context, tx pgx.Tx) (taken int, err error) {
	if err := lockSearchWordChanges(ctx, tx); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, searchWordChangesTimeoutQuery, strconv.FormatInt(searchWordChangesTimeout.Milliseconds(), 10)+"ms"); err != nil {
		return 0, fmt.Errorf("set the limit of the search word changes' pass: %w", err)
	}
	if err := tx.QueryRow(ctx, applySearchWordChangesQuery, SearchWordChangesBatch).Scan(&taken); err != nil {
		return 0, fmt.Errorf("add the search word changes to the totals: %w", err)
	}
	return taken, nil
}
