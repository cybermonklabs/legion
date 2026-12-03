-- 20261116092213_issue_tree_issue_link_nodes.up.sql — the node an issue_links row projects.
--
-- One row per issue_links row that projects its issue node's needs tuple, keyed by the
-- issue_links row's primary key (issue_key, kind, target_key), as 20261116092211 keys issue_nodes
-- by the issue's key.
--   issue_key      the issue_links row's issue_key.
--   kind           the issue_links row's kind.
--   target_key     the issue_links row's target_key.
--   node_kind      the `kind` of the issue's node in graph_nodes.
--   node_address   its `id` there. Two columns rather than one text address, because that is how
--                  graph_nodes is keyed.
--
-- The row is the marker an issue_links row is read by: a link with a row is answered from its
-- issue node's needs tuple, and graph_edges' blocked_by arm over issue_links answers it only
-- while it has none. The writers that insert an issue_links row write this row in the same
-- statement, through a data-modifying CTE, and the backfill writes it for the links written
-- before them (graphcensus' issue links pass); every reader of the marker reads it by its primary
-- key. A link with no row is answered as a link of the release before.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one
-- writes an issue_links row with no row here, which this release reads as a link whose node no
-- writer stated, and its delete of an issue_links row deletes the link's row here with it (on
-- delete cascade). Rolling back past this migration is an image rollback alone; the table left
-- behind is read by nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on issue_links, which waits for writers and for no
-- read; no row is rewritten or read.
set local lock_timeout = '500ms';

create table issue_link_nodes (
  issue_key text not null,
  kind text not null,
  target_key text not null,
  node_kind text not null,
  node_address text not null,
  primary key (issue_key, kind, target_key),
  foreign key (issue_key, kind, target_key) references issue_links (issue_key, kind, target_key) on delete cascade
);
