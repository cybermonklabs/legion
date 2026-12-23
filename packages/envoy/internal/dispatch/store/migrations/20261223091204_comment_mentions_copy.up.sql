-- 20261223091204_comment_mentions_copy.up.sql
--
-- The copy of each targeted message's target to the mention of its comment, the messages to
-- comment_mentions pair of storetest.MovedPairs: a message with a target and an attempt gives its
-- comment the mention of that target, with the mode of its first attempt and, for a session, the
-- session it names; added_at stays null, a mention written with its comment. An answer, which the
-- base stores with its parent's target and no attempt, takes none. The pair holds the mention of
-- the message's own target alone, which the message holds for as long as the mention stands (a
-- target never changes, and the base deletes no attempt), so the copy deletes none: every other
-- mention of the comment, as a moved reply's of this release, is the comment's own.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a mention that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statement takes ROW EXCLUSIVE on comment_mentions and each source row lock on messages.
-- Half a second, shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a
-- lock timeout (55P03), which the runner retries within its budget (internal/pgmigrate/doc.go). The
-- release before this one reads no mention of a post it stored as a message.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into comment_mentions as c (comment_id, target, delivery, resolved_session_id)
select m.id, m.target, f.delivery, case when m.target like 'session:%' then substring(m.target from 9) end
from messages m
cross join lateral (select d.delivery from message_deliveries d where d.message_id = m.id order by d.attempt limit 1) f
where m.target is not null
for share of m
on conflict (comment_id, target) do update
  set delivery = excluded.delivery, resolved_session_id = coalesce(excluded.resolved_session_id, c.resolved_session_id)
  where (c.delivery, c.resolved_session_id)
        is distinct from (excluded.delivery, coalesce(excluded.resolved_session_id, c.resolved_session_id));
