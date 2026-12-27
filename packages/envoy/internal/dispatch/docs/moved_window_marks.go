package docs

import (
	"context"
	"fmt"
)

const movedWindowsGroup = 32

const movedWindowsOwed = `
	with record as (
	  select windows_cursor from moved_posts_copy
	  where done and windows_cursor is not null
	    and not exists (select from embeddings where embedded_hash is distinct from content_hash and not dead)
	    and (select count(*) from (select from comment_block_state where windows_owed_at is not null limit $1) waiting) < $1
	  for update
	),
	posts as materialized (
	  select p.id from record r cross join lateral (
	    select c.id from comments c
	    where c.id > r.windows_cursor and c.moved and c.issue_key is not null and c.deleted_at is null
	    order by c.id limit $1
	  ) p
	),
	owed as (
	  update comment_block_state s set windows_owed_at = now()
	  from posts p where s.comment_id = p.id and s.windows_owed_at is null
	    and not exists (select from embedding_window_states w where w.kind = 'comment_block' and w.owner_key = 'comment/' || p.id::text)
	),
	reached as (
	  update moved_posts_copy
	  set windows_cursor = case when (select count(*) from posts) = $1 then (select p.id from posts p order by p.id desc limit 1) end
	  where exists (select from record)
	)
	select count(*) from posts`

func (s *Service) oweMovedWindows(ctx context.Context) (int, error) {
	var owed int
	if err := s.store.Pool.QueryRow(ctx, movedWindowsOwed, movedWindowsGroup).Scan(&owed); err != nil {
		return 0, fmt.Errorf("mark a group of the copied posts owed their windows: %w", err)
	}
	return owed, nil
}
