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
//
// A batch takes its rows in key order, and a writer of a serving process can take two of them in
// another order in one statement, as refs.CommentWrite's update of comments takes its rows in its
// plan's order. Where each then waits on the other, Postgres ends one (SQLSTATE 40P01), and where
// it ends the batch, which rolled back whole with its cursor, the fill runs it again, as
// FillVersionCounts does: it then waits on the rows the writer holds and passes them once the
// writer ends. Each such retry follows a writer that went on holding the rows of the cycle, so the
// fill ends.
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
