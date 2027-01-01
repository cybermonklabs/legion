package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// PauseLanding makes the staging in flight end stalled, and not not_ready, when its landing is
// discarded: its members then wait the cooldown of a stalled staging before the same heads are
// tested again. The pause is stored before the landing fails, so a rollback that a later step ends
// keeps it.
func (s *Store) PauseLanding(ctx context.Context, repo string, id uuid.UUID, reason string) error {
	return inTx(ctx, s.beginFenced, func(tx pgx.Tx) error {
		cooldown, err := nextStagingCooldownCount(ctx, tx, repo, id)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update merge_bot_stagings set cooldown_count=$3,unknown_reason=$4 where repo=$1 and id=$2 and ended_at is null`, repo, id, cooldown, reason)
		if err == nil && tag.RowsAffected() != 1 {
			err = errors.New("landing is no longer in flight")
		}
		return err
	})
}

func (s *Store) DiscardStaging(ctx context.Context, repo string, id uuid.UUID, reason string) (bool, error) {
	if repo == "" || id == uuid.Nil || reason == "" {
		return false, errors.New("discard needs a repository, staging and reason")
	}
	tx, err := s.beginFenced(ctx)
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
	if _, err := tx.Exec(ctx, `update merge_bot_stagings s set ended_at=coalesce(ended_at,clock_timestamp()),
		verdict=case when ended_at is null and unknown_reason<>'' then 'stalled' else 'not_ready' end,
		told_members=case when ended_at is null and unknown_reason<>'' then array(
			select l.number::int from merge_bot_staging_left l where (l.repo,l.staging)=(s.repo,s.id)
			union select (l->>'number')::int from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
				where (a.repo,a.staging)=(s.repo,s.id) and a.confirmed_at is not null) else told_members end
		where repo=$1 and id=$2`, repo, id); err != nil {
		return false, err
	}
	if err := appendDiscardedMainIntent(ctx, tx, `from merge_bot_stagings s`, `s.repo=$1 and s.id=$2`, repo, id); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func revokeStagingTx(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, reason string) error {
	_, err := tx.Exec(ctx, `update merge_bot_stagings set discarded_at=coalesce(discarded_at,clock_timestamp()),discard_reason=coalesce(discard_reason,$3) where repo=$1 and id=$2`, repo, id, reason)
	return err
}
