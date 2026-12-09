-- Run by hand, and only once no process of a build that reads the queue serves: such a build's
-- object pass reads object_nodes_owed and fails on a database without it. No runner applies a
-- rollback script. It drops the triggers first, which take ACCESS EXCLUSIVE on issues and
-- artifacts for a moment, then the functions they run and the queue. The object pass of a build
-- before this one reads every issue and document again, as it did before the queue, and the
-- version stays recorded, so no boot makes the queue again.
drop trigger if exists artifacts_object_nodes_owed on artifacts;
drop trigger if exists issues_object_nodes_owed on issues;
drop function if exists artifact_node_owe();
drop function if exists issue_node_owe();
drop table if exists object_nodes_owed;
