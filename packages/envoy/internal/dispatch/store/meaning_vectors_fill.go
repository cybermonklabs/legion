package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrMeaningVectorsFillPaused asks the caller to retry a paused batch or one that yielded to a writer.
var ErrMeaningVectorsFillPaused = errors.New("meaning vector fill is paused or yielded to a writer")

// ErrMeaningVectorsFillProgressGone means the fill cannot read its progress row.
var ErrMeaningVectorsFillProgressGone = errors.New("meaning vector fill progress is missing")

// ErrMeaningVectorsFillBatchPassedBound is a batch PostgreSQL ended at its statement_timeout
// (MeaningVectorsFillStatementBound, SQLSTATE 57014): it rolled back, and the caller sends a
// smaller one.
var ErrMeaningVectorsFillBatchPassedBound = errors.New("a meaning vector fill batch passed its statement bound and rolled back")

// MeaningVectorsFillStatementBound is the statement_timeout of a fill batch: the queue's statement
// bound (embedqueue.statementBound). The batch holds each owner's key exclusively until it ends,
// and every writer of that owner waits for it before its transaction begins, so the bound is that
// wait's bound too.
const MeaningVectorsFillStatementBound = 3500 * time.Millisecond

// meaningVectorsFillBounds sets a batch's bounds for its implicit transaction alone: $1
// milliseconds of statement_timeout, and a lock_timeout of 1 ms, so the batch's insert does not
// wait for a row an owner repair or a writer holds, nor for a partition an attach holds, and yields
// instead.
const meaningVectorsFillBounds = `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true)`

// MeaningVectorsFillBatchResult is the committed batch and the WAL written by the cluster while it ran.
type MeaningVectorsFillBatchResult struct {
	Written  int64
	WALBytes int64
	Done     bool
	Paused   bool
}

// FillMeaningVectorsBatch writes one batch of at most size sources and advances its cursor in the
// same statement, under meaningVectorsFillBounds. A batch that meets an owner's key a writer
// holds, a row or partition its lock_timeout ends the wait for, or its progress row held, yields
// with ErrMeaningVectorsFillPaused and logs MeaningVectorOwnerBusy; one PostgreSQL ended at
// MeaningVectorsFillStatementBound answers ErrMeaningVectorsFillBatchPassedBound.
func (s *Store) FillMeaningVectorsBatch(ctx context.Context, size int) (MeaningVectorsFillBatchResult, error) {
	var start string
	if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return MeaningVectorsFillBatchResult{}, fmt.Errorf("read WAL before meaning vector batch: %w", err)
	}
	var result MeaningVectorsFillBatchResult
	batch := &pgx.Batch{}
	batch.Queue(meaningVectorsFillBounds, strconv.FormatInt(StatementTimeout(MeaningVectorsFillStatementBound).Milliseconds(), 10))
	batch.Queue(`select written, done, paused from public.meaning_vectors_fill_batch($1)`, size).QueryRow(func(row pgx.Row) error {
		return row.Scan(&result.Written, &result.Done, &result.Paused)
	})
	if err := s.Pool.SendBatch(ctx, batch).Close(); err != nil {
		var pgErr *pgconn.PgError
		switch {
		case IsLockNotAvailable(err):
			var owner string
			if errors.As(err, &pgErr) {
				owner = pgErr.Detail
			}
			slog.Info(MeaningVectorOwnerBusy, "site", "fill", "owner", owner, "error", err)
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillPaused, err)
		case errors.As(err, &pgErr) && pgErr.Code == "57014" && ctx.Err() == nil:
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillBatchPassedBound, err)
		case errors.As(err, &pgErr) && pgErr.Code == "P0002":
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillProgressGone, err)
		}
		return result, fmt.Errorf("fill meaning vectors: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	if result.Paused && !result.Done {
		return result, ErrMeaningVectorsFillPaused
	}
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).
		Scan(&result.WALBytes); err != nil {
		return result, fmt.Errorf("read WAL after meaning vector batch: %w", err)
	}
	return result, nil
}

// MeaningVectorsFillDone reads completion without taking the fill lease.
func (s *Store) MeaningVectorsFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return false, fmt.Errorf("read meaning vector fill completion: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return done, nil
}
