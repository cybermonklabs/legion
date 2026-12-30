-- server_process_search_upkeep holds one row per server process of this build, keyed by its
-- instance (server_processes.instance). A row means the process does search upkeep after the
-- writer's commit (processes.Process.SearchUpkeep). processes.admit writes the row in the same
-- statement as server_processes. Deregistration and prune delete it with the process row in one
-- statement. A live server_processes row with no row here belongs to the release before, which
-- writes only the old shape: while one lives, the fleet gate holds the upkeep queue and counts off
-- (upkeep.ReadGateInTx), and the trigger of migration 20261224030651 turns marking off when such a
-- process registers.
--
-- The table has no foreign key to server_processes. Adding one takes SHARE ROW EXCLUSIVE on
-- server_processes, which waits on heartbeats. If the release before deletes a server_processes
-- row, its row here stays, and readers ignore it because every reader checks live
-- server_processes rows.
--
-- The release before never reads or writes the table. This migration takes no lock on
-- server_processes, which Dispatch reads on every page, and refuses or rewrites nothing.
create table public.server_process_search_upkeep (
  instance uuid primary key
);

-- A database can run 20261224052013, which grants the read role this column where the table stands,
-- before this migration, so this one grants it too. Where the role does not exist yet,
-- 20261224052013 makes it and grants it.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (instance) on public.server_process_search_upkeep to dispatch_reader;
  end if;
end
$$;
