-- 20261116092211_issue_tree_issue_nodes.up.sql — the node an issues row projects.
--
-- One row per issue whose issues row is a projection of its node's tuples, keyed by the issue's
-- key, as 20261116092210 gives issue_links, components, component_depends and
-- issue_component_members a node column pair of their own. A node is a thing Dispatch holds and a
-- tuple is one fact stated about it (20261109013400_graph_store.up.sql).
--   issue_key      the issues row's key.
--   node_kind      the `kind` of the issue's node in graph_nodes.
--   node_address   its `id` there. Two columns rather than one text address, because that is how
--                  graph_nodes is keyed.
--
-- The row is the marker an issue is read by: an issue with a row is answered from the tuples, and
-- graph_edges' arm over issues answers it only while it has none, or while its parent_key names a
-- parent its node's child_of does not (store.IssueParentMoved). The writers that insert an issues
-- row write this row in the same statement, through a data-modifying CTE, and the backfill writes
-- it for the issues written before them (graphcensus' object pass); every reader of the marker
-- reads it by its primary key. An issue with no row is answered as an issue of the release before.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one
-- writes an issue with no row here, which this release reads as an issue whose node no writer
-- stated, and its delete of an issue deletes the issue's row here with it (on delete cascade).
-- Rolling back past this migration is an image rollback alone; the table left behind is read by
-- nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issues, which waits for writers and for no read;
-- no row is rewritten or read.
create table issue_nodes (
  issue_key text primary key references issues (key) on delete cascade,
  node_kind text not null,
  node_address text not null
);
