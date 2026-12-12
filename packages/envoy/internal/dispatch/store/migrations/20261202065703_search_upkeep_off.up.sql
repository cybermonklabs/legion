-- A process of the release before uses the kept upkeep, not marks. Disable new marks and
-- deactivate upkeep counts in the same transaction as that process's registration.
--
-- The trigger fires after each insert into server_processes and returns at once when the
-- registering instance has a row in server_process_search_upkeep (migration 20261202065151),
-- which processes.admit writes in the same statement as the process row. A per-row AFTER trigger
-- fires once the statement that fired it has run and sees every change of that statement, so this
-- build's admission finds its row, and the release before's, which writes no such row, turns
-- marking off. A trigger's WHEN can hold no subquery, so the function reads the table. A heartbeat
-- or a lapsed row's renewal is an update (on conflict do update), which fires no insert trigger.
-- create trigger takes SHARE ROW EXCLUSIVE on server_processes: it waits for the table's writers
-- under the lock_timeout below and holds off no read.
set local lock_timeout = '500ms';

create function public.search_upkeep_off() returns trigger
language plpgsql as $$
begin
  if exists (select from public.server_process_search_upkeep s where s.instance = new.instance) then
    return null;
  end if;
  update public.search_upkeep_state
  set marking = false, activated_at = null, older_seen_at = pg_catalog.clock_timestamp() where id;
  return null;
end $$;

create trigger server_processes_search_upkeep_off
  after insert on public.server_processes
  for each row
  execute function public.search_upkeep_off();
