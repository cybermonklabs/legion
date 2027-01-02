-- 20270101054800_graph_nodes_work_record_triggers.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as. The last statement deletes
-- the migration's version row, so the next boot of a release that carries it applies it again.
set local lock_timeout = '2s';
drop trigger if exists graph_merge_window_rows on public.graph_nodes;
drop trigger if exists graph_step_node_insert on public.graph_nodes;
drop trigger if exists graph_step_node_update on public.graph_nodes;
drop trigger if exists graph_step_node_delete on public.graph_nodes;
delete from schema_migrations where version = 20270101054800;
