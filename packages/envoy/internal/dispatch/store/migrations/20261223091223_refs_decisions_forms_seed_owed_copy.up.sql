-- 20261223091223_refs_decisions_forms_seed_owed_copy.up.sql
--
-- The copy of a moved post's mark within refs_decisions_forms_seed_owed: each ('message', id) row of
-- a message on an issue gives the ('comment', id) row with its enqueued_at, and a ('comment', id)
-- row of a moved post on an issue whose message row is gone is deleted, as the copy of
-- block_grammar_owed does (20261223091221, whose header says why), under the mirroring guard and
-- with its source rows read `for share`. The statements take ROW EXCLUSIVE on
-- refs_decisions_forms_seed_owed and each source row lock. Half a second, shorter than
-- deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout (55P03), which
-- the runner retries within its budget (internal/pgmigrate/doc.go). The release before this one
-- drains a comment's mark as any comment's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into refs_decisions_forms_seed_owed as c (kind, id, enqueued_at)
select 'comment', q.id, q.enqueued_at
from refs_decisions_forms_seed_owed q
join comments m on m.id = q.id and m.issue_key is not null and m.moved
where q.kind = 'message'
for share of q
on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
where c.enqueued_at is distinct from excluded.enqueued_at;

delete from refs_decisions_forms_seed_owed c
using messages m
where c.kind = 'comment' and c.id = m.id and m.issue_key is not null
  and not exists (select from refs_decisions_forms_seed_owed q where q.kind = 'message' and q.id = c.id);
