-- Remove the defect attribute and restore each value still held by this migration's tuple.
-- A newer tuple owns its field even when it repeated the value this migration wrote.

with changes (kind, id, members) as (values
        ('attribute', 'check/base', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/job', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/procedure', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/removes', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/runner', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/selector', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/statement', '{"creatable_since":25}'::jsonb),
        ('attribute', 'check/time_limit', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/base', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/joins', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/kind', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/name', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/removes', '{"creatable_since":25}'::jsonb),
        ('attribute', 'component/under', '{"creatable_since":25}'::jsonb),
        ('attribute', 'conclusion/difference', '{"creatable_since":25}'::jsonb),
        ('attribute', 'conclusion/no_statement', '{"creatable_since":25}'::jsonb),
        ('attribute', 'conclusion/statement', '{"creatable_since":25}'::jsonb),
        ('attribute', 'plan_task/attests', '{"creatable_since":25}'::jsonb),
        ('attribute', 'plan_task/needs', '{"issue_tree_creatable_since":25}'::jsonb),
        ('attribute', 'plan_task/pull_request', '{"creatable_since":25}'::jsonb),
        ('attribute', 'plan_task/workspace', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/about', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/base', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/kind', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/removes', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/supports', '{"creatable_since":25}'::jsonb),
        ('attribute', 'requirement/under', '{"creatable_since":25}'::jsonb),
        ('supertag', 'ask', '{"version":24}'::jsonb),
        ('supertag', 'callout', '{"version":24}'::jsonb),
        ('supertag', 'check', '{"version":24}'::jsonb),
        ('supertag', 'component', '{"version":24,"creatable_since":25}'::jsonb),
        ('supertag', 'conclusion', '{"version":24,"creatable_since":25}'::jsonb),
        ('supertag', 'decision', '{"version":24}'::jsonb),
        ('supertag', 'plan_role', '{"version":24}'::jsonb),
        ('supertag', 'plan_task', '{"version":24}'::jsonb),
        ('supertag', 'reading', '{"version":24}'::jsonb),
        ('supertag', 'requirement', '{"version":24}'::jsonb)
), updates as (
    select n.kind, n.id, jsonb_object_agg(member.key, prior.to_id::jsonb) as members
    from changes join graph_nodes n on n.kind = changes.kind and n.id = changes.id
    cross join lateral jsonb_each(changes.members) member
    cross join lateral (
        select t.seq, t.to_id, t.who from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id and t.kind = member.key and t.to_kind = 'value' and t.asserted
        order by t.seq desc limit 1
    ) latest
    cross join lateral (
        select t.to_id from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id and t.kind = member.key and t.to_kind = 'value' and t.asserted
          and t.seq < latest.seq
        order by t.seq desc limit 1
    ) prior
    where n.attributes->member.key = member.value and latest.to_id::jsonb = member.value
      and latest.who = '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb
    group by n.kind, n.id
), changed as (
    update graph_nodes n set attributes = n.attributes || updates.members
    from updates where n.kind = updates.kind and n.id = updates.id
    returning n.kind, n.id, updates.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect-rollback"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member;

with removed as (
    update graph_nodes set state = 'gone' where kind = 'attribute' and id = 'plan_task/fixes_defect' and state <> 'gone'
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', removed.id, fact.kind, fact.destination, fact.value, now(),
    '{"kind":"system","id":"block-schema-plan-task-defect-rollback"}'::jsonb, 0, null, fact.asserted
from removed cross join (values ('state', 'value', 'gone', true), ('attribute_of', 'supertag', 'plan_task', false))
    fact(kind, destination, value, asserted);
