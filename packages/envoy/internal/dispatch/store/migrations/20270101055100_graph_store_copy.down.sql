-- 20270101055100_graph_store_copy.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as. The copied rows stay in the
-- graph, where no reader of this release asks for them. The job starts from zero when the migration is
-- applied again, since its row in table_copies goes: a node that was written in between would otherwise
-- stay old. Delete the copied nodes first for the same reason, in batches:
--   delete from graph_nodes where kind in ('priority', 'step', 'plan', 'attestation', 'attestation_run', 'pull_request_attestation');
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
