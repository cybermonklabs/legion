-- 20270102071100_graph_nodes_issue_project_gone.up.sql — the trigger that gave a work record its project goes.
--
-- Only a server that wrote through the view workflow_nodes left the project out, and the file before this
-- one drops that view. Each later server writes the project with the node.
--
-- drop trigger takes ACCESS EXCLUSIVE on graph_nodes, for a change of the catalog alone, so this file
-- touches no other table.
set local lock_timeout = '500ms';
drop trigger graph_node_issue_project on public.graph_nodes;
-- squawk-ignore ban-drop-function
drop function public.graph_node_issue_project();
