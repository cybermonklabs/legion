-- Schema 24 creates plan_task.fixes_defect, readable from 23. Keep the other staged fields
-- staged until their writers are ready. Preserve higher schema versions and any gates the
-- later store has already moved. Append the defect attribute after the current task fields.
-- A graph migration that raises this manifest further while moving only gates still at 24, or
-- that puts plan_task attributes at fixed positions, must run before this one: this one keeps
-- what such a migration set, and such a migration run after it would not keep what this one set.
-- The preceding Dispatch build caps the installed schema at 23 and cannot create this field.
-- Roll back the image alone after stopping plan clients that send either new member. Before
-- a rollback that removes the field from the store manifest, move stored documents using it
-- to a compatible form, then run the down file and remove the recorded version atomically.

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
    select n.kind, n.id, jsonb_object_agg(member.key, desired.value) as members
    from changes join graph_nodes n on n.kind = changes.kind and n.id = changes.id
    cross join lateral jsonb_each(changes.members) member
    cross join lateral (values (case
        when member.key = 'version' then to_jsonb(greatest((n.attributes->>'version')::int, 24))
        when n.attributes->member.key = '24'::jsonb then member.value
    end)) desired(value)
    where desired.value is not null and desired.value is distinct from n.attributes->member.key
    group by n.kind, n.id
), changed as (
    update graph_nodes n set attributes = n.attributes || updates.members
    from updates where n.kind = updates.kind and n.id = updates.id
    returning n.kind, n.id, updates.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member
order by changed.kind collate "C", changed.id collate "C", member.key collate "C";

with prior as (
    select id, state, visibility, attributes from graph_nodes where kind = 'attribute' and id = 'plan_task/fixes_defect'
), placed as (
    select coalesce(max((attributes->>'position')::int), -1) + 1 as position
    from graph_nodes where kind = 'attribute' and id like 'plan_task/%'
      and state <> 'gone' and id <> 'plan_task/fixes_defect'
), added as (
    insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
    select 'attribute', 'plan_task/fixes_defect', 'attribute', 'project', 'live',
        '{"kind":"string","since":23,"creatable_since":24,"name":"fixes_defect","store_name":"fixes_defect"}'::jsonb
            || jsonb_build_object('position', placed.position),
        now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0
    from placed
    on conflict (kind, id) do update set state = excluded.state, visibility = excluded.visibility, attributes = excluded.attributes
    where (graph_nodes.state, graph_nodes.visibility, graph_nodes.attributes)
        is distinct from (excluded.state, excluded.visibility, excluded.attributes)
    returning id, state, visibility, attributes
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', a.id, fact.kind, fact.destination, fact.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true
from added a left join prior on prior.id = a.id
cross join lateral (
    select 'state' as kind, 'value' as destination, a.state as value where prior.state is distinct from a.state
    union all select 'visibility', 'value', a.visibility where prior.visibility is distinct from a.visibility
    union all select 'attribute_of', 'supertag', 'plan_task' where prior.state is distinct from a.state
    union all select key, 'value', value from jsonb_each_text(a.attributes) where value is distinct from prior.attributes->>key
) fact;
