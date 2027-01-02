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

const (
	movedWindowsGroup   = 32
	movedWindowsGroups  = 5
	movedWindowsWaiting = 480
)

// MovedPostsTick is what one moved posts' tick did (ReconcileMovedPosts): WindowsOwed is how many
// copied posts it marked owed their windows, and Wait how long the loop waits before the next tick,
// blockIndexStep while posts are left to mark and BlockIndexReconcileInterval once none is, while a
// newly written text has waited for over a minute, and after an error.
type MovedPostsTick struct {
	WindowsOwed int
	Wait        time.Duration
}

type movedGroup struct {
	marked []string
	wait   time.Duration
}

const movedWindowsNext = `
	with waits as materialized (
	  select exists (
	    select from unnest(array['issue', 'document_block', 'comment_block', 'message_block', 'ask_part']) kinds(kind)
	    cross join lateral (
	      select from embedding_queue q
	      where q.kind = kinds.kind and not q.dead and q.text_snapshot ~ '[^[:space:]]'
	        and q.pending_since < now() - interval '1 minute'
	        and not coalesce((
	          select c.moved and coalesce(c.edited_at, c.created_at) < q.pending_since - interval '1 hour' from comments c
	          where c.id = case when q.kind = 'comment_block' then split_part(split_part(q.id, '/', 2), '#', 1)::uuid end
	        ), false)
	      order by q.pending_since limit 1
	    ) oldest
	  ) as late,
	  (
	    select count(*) from (
	      (select 1 from comment_block_state where windows_owed_at is not null limit $2)
	      union all
	      (select 1 from embedding_queue
	       where kind = 'comment_block' and not dead and text_snapshot ~ '[^[:space:]]'
	       order by pending_since limit $2)
	    ) waiting
	  ) >= $2 as filled
	)
	select r.windows_cursor::text, waits.late, waits.filled,
	       case when not waits.late and not waits.filled then array(
	         select c.id::text from comments c
	         where c.id > r.windows_cursor and c.moved and c.issue_key is not null and c.deleted_at is null
	         order by c.id limit $1
	       ) end
	from moved_posts_copy r cross join waits
	where r.done and r.windows_cursor is not null`

const movedWindowsOwed = `
	with owed as (
	  update comment_block_state s set windows_owed_at = now()
	  from comments c
	  where s.comment_id = any($1::uuid[]) and s.windows_owed_at is null
	    and c.id = s.comment_id and c.deleted_at is null
	    and not exists (select from embedding_window_states w where w.kind = 'comment_block' and w.owner_key = 'comment/' || c.id::text)
	  returning s.comment_id
	), reached as (
	  update moved_posts_copy set windows_cursor = $2::uuid where windows_cursor = $3::uuid
	)
	select comment_id::text from owed order by comment_id`

func (s *Service) windowMovedPosts(ctx context.Context) (MovedPostsTick, error) {
	tick := MovedPostsTick{Wait: blockIndexStep}
	for range movedWindowsGroups {
		group, err := s.oweMovedWindows(ctx)
		if err != nil {
			tick.Wait = BlockIndexReconcileInterval
			return tick, err
		}
		tick.WindowsOwed += len(group.marked)
		for _, post := range group.marked {
			_, err := s.windowItem(ctx, refs.ItemComment, post)
			if ctx.Err() != nil {
				return tick, ctx.Err()
			}
			if err != nil {
				s.log().Error("dispatch: moved posts left a copied post owed its windows", "id", post, "error", err)
			}
		}
		if group.wait > 0 {
			tick.Wait = group.wait
			break
		}
	}
	return tick, nil
}

func (s *Service) oweMovedWindows(ctx context.Context) (group movedGroup, err error) {
	err = store.InMovedPostsBatch(ctx, s.store.Pool, "the marks of the copied posts owed their windows", func(tx pgx.Tx) error {
		group, err = oweMovedWindowsOf(ctx, tx)
		return err
	})
	if err != nil {
		return movedGroup{}, err
	}
	return group, nil
}

func oweMovedWindowsOf(ctx context.Context, tx pgx.Tx) (movedGroup, error) {
	var after string
	var late, filled bool
	var posts []string
	switch err := tx.QueryRow(ctx, movedWindowsNext, movedWindowsGroup, movedWindowsWaiting).Scan(&after, &late, &filled, &posts); {
	case errors.Is(err, pgx.ErrNoRows):
		return movedGroup{wait: BlockIndexReconcileInterval}, nil
	case err != nil:
		return movedGroup{}, fmt.Errorf("list the next copied posts to owe their windows: %w", err)
	case late:
		return movedGroup{wait: BlockIndexReconcileInterval}, nil
	case filled:
		return movedGroup{wait: blockIndexStep}, nil
	}
	if err := refs.LockCommentOwnersWithin(ctx, tx, posts, store.MovedPostsLockBound); err != nil {
		return movedGroup{}, err
	}
	var group movedGroup
	var reached *string
	if len(posts) == movedWindowsGroup {
		reached = &posts[len(posts)-1]
	} else {
		group.wait = BlockIndexReconcileInterval
	}
	rows, err := tx.Query(ctx, movedWindowsOwed, posts, reached, after)
	if err == nil {
		group.marked, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return movedGroup{}, fmt.Errorf("mark %d copied posts owed their windows: %w", len(posts), err)
	}
	return group, nil
}
