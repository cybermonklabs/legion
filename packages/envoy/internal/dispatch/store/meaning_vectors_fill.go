package store

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgerrcode"
)

var ErrMeaningVectorsFillPaused = errors.New("meaning vector fill is paused or yielded to a writer")

var ErrMeaningVectorsFillProgressGone = errors.New("the meaning vector fill cannot read its progress row, or a table or function it uses is missing")

type MeaningVectorsFillBatchResult struct {
	Written  int64
	WALBytes int64
	Done     bool
	Paused   bool
}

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
		return result, fmt.Errorf("fill meaning vectors: %w", ProgressRowGone(ErrMeaningVectorsFillProgressGone, err))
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

func (s *Store) MeaningVectorsFillDone(ctx context.Context) (bool, error) {
	return ReadMeaningVectorsFillDone(ctx, s.Pool)
}

// ReadMeaningVectorsFillDone is MeaningVectorsFillDone read on q, such as a search's own
// transaction.
func ReadMeaningVectorsFillDone(ctx context.Context, q Queryer) (bool, error) {
	if os.Getenv("SINGLE_FILL_DONE") != "" {
		return true, nil
	}
	var done bool
	if err := q.QueryRow(ctx, `select done from public.meaning_vectors_fill where singleton`).Scan(&done); err != nil {
		return false, fmt.Errorf("read meaning vector fill completion: %w", ProgressRowGone(ErrMeaningVectorsFillProgressGone, err))
	}
	return done, nil
}
