-- 20261229080715_server_process_graph_source_locks.up.sql
-- One row for each server process of a build that locks the sources of a graph write before it writes the graph rows, keyed
-- by its instance (server_processes.instance). graph_source_locks is 1 in this build (processes.GraphSourceLocks).
--
-- The key fill gives the rows that stand their keys. It may start on a database that holds rows only once every row of
-- server_processes has its row at 1 here: a process of an earlier build takes no such lock, so a link that it writes beside
-- a change of the link's source can keep the keys from before the change, also behind the fill.
--
-- processes.admit writes the row in the statement that writes the server_processes row, and deregistration and the prune
-- delete it in the statement that deletes that row. The table has no foreign key, no default and no backfill, so this
-- migration locks no table that stands today. An image rollback leaves the table in place.
create table public.server_process_graph_source_locks (
  instance uuid primary key,
  graph_source_locks bigint not null
);

-- Only the server registers its processes. A request that could write a row here could let the key fill start too early.
revoke all on public.server_process_graph_source_locks from public, dispatch_app, dispatch_row_limited;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (instance, graph_source_locks) on public.server_process_graph_source_locks to dispatch_reader;
  end if;
end
$$;
