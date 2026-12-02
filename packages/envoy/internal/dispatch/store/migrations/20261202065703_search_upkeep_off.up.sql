-- A process of the release before uses the kept upkeep, not marks. Disable new marks and
-- deactivate the head's counts in the same transaction as that process's registration.
set local lock_timeout = '500ms';

create function public.search_upkeep_off() returns trigger
language plpgsql as $$
begin
  update public.search_upkeep_state
  set marking = false, activated_at = null, older_seen_at = pg_catalog.clock_timestamp() where id;
  return null;
end $$;

create trigger server_processes_search_upkeep_off
  after insert or update of search_upkeep on public.server_processes
  for each row when (new.search_upkeep = 0)
  execute function public.search_upkeep_off();
