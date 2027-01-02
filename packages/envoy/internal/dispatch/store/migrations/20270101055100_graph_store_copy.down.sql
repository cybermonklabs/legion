-- 20270101055100_graph_store_copy.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as. The copied rows stay in the
-- graph, where no reader of this release asks for them. Before the migration is applied again:
--   1. Stop the job in every process: DISPATCH_TABLE_COPIES=off. One that waits to store the proof
--      would otherwise store it for the new copy.
--   2. Run this file. The job's row in table_copies goes, so the new copy starts from zero.
--   3. Delete the copied nodes, in batches:
--        delete from graph_nodes where kind in ('priority', 'step', 'plan', 'milestone', 'attestation', 'attestation_run', 'pull_request_attestation');
--      After this file, because its triggers would make a node again that is written meanwhile. The new
--      copy leaves a node that stands as it is, so an old one would keep the proof away.
-- The last statement deletes the migration's version row, so the next boot of a release that carries it
-- applies it again.
set local lock_timeout = '500ms';
lock table public.priority_nodes, public.priority_tuples, public.workflow_nodes, public.workflow_tuples
  in share row exclusive mode nowait;
drop trigger if exists graph_store_copy on public.priority_nodes;
drop trigger if exists graph_store_copy on public.workflow_nodes;
drop trigger if exists graph_store_copy on public.priority_tuples;
drop trigger if exists graph_store_copy on public.workflow_tuples;
delete from public.table_copy_open where copy = 'graph_stores';
delete from public.table_copies where copy = 'graph_stores';
delete from schema_migrations where version = 20270101055100;
