-- 20261224170105_one_source_relay_mirroring_guard.up.sql
--
-- The relay of a refs_forms_owed delete into refs_one_source_owed (refs_one_source_relay,
-- 20261224033129) returns while the mirroring guard is on (dispatch.mirroring = 'on',
-- 20261224170020), as the three relays of 20261224170021 do: a moved post on an issue owes its
-- one-source record on one side exactly while it owes it on the other, the writer's own delete
-- relays outside the guard, and the pair of refs_one_source_owed (20261224170106) carries the
-- relayed row to its twin in the writer's transaction. So the mirror's delete of the twin's forms
-- row relays nothing the writer's delete already relayed, and the copy, which runs under the guard,
-- relays nothing of its own.
--
-- A comment of no issue and no document is the exception, as it is for the other relays: main
-- queues a message's references only on an issue, so such a post's queues have no twin
-- (mirror_owed) and are owed on the comment side alone. Under the guard the relay still relays such
-- a comment's row.
--
-- The new body is the old one behind one check of the guard, which no build before this one sets,
-- so the base's own deletes relay as before and the release before this one serves on it unchanged.
-- `create or replace function` takes no lock on any table: the trigger calls the body current when
-- it fires. Half a second, shorter than deadlock_timeout, bounds the catalog write as every
-- migration of this release does (internal/pgmigrate/doc.go). The rollback is its .down.sql, which
-- puts back the earlier body.
set local lock_timeout = '500ms';

-- kept for one release: one-source-ref-repair
create or replace function refs_one_source_relay() returns trigger language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    insert into public.refs_one_source_owed (kind, id)
    select gone.kind, gone.id from gone
    where gone.kind = 'comment'
      and exists (select 1 from public.comments c where c.id = gone.id and c.issue_key is null and c.artifact_id is null)
    on conflict (kind, id) do nothing;
    return null;
  end if;
  insert into public.refs_one_source_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from public.artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from public.asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from public.comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from public.messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
