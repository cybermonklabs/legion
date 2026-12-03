-- Run by hand: no runner applies a rollback script. Nothing references the table once graph_edges
-- is stated without it, and the release before reads it nowhere, so it is dropped on its own with
-- its primary key and foreign key; every issue_component_members row then reads as unmarked.
drop table if exists issue_component_member_nodes;
