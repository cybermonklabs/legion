-- 20261116092215_issue_tree_issue_component_member_nodes.up.sql — the node an
-- issue_component_members row projects.
--
-- One row per issue_component_members row that projects its issue node's affects tuple, keyed by
-- the issue_component_members row's primary key (issue_key, component_id), as 20261116092211 keys
-- issue_nodes by the issue's key.
--   issue_key      the issue_component_members row's issue_key.
--   component_id   the issue_component_members row's component_id.
--   node_kind      the `kind` of the issue's node in graph_nodes.
--   node_address   its `id` there. Two columns rather than one text address, because that is how
--                  graph_nodes is keyed.
--
-- The row is the marker an issue_component_members row is read by: a member with a row is answered
-- from its issue node's affects tuple, and graph_edges' affects arm over issue_component_members
-- answers it only while it has none. The writers that insert issue_component_members rows write
-- these rows in the same statement, through a data-modifying CTE, and the backfill writes them for
-- the members written before them (graphcensus' issue component members pass); every reader of the
-- marker reads it by its primary key. A member with no row is answered as a member of the release
-- before.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one
-- writes an issue_component_members row with no row here, which this release reads as a member
-- whose node no writer stated, and its delete of an issue_component_members row deletes the
-- member's row here with it (on delete cascade). Rolling back past this migration is an image
-- rollback alone; the table left behind is read by nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issue_component_members, which waits for writers
-- and for no read; no row is rewritten or read.
set local lock_timeout = '500ms';

create table issue_component_member_nodes (
  issue_key text not null,
  component_id text not null,
  node_kind text not null,
  node_address text not null,
  primary key (issue_key, component_id),
  foreign key (issue_key, component_id) references issue_component_members (issue_key, component_id) on delete cascade
);
