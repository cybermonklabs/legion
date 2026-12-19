package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type halfCursor struct {
	at      *time.Time
	id      *uuid.UUID
	ordinal *int
}

func (s *Store) readHalfCursor(ctx context.Context, repo string) (halfCursor, error) {
	var cursor halfCursor
	err := s.pool.QueryRow(ctx, `select half_cursor_at,half_cursor_id,half_cursor_ordinal from merge_bot_staging_claims where repo=$1`, repo).Scan(&cursor.at, &cursor.id, &cursor.ordinal)
	if errors.Is(err, pgx.ErrNoRows) {
		return cursor, nil
	}
	return cursor, err
}

// saveHalfCursor moves the repository's half cursor from before to after, under the repository's
// staging claim key held before its transaction, as ClaimStagingStep writes the same row.
func (s *Store) saveHalfCursor(ctx context.Context, repo string, before, after halfCursor) error {
	return s.pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{store.HoldKeys(stagingClaimKey(repo))}, func(tx pgx.Tx) error {
		_, err := store.TryWrite(ctx, tx, `insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal) values($1,now(),$2,$3,$4)
 on conflict(repo) do update set half_cursor_at=excluded.half_cursor_at,half_cursor_id=excluded.half_cursor_id,half_cursor_ordinal=excluded.half_cursor_ordinal
 where merge_bot_staging_claims.half_cursor_at is not distinct from $5::timestamptz
 and merge_bot_staging_claims.half_cursor_id is not distinct from $6::uuid
 and merge_bot_staging_claims.half_cursor_ordinal is not distinct from $7::int`, repo, after.at, after.id, after.ordinal, before.at, before.id, before.ordinal)
		return err
	})
}
