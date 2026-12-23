-- 20261223091221_block_grammar_owed_copy.up.sql
--
-- The copy of a moved post's mark within block_grammar_owed: each ('message', id) row of a message
-- on an issue gives the ('comment', id) row with its enqueued_at, so the comment owes the block
-- grammar pass exactly while its message does, and whichever build's drain settles it first settles
-- the other through the queue's mirror. A post with no issue owes no mark on the message side, whose
-- insert triggers queue only a message on an issue. A ('comment', id) row of a moved post on an
-- issue whose message row a settle deleted before the queue's mirror stood is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a mark that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on block_grammar_owed and each source row lock, which a
-- base settle of that mark waits on until this migration commits. Half a second, shorter than
-- deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout (55P03), which
-- the runner retries within its budget (internal/pgmigrate/doc.go). The release before this one
-- drains a comment's mark as any comment's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into block_grammar_owed as c (kind, id, enqueued_at)
select 'comment', q.id, q.enqueued_at
from block_grammar_owed q
join comments m on m.id = q.id and m.issue_key is not null and m.moved
where q.kind = 'message'
for share of q
on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
where c.enqueued_at is distinct from excluded.enqueued_at;

delete from block_grammar_owed c
using messages m
where c.kind = 'comment' and c.id = m.id and m.issue_key is not null
  and not exists (select from block_grammar_owed q where q.kind = 'message' and q.id = c.id);
