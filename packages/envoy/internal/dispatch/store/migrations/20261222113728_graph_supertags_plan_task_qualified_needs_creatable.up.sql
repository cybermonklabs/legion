-- Schema 24 creates the issue-tree form of plan_task.needs where the deployment sets
-- DISPATCH_CREATE_TASK_QUALIFIED_NEEDS=on. The 22 migration puts its creation at 24;
-- schema 21 already reads it. This migration requires schema 23's migration (20261222065058)
-- and keeps attests and workspace staged at 25. It leaves pull_request unchanged.
--
-- The transaction updates the block type nodes' version and two attribute nodes' creation
-- thresholds. The matching tuples record the new values in the same transaction. The
-- attribute writes mark kept backlink counts stale, so reads count them until the backfill
-- worker updates them. No plan or document is changed. A second run writes nothing.
--
-- To stop new writes, turn the deployment setting off and restart Dispatch. The nodes,
-- their history and the migration record stay. Schema 23 can still read the qualified
-- needs that were stored at 24 and will not introduce a new one.

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '24'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 24
    returning id
), staged as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '25'::jsonb)
    where kind = 'attribute' and id in ('plan_task/attests', 'plan_task/workspace')
      and (attributes->>'creatable_since')::int < 25
    returning id
), changes (from_kind, from_id, kind, value) as (
    select 'supertag', id, 'version', '24' from raised
    union all
    select 'attribute', id, 'creatable_since', '25' from staged
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select from_kind, from_id, kind, 'value', value, now(),
       '{"kind":"system","id":"block-schema-plan-task-qualified-needs-creatable"}'::jsonb, 0, null, true
from changes;
