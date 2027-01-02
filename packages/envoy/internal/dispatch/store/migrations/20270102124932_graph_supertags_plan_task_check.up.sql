-- Block schema 28 reads plan_task.check. The reader's manifest stages its creation.
-- Keep the existing attribute positions and creation versions for earlier readers.

with attribute as (
    select jsonb_build_object('kind', 'block[]', 'targets', jsonb_build_array('check'),
        'since', 28, 'creatable_since', 28, 'name', 'check', 'store_name', 'check',
        'position', 1 + coalesce(max((node.attributes->>'position')::int), 0)) as members
    from graph_nodes node where node.kind = 'attribute' and node.id like 'plan_task/%'
), added as (
    insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
    select 'attribute', 'plan_task/check', 'attribute', 'project', 'live', members, now(),
           '{"kind":"system","id":"block-schema-plan-task-check"}'::jsonb, 0
    from attribute
    returning id, attributes, made_by
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'attribute', added.id, member.key, 'value', member.value, now(), added.made_by, 0, true
from added cross join lateral jsonb_each_text(added.attributes) member
union all
select 'attribute', added.id, relation.kind, relation.target_kind, relation.target, now(), added.made_by, 0, true
from added cross join (values ('state', 'value', 'live'), ('visibility', 'value', 'project'),
                             ('attribute_of', 'supertag', 'plan_task')) relation(kind, target_kind, target);

with raised as (
    update graph_nodes set attributes = jsonb_set(attributes, '{version}', '28'::jsonb)
    where kind = 'supertag' and attributes @> '{"block_type":true}'
      and (attributes->>'version')::int < 28
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select 'supertag', id, 'version', 'value', '28', now(),
       '{"kind":"system","id":"block-schema-plan-task-check"}'::jsonb, 0, true
from raised order by id;
