-- Restore the since 24 of plan_task's role, agent and model, each only where this migration's
-- tuple still holds the value: a newer tuple owns its field even when it repeated the value this
-- migration wrote.

with changes (kind, id, member, old, new) as (values
        ('attribute', 'plan_task/agent', 'since', '24'::jsonb, '25'::jsonb),
        ('attribute', 'plan_task/model', 'since', '24'::jsonb, '25'::jsonb),
        ('attribute', 'plan_task/role', 'since', '24'::jsonb, '25'::jsonb)
), updates as (
    select n.kind, n.id, jsonb_object_agg(changes.member, changes.old) as members
    from changes join graph_nodes n on n.kind = changes.kind and n.id = changes.id
    cross join lateral (
        select t.to_id, t.who from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id and t.kind = changes.member and t.to_kind = 'value' and t.asserted
        order by t.seq desc limit 1
    ) latest
    where n.attributes->changes.member = changes.new and latest.to_id::jsonb = changes.new
      and latest.who = '{"kind":"system","id":"block-schema-task-form-since"}'::jsonb
    group by n.kind, n.id
), changed as (
    update graph_nodes n set attributes = n.attributes || updates.members
    from updates where n.kind = updates.kind and n.id = updates.id
    returning n.kind, n.id, updates.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-task-form-since-rollback"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member
order by changed.kind collate "C", changed.id collate "C", member.key collate "C";
