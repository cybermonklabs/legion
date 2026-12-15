package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrMeaningVectorsFillPaused asks the caller to retry a paused batch or one that yielded to a writer.
var ErrMeaningVectorsFillPaused = errors.New("meaning vector fill is paused or yielded to a writer")

// ErrMeaningVectorsFillProgressGone means the fill cannot read its progress row, or a table or
// function its batch (meaning_vectors_fill_batch, from 20261212052520) or its read of done uses is
// missing, meaning_vectors_owner, which the batch calls in its body, included.
var ErrMeaningVectorsFillProgressGone = errors.New("the meaning vector fill cannot read its progress row, or a table or function it uses is missing")

// MeaningVectorsFillBatchResult is the committed batch and the WAL written by the cluster while it ran.
type MeaningVectorsFillBatchResult struct {
	Written  int64
	WALBytes int64
	Done     bool
	Paused   bool
}

// FillMeaningVectorsBatch writes one bounded batch and advances its cursor in the same transaction.
func (s *Store) FillMeaningVectorsBatch(ctx context.Context) (MeaningVectorsFillBatchResult, error) {
	var start string
	if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
		return MeaningVectorsFillBatchResult{}, fmt.Errorf("read WAL before meaning vector batch: %w", err)
	}
	var result MeaningVectorsFillBatchResult
	if err := s.Pool.QueryRow(ctx, `select written, done, paused from public.meaning_vectors_fill_batch(200)`).
		Scan(&result.Written, &result.Done, &result.Paused); err != nil {
		var pgErr *pgconn.PgError
		if isLockNotAvailable(err) {
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillPaused, err)
		}
		if errors.As(err, &pgErr) && pgErr.Code == "P0002" {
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
