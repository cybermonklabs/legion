-- server_process_search_upkeep holds one row per server process of this build, keyed by its
-- instance (server_processes.instance). A row means the process does search upkeep after the
-- writer's commit (processes.Process.SearchUpkeep). processes.admit writes the row in the same
-- statement as server_processes. Deregistration and prune delete it with the process row in one
-- statement. A live server_processes row with no row here belongs to the release before, which
-- writes only the old shape: while one lives, the fleet gate holds the upkeep queue and counts off
-- (upkeep.ReadGateInTx), and the trigger of migration 20261202065703 turns marking off when such a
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
