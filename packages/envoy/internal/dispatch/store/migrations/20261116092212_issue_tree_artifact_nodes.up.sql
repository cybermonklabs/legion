-- 20261116092212_issue_tree_artifact_nodes.up.sql — the node an artifacts row projects.
--
-- One row per artifact whose artifacts row is a projection of its node's tuples, keyed by the
-- artifacts row's id, as 20261116092211 keys issue_nodes by the issue's key.
--   artifact_id    the artifacts row's id.
--   node_kind      the `kind` of the artifact's node in graph_nodes.
--   node_address   its `id` there: the artifact's ref_key at the moment its node was stated.
--
-- The row is the marker an artifact is read by: a document with a row is answered from the
-- tuples, its attached_to by the part_of its node states and its references by its mentions, and
-- graph_edges' arms over artifacts and refs answer it only while it has none
-- (store.ReferenceNotStated). The writers that insert an artifacts row write this row in the same
-- statement, through a data-modifying CTE, and the backfill writes it for the artifacts written
-- before them (graphcensus' object pass); every reader of the marker reads it by its primary key.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one
-- writes an artifact with no row here, which this release reads as one whose node no writer
-- stated, and its delete of an artifact deletes the artifact's row here with it (on delete
-- cascade). Rolling back past this migration is an image rollback alone; the table left behind is
-- read by nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on artifacts, which waits for writers and for no read;
-- no row is rewritten or read.
create table artifact_nodes (
  artifact_id uuid primary key references artifacts (id) on delete cascade,
  node_kind text not null,
  node_address text not null
);
