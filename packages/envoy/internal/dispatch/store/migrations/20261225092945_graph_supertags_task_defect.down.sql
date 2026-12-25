-- Restore the preceding block schema by appending tuples and marking the defect attribute gone.

with changes (kind, id, members) as (values
        ('attribute', 'check/base', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/job', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/procedure', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/removes', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/runner', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/selector', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/statement', '{"creatable_since":24}'::jsonb),
        ('attribute', 'check/time_limit', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/base', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/joins', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/kind', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/name', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/removes', '{"creatable_since":24}'::jsonb),
        ('attribute', 'component/under', '{"creatable_since":24}'::jsonb),
        ('attribute', 'conclusion/difference', '{"creatable_since":24}'::jsonb),
        ('attribute', 'conclusion/no_statement', '{"creatable_since":24}'::jsonb),
        ('attribute', 'conclusion/statement', '{"creatable_since":24}'::jsonb),
        ('attribute', 'plan_task/attests', '{"creatable_since":24}'::jsonb),
        ('attribute', 'plan_task/needs', '{"issue_tree_creatable_since":24}'::jsonb),
        ('attribute', 'plan_task/pull_request', '{"creatable_since":24}'::jsonb),
        ('attribute', 'plan_task/workspace', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/about', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/base', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/kind', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/removes', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/supports', '{"creatable_since":24}'::jsonb),
        ('attribute', 'requirement/under', '{"creatable_since":24}'::jsonb),
        ('supertag', 'ask', '{"version":23}'::jsonb),
        ('supertag', 'callout', '{"version":23}'::jsonb),
        ('supertag', 'check', '{"version":23}'::jsonb),
        ('supertag', 'component', '{"version":23,"creatable_since":24}'::jsonb),
        ('supertag', 'conclusion', '{"version":23,"creatable_since":24}'::jsonb),
        ('supertag', 'decision', '{"version":23}'::jsonb),
        ('supertag', 'plan_role', '{"version":23}'::jsonb),
        ('supertag', 'plan_task', '{"version":23}'::jsonb),
        ('supertag', 'reading', '{"version":23}'::jsonb),
        ('supertag', 'requirement', '{"version":23}'::jsonb)
), changed as (
    update graph_nodes n set attributes = n.attributes || changes.members
    from changes where n.kind = changes.kind and n.id = changes.id
    returning n.kind, n.id, changes.members
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select changed.kind, changed.id, member.key, 'value', member.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true
from changed cross join lateral jsonb_each_text(changed.members) member;

update graph_nodes set state = 'gone' where kind = 'attribute' and id = 'plan_task/fixes_defect';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/fixes_defect', 'state', 'value', 'gone', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/fixes_defect', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}'::jsonb, 0, null, false);
