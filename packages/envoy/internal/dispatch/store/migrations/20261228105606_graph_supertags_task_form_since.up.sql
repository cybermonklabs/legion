-- Block schema 25 reads and creates plan_task's role, agent and model. Schema 24 (#13831's
-- build) does not know them, so the since 24 that 20261225031719 stored let a build of 24 admit a
-- document holding one as one it knows whole, serve the page writable and drop the field on a
-- write. Move each since to 25 only where the store still holds the 24 that migration wrote, so a
-- value a later migration set stays.

with changes (kind, id, member, old, new) as (values
        ('attribute', 'plan_task/agent', 'since', '24'::jsonb, '25'::jsonb),
        ('attribute', 'plan_task/model', 'since', '24'::jsonb, '25'::jsonb),
        ('attribute', 'plan_task/role', 'since', '24'::jsonb, '25'::jsonb)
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
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-task-form-since"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member
order by changed.kind collate "C", changed.id collate "C", member.key collate "C";
