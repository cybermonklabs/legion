package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
)

// ErrMeaningVectorsFillPaused asks the caller to retry a paused batch or one that yielded to a writer.
var ErrMeaningVectorsFillPaused = errors.New("meaning vector fill is paused or yielded to a writer")

// ErrMeaningVectorsFillProgressGone is the meaning vector fill's sentinel: the fill's progress row
// gone, or a table or function a statement uses missing, on its read of done
// (MeaningVectorsFillDone) and its batch (FillMeaningVectorsBatch), and the fill then stops for
// good (api's progressRowGone). The batch is one call of meaning_vectors_fill_batch, from migration
// 20261212052520, so any table or function missing in its body answers with it too:
// meaning_vectors_owner, which it calls, and the tables those two read. Its P0002 (the progress
// row gone under its `select into strict`) answers with it as well. A lock it cannot take answers
// ErrMeaningVectorsFillPaused, and any other failure is logged and tried again after the fill's
// retry, one minute.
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
		state := ReadSQLState(err)
		if state.Is(pgerrcode.LockNotAvailable) {
			return result, fmt.Errorf("%w: %w", ErrMeaningVectorsFillPaused, err)
		}
		if state.Is(pgerrcode.NoDataFound) {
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
	return ReadMeaningVectorsFillDone(ctx, s.Pool)
}

// ReadMeaningVectorsFillDone is MeaningVectorsFillDone read on q, such as a search's own
// transaction.
func ReadMeaningVectorsFillDone(ctx context.Context, q Queryer) (bool, error) {
	var done bool
	if err := q.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return false, fmt.Errorf("read meaning vector fill completion: %w", progressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return done, nil
}
