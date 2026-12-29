-- Block schema 24 reads plan_task.fixes_defect and stages its creation for 25. Released schema 23
-- (legion-envoy-v49.2.2) does not know the field, so the since 23 that 20261225092945 stored let a
-- build of 23 admit a document holding it as one it knows whole, serve the page writable and drop
-- the field on a write. Move since to 24 and creatable_since to 25, each only where the store
-- still holds the value 20261225092945 wrote, so a value a later migration set stays.

with changes (kind, id, member, old, new) as (values
        ('attribute', 'plan_task/fixes_defect', 'since', '23'::jsonb, '24'::jsonb),
        ('attribute', 'plan_task/fixes_defect', 'creatable_since', '24'::jsonb, '25'::jsonb)
), updates as (
    select n.kind, n.id, jsonb_object_agg(changes.member, changes.new) as members
    from changes join graph_nodes n on n.kind = changes.kind and n.id = changes.id
    where n.attributes->changes.member = changes.old
    group by n.kind, n.id
), changed as (
    update graph_nodes n set attributes = n.attributes || updates.members
    from updates where n.kind = updates.kind and n.id = updates.id
    returning n.kind, n.id, updates.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect-since"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member
order by changed.kind collate "C", changed.id collate "C", member.key collate "C";
