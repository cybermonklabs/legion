-- Block schema 21 advertises qualified plan-task needs. Version 22 may write them.
-- Keep scope=document so an earlier process that ignores the new property still refuses a
-- cross-issue structured write. The reference itself keeps the same block[] representation.

update graph_nodes
set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '22'::jsonb)
where kind = 'attribute' and id = 'plan_task/needs';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/needs', 'issue_tree_creatable_since', 'value', '22', now(),
        '{"kind":"system","id":"block-schema-plan-task-needs"}'::jsonb, 0, null, true);

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '21'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 21
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '21', now(),
       '{"kind":"system","id":"block-schema-plan-task-needs"}'::jsonb, 0, null, true
from raised;
