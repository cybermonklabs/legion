-- 20261223091210_post_body_history_copy.up.sql
--
-- The copy of each moved post's earlier bodies within post_body_history: each message_id row gives
-- the comment_id row of the same version, its body, edited_by and edited_at, so release 1's texts
-- arm finds the body of each revision it records and a reader of the comment's history reads the
-- message's. The table has no unique key, so a version is written where its comment row is missing
-- (`where not exists`), paired by the post's id and the columns that date and attribute it
-- (edited_at, edited_by); each row takes its own serial id. Nothing writes a history row of a post
-- away on either side, so the copy deletes none.
--
-- It runs under the mirroring guard and reads its source rows `for share`, as the copy of messages
-- does (20261223091200, whose header says why). The statement takes ROW EXCLUSIVE on
-- post_body_history and each source row lock. Half a second, shorter than deadlock_timeout, makes a
-- lock cycle with a base transaction end as a lock timeout (55P03), which the runner retries within
-- its budget (internal/pgmigrate/doc.go). The release before this one reads a comment's history only
-- for its own comments.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into post_body_history (comment_id, body, edited_by, edited_at)
select h.message_id, h.body, h.edited_by, h.edited_at
from post_body_history h
where h.message_id is not null
  and not exists (select from post_body_history c
                  where c.comment_id = h.message_id and c.edited_at = h.edited_at and c.edited_by = h.edited_by)
for share of h;
