-- The database itself keeps server_process_search_upkeep and server_process_session_recording for the builds that still name them.
--
-- A build before this one registers in them that it knows the search upkeep and that it records each use of an agent session,
-- and asks whether a process without the row still runs. Every build from the rollback floor on writes both rows, so this one
-- neither writes nor asks. Without its rows, an older build beside this one would take it for a build from before those facts:
-- it would stop the key fill, and would turn the search upkeep off where the older triggers still stand.
--
-- search_upkeep_off turned the upkeep off for a process without the first row. No such process starts any more, so it does nothing
-- now, and reads no table. A database that has dropped the upkeep's older triggers holds neither the function nor its trigger,
-- so this file drops the function there again.
--
-- create trigger takes SHARE ROW EXCLUSIVE on server_processes until the commit, and the heartbeat of each process waits behind
-- it. It waits for that lock for at most the lock_timeout below; the runner tries the migration again after a refusal.
set local lock_timeout = '500ms';

create function public.server_process_last_facts_kept() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from public.server_process_search_upkeep where instance = old.instance;
    delete from public.server_process_session_recording where instance = old.instance;
    return null;
  end if;
  insert into public.server_process_search_upkeep (instance)
    values (new.instance) on conflict (instance) do nothing;
  insert into public.server_process_session_recording (instance, session_recording)
    values (new.instance, 1) on conflict (instance) do nothing;
  return null;
end $$;
revoke execute on function public.server_process_last_facts_kept() from public;

create trigger server_process_last_facts_kept after insert or delete
  on public.server_processes for each row execute function public.server_process_last_facts_kept();

create or replace function public.search_upkeep_off() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;

do $$
begin
  if not exists (select from pg_catalog.pg_trigger where tgfoid = 'public.search_upkeep_off()'::regprocedure) then
    drop function public.search_upkeep_off();
  end if;
end $$;
