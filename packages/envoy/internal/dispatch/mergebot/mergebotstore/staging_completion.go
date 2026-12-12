package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RecordStagingCompletion preserves the first database-time observation of the
// selected attempt's completion. A stale push/run cannot stamp another attempt.
func (s *Store) RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("completion observation needs a selected run")
	}
	return s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set completed_at=now() where repo=$1 and staging=$2 and n=$3 and run=$4 and sent_at is not null and completed_at is null`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}
