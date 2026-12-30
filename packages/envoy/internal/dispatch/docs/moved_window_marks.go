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

const movedWindowsNext = `
	select r.windows_cursor::text,
	       array(
	         select c.id::text from comments c
	         where c.id > r.windows_cursor and c.moved and c.issue_key is not null and c.deleted_at is null
	         order by c.id limit $1
	       )
	from moved_posts_copy r
	where r.done and r.windows_cursor is not null
	  and exists (select from search_upkeep_state where activated_at is not null)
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

func (s *Service) oweMovedWindows(ctx context.Context) (owed int, err error) {
	err = store.InMovedPostsBatch(ctx, s.store.Pool, "the marks of the copied posts owed their windows", func(tx pgx.Tx) error {
		owed, err = oweMovedWindowsOf(ctx, tx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return owed, nil
}

func oweMovedWindowsOf(ctx context.Context, tx pgx.Tx) (int, error) {
	var after string
	var posts []string
	switch err := tx.QueryRow(ctx, movedWindowsNext, movedWindowsGroup).Scan(&after, &posts); {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("list the next copied posts to owe their windows: %w", err)
	}
	if err := refs.LockCommentOwnersWithin(ctx, tx, posts, store.MovedPostsLockBound); err != nil {
		return 0, err
	}
	var reached *string
	if len(posts) == movedWindowsGroup {
		reached = &posts[len(posts)-1]
	}
	if _, err := tx.Exec(ctx, movedWindowsOwed, posts, reached, after); err != nil {
		return 0, fmt.Errorf("mark %d copied posts owed their windows: %w", len(posts), err)
	}
	return len(posts), nil
}

// MovedPostsLease names the lease the moved posts' tick runs under (ReconcileMovedPosts). Only
// this build runs that tick: under BlockIndexLease, a worker of the release before that served each
// period first, with a tick that never marks a copied post, could hold the marks back for a whole
// rollout. It is exported for the two-build rows, which hold it to hold the marks back.
const MovedPostsLease = "moved-posts"

func (s *Service) movedPostsTick(ctx context.Context) time.Duration {
	owed, err := s.ReconcileMovedPosts(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		s.log().Error("dispatch: moved posts could not mark copied posts owed their windows", "error", err)
	case owed > 0:
		s.log().Info("dispatch: moved posts", "windows_owed", owed)
	}
	return BlockIndexReconcileInterval
}

// ReconcileMovedPosts runs one moved posts' tick: it marks one group of the copied posts owed their
// embedding windows, while the search upkeep serves the queue and no embedding waits there, and
// answers how many it marked (oweMovedWindows). It never hurries the next tick: a group it marked is
// windowed and embedded before it marks another.
func (s *Service) ReconcileMovedPosts(ctx context.Context) (int, error) {
	return s.oweMovedWindows(ctx)
}
