-- 20261221182833_graph_supertags_plan_task_run.up.sql
-- The server installs its block schema from the store. Install version 20 with a readable
-- plan_task.run, but keep creation at version 21 so a serving build of 19 sees no new value.
-- The previous image can still serve over this migration: it installs the schema as of 19.
-- Only the eight block-type rows and the new attribute are written. The type-node triggers
-- announce the change at commit, and the migration records no application event.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/run', 'attribute', 'project', 'live',
        '{"kind":"enum","choices":["none"],"since":20,"creatable_since":21,"name":"run","store_name":"run","position":10}'::jsonb,
        now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/run', 'state', 'value', 'live', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'visibility', 'value', 'project', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'choices', 'value', '["none"]', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'creatable_since', 'value', '21', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'kind', 'value', 'enum', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'name', 'value', 'run', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'position', 'value', '10', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'since', 'value', '20', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/run', 'store_name', 'value', 'run', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true);

with block_types as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '20'::jsonb)
    where kind = 'supertag'
      and id in ('ask', 'callout', 'check', 'decision', 'plan_role', 'plan_task', 'reading', 'requirement')
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '20', now(), '{"kind":"system","id":"block-schema-plan-task-run"}'::jsonb, 0, null, true
from block_types;
