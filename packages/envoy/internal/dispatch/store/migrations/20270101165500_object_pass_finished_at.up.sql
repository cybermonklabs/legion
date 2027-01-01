-- 20270101165500_object_pass_finished_at.up.sql
--
-- When the last object pass of each build ended, in the build's row of block_index_event_cursors.
-- The next pass of any process of that build counts ten minutes from it. Null is no pass yet.
--
-- Additive: the release before names its columns of the table and keeps that time in each process.
-- A nullable column with no default is a catalog change that rewrites no row.
--
-- Locks: ACCESS EXCLUSIVE on block_index_event_cursors, which each tick of the block index writes.
set local lock_timeout = '3s';
alter table public.block_index_event_cursors add column object_nodes_finished_at timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (object_nodes_finished_at) on public.block_index_event_cursors to dispatch_reader;
  end if;
end
$$;
