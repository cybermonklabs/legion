-- 20270102100301_queued_run_guard_reads_once.up.sql: a queued run is compared with the graph without reading its row, its node
-- and its fact a second time.
--
-- Two guards run for a new queued run, one for its row and one for the fact about its conversation. Each read the row,
-- the node and the fact.
-- - The guard of the row compares the row that started it with the derivation. A later change of the row starts the guard
--   again, with that row.
-- - The guard of a new fact reads the row alone. A fact that states the conversation of the row cannot make the two
--   differ, and no other value of the row or of a short answer comes from it.
-- Each takes the lock of the item first and compares in the next statement. Where the comparison fails, the whole guard
-- runs as before, and it alone refuses. A fact that is changed, ended or removed starts the whole guard at once.
--
-- Rollback: 20270102100301_queued_run_guard_reads_once.down.sql.
create or replace function public.going_runs_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_copies_lock('going_runs_follow_graph', new.id);
  if exists (select from public.going_run_copies(new.id) copies
    where (copies.author_login, copies.created_at, copies.conversation_id)
      is not distinct from (new.author_login, new.created_at, coalesce(new.conversation_id, new.id))) then
    return null;
  end if;
  perform public.going_run_guard(new.id);
  return null;
end
$$;
create or replace function public.graph_tuples_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' and new.asserted and new.to_kind = 'value'
    and new.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    perform public.going_copies_lock('going_runs_follow_graph', new.from_id::uuid);
    if not exists (select from public.going_runs r
      where r.id = new.from_id::uuid and coalesce(r.conversation_id, r.id)::text <> new.to_id) then
      return null;
    end if;
  end if;
  if tg_op <> 'INSERT' then
    if old.from_kind = 'interaction' then
      perform public.interaction_guard(old.from_id);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.from_kind = 'interaction' then
      perform public.interaction_guard(new.from_id);
    end if;
  end if;
  return null;
end
$$;
