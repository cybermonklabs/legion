-- 20270102120000_old_names_of_the_graph_gone.up.sql — priority_nodes, priority_tuples, workflow_nodes and
-- workflow_tuples go.
--
-- They are views of graph_nodes and graph_tuples, and only a release before the one that made them views
-- reads or writes them. No such release runs beside this schema: it is below the rollback floor. Nothing
-- in the database names them either.
--
-- The two functions copied each write of the old tables into the graph, and their triggers went with the
-- tables. The copy's row and the fill's rows of the four names say nothing any more.
--
-- drop view locks the view alone, so no statement of this release waits.
set local lock_timeout = '500ms';
-- squawk-ignore ban-drop-view
drop view public.priority_nodes, public.priority_tuples, public.workflow_nodes, public.workflow_tuples;
-- squawk-ignore ban-drop-function
drop function public.graph_copy_store_node(), public.graph_copy_store_tuples();
delete from public.table_copy_open where copy = 'graph_stores';
delete from public.table_copies where copy = 'graph_stores';
delete from public.key_fills where table_name in ('priority_nodes', 'priority_tuples', 'workflow_nodes', 'workflow_tuples');
