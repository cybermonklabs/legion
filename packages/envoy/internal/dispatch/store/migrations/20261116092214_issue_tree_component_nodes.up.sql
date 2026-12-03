-- 20261116092214_issue_tree_component_nodes.up.sql — the node a components row projects.
--
-- One row per component whose components row is a projection of its node's tuples, keyed by the
-- components row's primary key (project_key, id), as 20261116092211 keys issue_nodes by the
-- issue's key.
--   project_key    the components row's project_key.
--   id             the components row's id.
--   node_kind      the `kind` of the component's node in graph_nodes.
--   node_address   its `id` there: `<project_key>/<id>`. Two columns rather than one text
--                  address, because that is how graph_nodes is keyed.
--
-- The row is the marker a component is read by: a component with a row is answered from its node's
-- tuples, and graph_edges' part_of arm over components answers it only while it has none, or while
-- its parent names a parent its node's part_of does not (store.ComponentParentMoved). The importer
-- writes this row in the same statement as the components row, through a data-modifying CTE, and
-- the backfill writes it for the components written before them (graphcensus' component pass);
-- every reader of the marker reads it by its primary key. A component with no row is answered as a
-- component of the release before.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one
-- writes a component with no row here, which this release reads as a component whose node no
-- writer stated, and its delete of a component deletes the component's row here with it (on delete
-- cascade). Rolling back past this migration is an image rollback alone; the table left behind is
-- read by nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on components, which waits for writers and for no
-- read; no row is rewritten or read.
set local lock_timeout = '500ms';

create table component_nodes (
  project_key text not null,
  id text not null,
  node_kind text not null,
  node_address text not null,
  primary key (project_key, id),
  foreign key (project_key, id) references components (project_key, id) on delete cascade
);
