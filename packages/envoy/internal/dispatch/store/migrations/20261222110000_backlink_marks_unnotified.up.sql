-- 20261222110000_backlink_marks_unnotified.up.sql: the two marking functions of
-- 20261221015400_backlink_counts, backlink_mark_links and backlink_mark_pending, without their
-- pg_notify('dispatch_backlink_marks'). A NOTIFY makes its transaction take, at its commit,
-- Postgres's one notify lock of the database (PreCommit_Notify), which serializes every notifying
-- commit while each holds all its own locks; a writer of the twelve marked relations that sends no
-- other notification took that lock only for the mark. The kept counts' worker (refs.KeptCounts)
-- reads its pending and mark tables about once a second instead of waiting for the notification.
--
-- What it locks. Each `create or replace function` writes the function's row of pg_proc, and takes
-- no lock on a table: a trigger that runs the function meanwhile runs the body it found. Its own
-- lock_timeout is the runner's.
--
-- The functions' rows change, so the kept counts' storage identity (refs' keptCountStorage) changes
-- with them: every count stored before this migration stops matching it, a read counts those asks
-- live, and the worker counts each ask again under the new identity, newest first.
--
-- During a roll and after one. The release before this one wakes its worker by the notification as
-- well as by its timers, and it trusts only its own functions' definitions (refs' keptCountManifest),
-- so while it runs beside this one its worker stores no count and its reads count live. Rolled back
-- past this release, its down file gives the notification back.
create or replace function public.backlink_mark_links(p_kinds text[], p_ids text[]) returns void
language plpgsql as $$
begin
  if p_ids is null then
    return;
  end if;
  insert into public.backlink_marks (target_kind, target_id)
  select distinct 'ask', a.ask
  from (
    select case when t.kind = 'ask' then t.id else public.backlink_ask_of_part(t.id) end as ask
    from unnest(p_kinds, p_ids) as t (kind, id)
    union all
    select p.ask_id::text
    from unnest(p_kinds, p_ids) as t (kind, id)
    join public.ask_blocks p on p.node_id = t.id
    where t.kind = 'ask_block'
  ) a
  where a.ask is not null;
  insert into public.backlink_pending (kind, key)
  select distinct 'ask_block_target', t.id
  from unnest(p_kinds, p_ids) as t (kind, id)
  where t.kind = 'ask_block' and public.backlink_ask_of_part(t.id) is null;
end $$;

create or replace function public.backlink_mark_pending(p_kind text, p_keys text[]) returns void
language plpgsql as $$
begin
  insert into public.backlink_pending (kind, key)
  select distinct p_kind, k.key from pg_catalog.unnest(p_keys) as k (key) where k.key is not null;
end $$;
