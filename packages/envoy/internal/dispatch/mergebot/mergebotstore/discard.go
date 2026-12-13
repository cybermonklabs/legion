package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DiscardStaging revokes every check that drew authority from this staging.
func (s *Store) DiscardStaging(ctx context.Context, repo string, id uuid.UUID, reason string) (bool, error) {
	if repo == "" || id == uuid.Nil || reason == "" {
		return false, errors.New("discard needs a repository, staging and reason")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var discarded, ended bool
	err = tx.QueryRow(ctx, `select discarded_at is not null,ended_at is not null from merge_bot_stagings where repo=$1 and id=$2 for update`, repo, id).Scan(&discarded, &ended)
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
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// revokeStagingTx is called with the staging row locked for update.
func revokeStagingTx(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, reason string) error {
	if _, err := tx.Exec(ctx, `update merge_bot_stagings set discarded_at=coalesce(discarded_at,clock_timestamp()),discard_reason=coalesce(discard_reason,$3) where repo=$1 and id=$2`, repo, id, reason); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update merge_bot_tree_checks set revoked_at=coalesce(revoked_at,clock_timestamp()),revoked_reason=coalesce(revoked_reason,$3),conclusion='failure',reconcile_active=true,reconciled_at=null where repo=$1 and staging=$2 and verdict in ('head_tested','tested_tree')`, repo, id, reason)
	return err
}
