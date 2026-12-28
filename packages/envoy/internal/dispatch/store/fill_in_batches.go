package store

import (
	"context"
	"fmt"
	"log/slog"
)

func (s *Store) fillInBatches(ctx context.Context, function string, size int, what, unit, total string) (int64, error) {
	query := `select ` + function + `($1)`
	finished := "dispatch: " + what + " fill finished"
	committed := "dispatch: " + what + " fill committed a batch"
	deadlocked := "dispatch: " + what + " fill batch was ended by a deadlock with a writer, running the batch again"
	var counted, batches int64
	for {
		var taken int64
		err := s.Pool.QueryRow(ctx, query, size).Scan(&taken)
		if isDeadlock(err) {
			slog.Info(deadlocked, "batches", batches)
			continue
		}
		if err != nil {
			return counted, fmt.Errorf("fill a batch of %s: %w", what, err)
		}
		if taken == 0 {
			if batches > 0 {
				slog.Info(finished, unit, counted, "batches", batches)
			}
			return counted, nil
		}
		counted += taken
		batches++
		slog.Info(committed, unit, taken, total, counted, "batches", batches)
	}
}
