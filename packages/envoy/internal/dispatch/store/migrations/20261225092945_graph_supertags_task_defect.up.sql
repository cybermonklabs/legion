-- Schema 24 creates plan_task.fixes_defect, readable from 23. Keep the other staged fields
-- staged until their writers are ready. The schema nodes and value tuples change together.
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
), changed as (
    update graph_nodes n set attributes = n.attributes || changes.members
    from changes where n.kind = changes.kind and n.id = changes.id
    returning n.kind, n.id, changes.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member;

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/fixes_defect', 'attribute', 'project', 'live',
        '{"kind":"string","since":23,"creatable_since":24,"name":"fixes_defect","store_name":"fixes_defect","position":13}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0)
on conflict (kind, id) do update set state = excluded.state, attributes = excluded.attributes;

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', n.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true
from graph_nodes n cross join lateral jsonb_each_text(n.attributes) member
where n.kind = 'attribute' and n.id = 'plan_task/fixes_defect';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/fixes_defect', 'state', 'value', 'live', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/fixes_defect', 'visibility', 'value', 'project', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/fixes_defect', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true);
