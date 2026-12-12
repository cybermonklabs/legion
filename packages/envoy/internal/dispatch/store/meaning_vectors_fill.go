package store

import (
	"context"
	"fmt"
)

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
		return result, fmt.Errorf("fill meaning vectors: %w", err)
	}
	if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).
		Scan(&result.WALBytes); err != nil {
		return result, fmt.Errorf("read WAL after meaning vector batch: %w", err)
	}
	return result, nil
}
