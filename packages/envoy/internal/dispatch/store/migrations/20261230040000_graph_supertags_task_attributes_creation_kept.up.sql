-- The store keeps the version from which a build of schema 25 creates these task attributes. A build
-- of 26 holds them back by its own manifest (pmdoc.Install), so a build of 25 that serves again
-- after a rollback still creates what its pages present and admits them to write.
with changed as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '25'::jsonb)
    where kind = 'attribute' and state = 'live'
      and id in ('plan_task/agent', 'plan_task/attests', 'plan_task/fixes_defect', 'plan_task/model', 'plan_task/role')
      and attributes->'creatable_since' = '27'::jsonb
    returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '25', now(), '{"kind":"system","id":"block-schema-task-attributes-creation-kept"}'::jsonb, 0, null, true
from changed order by kind collate "C", id collate "C";
