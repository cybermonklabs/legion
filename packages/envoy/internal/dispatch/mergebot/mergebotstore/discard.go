package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DiscardStaging revokes staging id for reason and ends it not_ready where it is in flight,
// holding the repository's staging key and the staging's row from before its transaction begins
// (stagingRowHold). It answers whether it changed the staging.
func (s *Store) DiscardStaging(ctx context.Context, repo string, id uuid.UUID, reason string) (bool, error) {
	if repo == "" || id == uuid.Nil || reason == "" {
		return false, errors.New("discard needs a repository, staging and reason")
	}
	return s.runStaging(ctx, stagingRowHold(repo, id), func(tx pgx.Tx) (bool, error) {
		var discarded, ended bool
		err := tx.QueryRow(ctx, `select discarded_at is not null,ended_at is not null from merge_bot_stagings where repo=$1 and id=$2 for update`, repo, id).Scan(&discarded, &ended)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if discarded && ended {
			return false, nil
		}
		if err := revokeStagingTx(ctx, tx, repo, id, reason); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `update merge_bot_stagings set ended_at=coalesce(ended_at,clock_timestamp()),verdict='not_ready' where repo=$1 and id=$2`, repo, id); err != nil {
			return false, err
		}
		return true, nil
	})
}

// revokeStagingTx is called with the staging row locked for update.
func revokeStagingTx(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, reason string) error {
	_, err := tx.Exec(ctx, `update merge_bot_stagings set discarded_at=coalesce(discarded_at,clock_timestamp()),discard_reason=coalesce(discard_reason,$3) where repo=$1 and id=$2`, repo, id, reason)
	return err
}
