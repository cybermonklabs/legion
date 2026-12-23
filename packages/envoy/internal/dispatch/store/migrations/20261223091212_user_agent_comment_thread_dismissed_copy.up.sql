-- 20261223091212_user_agent_comment_thread_dismissed_copy.up.sql
--
-- The copy of user_agent_thread_dismissed to user_agent_comment_thread_dismissed: each person's
-- dismissal of a moved direct thread becomes the dismissal of its comment, with dismissed_at, so
-- the Inbox of release 1 hides the thread the person dismissed. A dismissal of a moved post's
-- comment that the message side no longer holds is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a dismissal that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on user_agent_comment_thread_dismissed and each source
-- row lock. Half a second, shorter than deadlock_timeout, makes a lock cycle with a base
-- transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads no comment thread's dismissal.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into user_agent_comment_thread_dismissed as c (comment_id, login, dismissed_at)
select d.message_id, d.login, d.dismissed_at
from user_agent_thread_dismissed d
for share of d
on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
where c.dismissed_at is distinct from excluded.dismissed_at;

delete from user_agent_comment_thread_dismissed c
using messages m
where m.id = c.comment_id
  and not exists (select from user_agent_thread_dismissed d where d.message_id = c.comment_id and d.login = c.login);
