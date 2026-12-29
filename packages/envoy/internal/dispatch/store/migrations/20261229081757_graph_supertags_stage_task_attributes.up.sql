-- Schema 26 reads these task attributes and creates none of them. Their creation starts in
-- schema 27, so that no build creates what the release before it cannot read.
with changed as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '27'::jsonb)
    where kind = 'attribute' and state = 'live'
      and id in ('plan_task/agent', 'plan_task/attests', 'plan_task/fixes_defect', 'plan_task/model', 'plan_task/role')
      and attributes->'creatable_since' = '25'::jsonb
    returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '27', now(), '{"kind":"system","id":"block-schema-stage-task-attributes"}'::jsonb, 0, null, true
from changed order by kind collate "C", id collate "C";
