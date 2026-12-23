-- 20261223091213_comment_send_request_keys_copy.up.sql
--
-- The copy of message_send_request_keys to comment_send_request_keys: each moved post's Send
-- request key becomes its comment's, so a Send repeated under the same key on release 1 answers the
-- first post. message_send_request_keys holds no foreign key to messages, so a key that names no
-- message, and so no comment, is no row of the pair. A key of a moved post's comment that the
-- message side no longer holds is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a key that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on comment_send_request_keys and each source row lock.
-- Half a second, shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a
-- lock timeout (55P03), which the runner retries within its budget (internal/pgmigrate/doc.go). The
-- release before this one reads no comment's Send request key.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into comment_send_request_keys as c (comment_id, send_request_key)
select s.message_id, s.send_request_key
from message_send_request_keys s
join comments k on k.id = s.message_id
for share of s
on conflict (comment_id) do update set send_request_key = excluded.send_request_key
where c.send_request_key is distinct from excluded.send_request_key;

delete from comment_send_request_keys c
using messages m
where m.id = c.comment_id
  and not exists (select from message_send_request_keys k where k.message_id = c.comment_id);
