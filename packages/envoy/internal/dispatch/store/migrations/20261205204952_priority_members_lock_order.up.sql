-- 20261205204952_priority_members_lock_order.up.sql — two changes that keep every transaction's
-- wait for `priority_members_lock` out of a deadlock cycle at its commit:
--
--   - `events_session_title` (20261117100015) is replaced by the same function that first takes the
--     lock as a trigger of 20261205102001 takes it (priority_members_lock_shared), and only then
--     upserts the session's row of `session_titles`, so no transaction holds a session's title row
--     while it waits for the lock;
--   - `priority_tuples_priority_members_exclusive` twins `priority_tuples_priority_members`
--     (20261203101733), whose recompute takes the lock exclusive: on the same writes, with its
--     `when` condition, it marks the transaction to take the lock exclusive at its commit
--     (priority_members_mark_exclusive, 20261205102000), as 20261205102001's twins do on `issues`.
--
-- Why each is needed is written once, with the rest of the lock's rules, in cmd/dispatch/README.md,
-- "Database migrations", the paragraphs of 20261205102000 to 20261205204952.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create function` or
-- `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create or replace function` locks the function alone, not `events`, whose trigger keeps its
-- definition and calls the new body from the next firing on. `create trigger` takes SHARE ROW
-- EXCLUSIVE on `priority_tuples` (waits for writers only, never for readers), under a 500ms
-- `lock_timeout` shorter than `deadlock_timeout`, and this migration locks no other existing
-- table: a priority write locks `priority_tuples` and then `issues`, and an issue write `issues`
-- and then `priority_tuples` (20261203101733 gives the rule).
set local lock_timeout = '500ms';

create or replace function events_session_title() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;

create trigger priority_tuples_priority_members_exclusive
  after insert on priority_tuples
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_members_mark_exclusive();
