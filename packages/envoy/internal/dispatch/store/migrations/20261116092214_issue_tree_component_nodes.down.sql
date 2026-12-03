-- Run by hand: no runner applies a rollback script. Nothing references the table once graph_edges
-- is stated without it, and the release before reads it nowhere, so it is dropped on its own with
-- its primary key and foreign key; every components row then reads as unmarked.
drop table if exists component_nodes;
