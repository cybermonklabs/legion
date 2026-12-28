-- 20261228180806_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 23 to 24, the version whose image node reads and creates
-- `link` and `linkTitle` (`attribute_versions` in pmdoc/schema/blocks.json). Nodes, marks and their
-- attributes are the build's own (pmdoc.Install), so nothing of the image is written here: the
-- store's block types move to 24, and a build of 24 then installs its own version.
--
-- Every creation staged at 24 moves to 25, since this release writes none of those elements:
-- plan_task's `pull_request`, `attests`, `workspace` and the issue-tree form of `needs`, the block
-- types `component` and `conclusion` with their attributes, and the change-request attributes of
-- `requirement` and `check`. It runs after 20261224021908_graph_supertags_change_request, which
-- leaves the types at 23 and those creations at 24.
--
-- Rolling deploy. A build of 12 to 23 installs a newer store schema at its own version and serves
-- beside this build. It reads a linked image as a plain one and drops the link from what it
-- writes. Its pages present 23/18, so a process of 24 admits them read-only (docs' schemaFleet).
--
-- Rollback. The image alone is enough: the store may stay at 24. The .down.sql puts the schema a
-- reader reads back to what 20261224021908 left.
--
-- Locks. ROW EXCLUSIVE on graph_nodes and graph_tuples and a row lock on each of 37 type nodes,
-- which no route or command writes. Where the backlink-count triggers stand, the attribute updates
-- mark the kept counts stale, as every attribute node write does.
--
-- Each moved value gets a later tuple. A second run finds nothing to move and appends nothing.

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '24'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 24
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '24', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from raised order by id;

with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '25'::jsonb)
    where ((kind = 'supertag' and id in ('component', 'conclusion'))
        or (kind = 'attribute' and id in (
            'plan_task/pull_request', 'plan_task/attests', 'plan_task/workspace',
            'requirement/kind', 'requirement/under', 'requirement/supports', 'requirement/about',
            'requirement/base', 'requirement/removes',
            'check/statement', 'check/procedure', 'check/runner', 'check/selector', 'check/job',
            'check/time_limit', 'check/base', 'check/removes',
            'component/name', 'component/kind', 'component/under', 'component/joins',
            'component/base', 'component/removes',
            'conclusion/statement', 'conclusion/difference', 'conclusion/no_statement')))
      and (attributes->>'creatable_since')::int = 24
    returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '25', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved order by kind, id;

with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '25'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs'
      and (attributes->>'issue_tree_creatable_since')::int = 24
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '25', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved;
