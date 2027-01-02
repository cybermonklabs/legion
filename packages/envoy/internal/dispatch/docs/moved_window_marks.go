package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const movedWindowsGroup = 32

// movedWindowsWait is how long the mark of one group waits for the posts' owners. The ticks of the block
// index run on the same goroutine, so a write that keeps one of those owners may hold them up no longer.
const movedWindowsWait = time.Minute

const movedWindowsNext = `
	select r.windows_cursor::text,
	       array(
	         select c.id::text from comments c
	         where c.id > r.windows_cursor and c.moved and c.issue_key is not null and c.deleted_at is null
	         order by c.id limit $1
	       )
	from moved_posts_copy r
	where r.done and r.windows_cursor is not null
	  and not exists (select from embedding_queue where not dead)
	  and (select count(*) from (select from comment_block_state where windows_owed_at is not null limit $1) waiting) < $1`

const movedWindowsOwed = `
	with owed as (
	  update comment_block_state s set windows_owed_at = now()
	  from comments c
	  where s.comment_id = any($1::uuid[]) and s.windows_owed_at is null
	    and c.id = s.comment_id and c.deleted_at is null
	    and not exists (select from embedding_window_states w where w.kind = 'comment_block' and w.owner_key = 'comment/' || c.id::text)
	)
	update moved_posts_copy set windows_cursor = $2::uuid where windows_cursor = $3::uuid`

// movedWindows is one group of the copied posts that are to owe their windows, as it was read.
type movedWindows struct {
	after string
	posts []string
}

func (s *Service) oweMovedWindows(ctx context.Context) (owed int, err error) {
	var next movedWindows
	err = s.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "moved-windows", Wait: movedWindowsWait,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if next, err = nextMovedWindows(ctx, tx); err != nil {
				return err
			}
			return refs.LockCommentOwners(ctx, tx, next.posts)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error { return next.owe(ctx, tx) },
	})
	if err != nil {
		return 0, err
	}
	return len(next.posts), nil
}

func nextMovedWindows(ctx context.Context, tx pgx.Tx) (movedWindows, error) {
	var next movedWindows
	err := tx.QueryRow(ctx, movedWindowsNext, movedWindowsGroup).Scan(&next.after, &next.posts)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return movedWindows{}, fmt.Errorf("list the next copied posts to owe their windows: %w", err)
	}
	return next, nil
}

func (m movedWindows) owe(ctx context.Context, tx pgx.Tx) error {
	if m.after == "" {
		return nil
	}
	var reached *string
	if len(m.posts) == movedWindowsGroup {
		reached = &m.posts[len(m.posts)-1]
	}
	if _, err := tx.Exec(ctx, movedWindowsOwed, m.posts, reached, m.after); err != nil {
		return fmt.Errorf("mark %d copied posts owed their windows: %w", len(m.posts), err)
	}
	return nil
}
