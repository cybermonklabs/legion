package store

import (
	"context"
	"fmt"
	"log/slog"
)

// fillInBatches runs function, the SQL function of a fill's migration that does one batch of it,
// with size, one statement and so one short transaction each, until a batch answers that it took
// nothing, and answers how many rows the batches took in all. A fill already finished takes
// nothing at once and logs nothing. what names what the fill writes, in the error and the log
// lines it writes; unit is the key of a log line's count of the rows a batch took, and total the
// key of its running sum.
func (s *Store) fillInBatches(ctx context.Context, function string, size int, what, unit, total string) (int64, error) {
	query := `select ` + function + `($1)`
	finished := "dispatch: " + what + " fill finished"
	committed := "dispatch: " + what + " fill committed a batch"
	var counted, batches int64
	for {
		var taken int64
		if err := s.Pool.QueryRow(ctx, query, size).Scan(&taken); err != nil {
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
