package docs

import (
	"context"
	"fmt"
)

// movedWindowsGroup is the most copied posts one moved posts' tick marks owed their embedding
// windows. A post holds about two windows, so a group's fit in one call of the embedder
// (embed.Limits.MaxBatchTexts, 96).
const movedWindowsGroup = 32

// movedWindowsOwed marks the next group of the copied posts owed its embedding windows, past the
// last post the record of the copy says a group reached, and answers how many posts it took: none
// before the copy is done, once every post has been reached, while an embedding waits, or while a
// group of comments waits for its windows. $1 is the group's size.
//
// The mark is what the block-index tick's window arm lists a comment by, so an old post is
// windowed and embedded as any comment is. A post of a direct conversation, which stands on no
// issue, has no window, and a deleted one has no text. A post whose windows were written since, as
// those of one carried during the roll are, owes none until its text changes, which marks it.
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

// oweMovedWindows is the moved posts' tick's windows arm. The copy carries no window of a message,
// since those cover the message's blocks, and marks no post owed any, so this arm marks the copied
// posts a group at a time (movedWindowsOwed). The embedding queue takes the row that has waited
// longest, and the window arm takes the owed comments by id, so tens of thousands of old posts
// marked at once would hold back each issue, document and comment written after them for as long
// as the queue took to embed them all. An old post's windows are waited for by nobody: it is found
// by its words, and its windows only refine where it ranks.
//
// So a group is marked only while no embedding waits, claimed and retried ones among them, and
// fewer comments than a group wait for windows: text written now waits behind one group at most.
// A comment whose windows fail each time stays owed, and fewer than a group of those hold nothing
// back. A deployment with no embedder never empties the queue, so its old posts stay unmarked
// until it has one.
func (s *Service) oweMovedWindows(ctx context.Context) (int, error) {
	var owed int
	if err := s.store.Pool.QueryRow(ctx, movedWindowsOwed, movedWindowsGroup).Scan(&owed); err != nil {
		return 0, fmt.Errorf("mark a group of the copied posts owed their windows: %w", err)
	}
	return owed, nil
}
