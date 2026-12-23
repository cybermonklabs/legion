-- 20261223091211_going_request_posts_copy.up.sql
--
-- The copy of each going request's moved post within going_request_posts: each message_id row gives
-- the comment_id row of the same request and post. The table has no unique key, so a pair is
-- written where its comment row is missing (`where not exists`), paired by the request and the
-- post. Nothing writes a request's post away on either side but the cascade of its request, which
-- takes both rows, so the copy deletes none.
--
-- It runs under the mirroring guard and reads its source rows `for share`, as the copy of messages
-- does (20261223091200, whose header says why). The statement takes ROW EXCLUSIVE on
-- going_request_posts and each source row lock. Half a second, shorter than deadlock_timeout, makes
-- a lock cycle with a base transaction end as a lock timeout (55P03), which the runner retries
-- within its budget (internal/pgmigrate/doc.go). The release before this one reads a request's
-- comment rows as it reads any comment it posted.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into going_request_posts (request_id, comment_id)
select g.request_id, g.message_id
from going_request_posts g
where g.message_id is not null
  and not exists (select from going_request_posts c where c.request_id = g.request_id and c.comment_id = g.message_id)
for share of g;
