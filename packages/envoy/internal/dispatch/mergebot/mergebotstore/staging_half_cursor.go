package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type halfCursor struct {
	at      *time.Time
	id      *uuid.UUID
	ordinal *int
}

// readHalfCursor reads the repository's place in the walk of pending halves from its staging
// claim's row of merge_bot_marks.
func (s *Store) readHalfCursor(ctx context.Context, repo string) (halfCursor, error) {
	var cursor halfCursor
	err := s.pool.QueryRow(ctx, `select half_cursor_at,half_cursor_id,half_cursor_ordinal from merge_bot_marks where repo=$1 and kind='staging_claim'`, repo).Scan(&cursor.at, &cursor.id, &cursor.ordinal)
	if errors.Is(err, pgx.ErrNoRows) {
		return cursor, nil
	}
	return cursor, err
}

// saveHalfCursor moves the cursor from before to after on merge_bot_marks, and the same statement
// copies a move it makes to merge_bot_staging_claims, which the release before this one reads.
func (s *Store) saveHalfCursor(ctx context.Context, repo string, before, after halfCursor) error {
	_, err := s.pool.Exec(ctx, `with saved as (
 insert into merge_bot_marks(repo,kind,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal) values($1,'staging_claim',now(),$2,$3,$4)
 on conflict(repo,kind) do update set half_cursor_at=excluded.half_cursor_at,half_cursor_id=excluded.half_cursor_id,half_cursor_ordinal=excluded.half_cursor_ordinal
 where merge_bot_marks.half_cursor_at is not distinct from $5::timestamptz
 and merge_bot_marks.half_cursor_id is not distinct from $6::uuid
 and merge_bot_marks.half_cursor_ordinal is not distinct from $7::int
 returning claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal
)
insert into merge_bot_staging_claims(repo,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal)
select $1,claimed_at,half_cursor_at,half_cursor_id,half_cursor_ordinal from saved
 on conflict(repo) do update set half_cursor_at=excluded.half_cursor_at,half_cursor_id=excluded.half_cursor_id,half_cursor_ordinal=excluded.half_cursor_ordinal`,
		repo, after.at, after.id, after.ordinal, before.at, before.id, before.ordinal)
	return err
}
