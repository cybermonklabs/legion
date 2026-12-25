-- A version 24 reader can read task metadata while the version 25 writer is unavailable.
-- Keep unrelated staged fields and task placement unwritable by the task-form writer.
with held as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}',
        case when id = 'plan_task/attests' then '25'::jsonb else '26'::jsonb end)
    where attributes->>'creatable_since' = '24'
      and ((kind = 'attribute' and (split_part(id, '/', 1) in ('requirement', 'check', 'component', 'conclusion')
          or id in ('plan_task/attests', 'plan_task/pull_request', 'plan_task/workspace')))
        or (kind = 'supertag' and id in ('component', 'conclusion')))
    returning kind, id, attributes->>'creatable_since' as writer
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', writer, now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from held;

with held as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '26'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs' and attributes->>'issue_tree_creatable_since' = '24'
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '26', now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from held;

with added as (
    insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
    select 'attribute', 'plan_task/' || field, 'attribute', 'project', 'live',
        jsonb_build_object('kind', 'string', 'name', field, 'store_name', field, 'position', place, 'since', 24, 'creatable_since', 25),
        now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0
    from (values ('role', 13), ('agent', 14), ('model', 15)) as task(field, place)
    returning id, attributes
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', a.id, fact.kind, fact.destination, fact.value, now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from added a
cross join lateral (
    select 'state' as kind, 'value' as destination, 'live' as value
    union all select 'visibility', 'value', 'project'
    union all select 'attribute_of', 'supertag', 'plan_task'
    union all select key, 'value', value from jsonb_each_text(a.attributes)
) fact;

with changed as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '24'::jsonb)
    where kind = 'supertag' and attributes @> '{"block_type":true,"version":23}'
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '24', now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from changed;
