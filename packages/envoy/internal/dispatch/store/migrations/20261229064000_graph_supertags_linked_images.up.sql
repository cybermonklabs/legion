-- replaces: 20261229064000_graph_supertags_linked_images.up.sql sha256:4d8858ae232f148b29a459bf93088dfb6871572a1ed3fb904b3e92d91ae6bb5b
-- 20261229064000_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 25 to 26, the version whose image node reads and creates
-- `link` and `linkTitle` (`attribute_versions` in pmdoc/schema/blocks.json). Nodes, marks and their
-- attributes are the build's own (pmdoc.Install), so nothing of the image is written here: the
-- store's block types move to 26, and a build of 26 then installs its own version.
--
-- Nothing else moves. The creations staged at 26 stay at 26 in the store: plan_task's
-- `pull_request`, `workspace` and the issue-tree form of `needs`, the block types `component` and
-- `conclusion` with their attributes, and the change-request attributes of `requirement` and
-- `check`. A build of 26 writes none of them, because pmdoc.Install creates an element from the
-- later of the store's number and the one in the build's own blocks.json, which is 27. A build of
-- 25 serves the store's numbers, and it closes every open document connection where what it serves
-- changes, so a moved number would cut off whoever types while this file runs.
--
-- The first text of this file moved those numbers from 26 to 27 as well. A database that ran it
-- keeps 27 on their nodes and a tuple for each. No later migration takes them back: a build that
-- holds back by its own blocks.json serves the same schema from 26 and from 27, and a build of 26
-- from before that rule would start to write the staged elements at 26.
--
-- It runs after 20261225031719_graph_supertags_task_form_read, which leaves those creations at 26,
-- and 20261225031906_graph_supertags_task_form_write, which leaves the types at 25.
--
-- Rolling deploy. A build of 12 to 25 installs a newer store schema at its own version and serves
-- beside this build. It reads a linked image as a plain one and drops the link from what it
-- writes. Its pages present at most 25, so a process of 26 admits them read-only (docs'
-- schemaFleet).
--
-- Rollback. The image alone is enough: the store may stay at 26. The .down.sql puts the types back
-- to 25.
--
-- Locks. ROW EXCLUSIVE on graph_nodes and graph_tuples and a row lock on the node of each block
-- type, which no route or command writes. Where the backlink-count triggers stand, the attribute
-- updates mark the kept counts stale, as every attribute node write does.
--
-- Each moved value gets a later tuple. A second run finds nothing to move and appends nothing.

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '26'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 26
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '26', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from raised order by id;
