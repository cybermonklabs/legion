-- 20261129030553_graph_supertags_plan_task_merges.up.sql
-- replaces: 20261129030553_graph_supertags_plan_task_merges.up.sql sha256:0c196ced25490536ee5e2c851d847ad93cbe3d2aba7555deb19c352f552c6ddc
-- replaces: 20261129030553_graph_supertags_plan_task_merges.up.sql sha256:42def8fdccdf2924cec4d1d3980deeeae99f07a82c6216dd63487c63458987b2
--
-- Move the stored block schema from 8 to 11. In version 11 Dispatch reads plan_task.merges,
-- an enum of "true" and "false", but cannot create it until version 12.
-- Apply 20261128205540_graph_supertags_plan_task_owner first. Version 8 already creates
-- plan_task.parent. This move makes plan_task.owner creatable without changing its node,
-- so the release follows a deployed release that reads owner.
-- The server installs its schema from the store, so the attribute and version move together.
--
-- Like 20261127114415, this migration writes literal rows after the graph backfill, and its
-- updates name a primary key, so it reads no row to write one. The runner applies the file once
-- in one transaction, and the type-node triggers announce the change at commit. A second
-- manual application fails at the attribute node's primary key. Under psql's ON_ERROR_STOP or
-- its --single-transaction it writes nothing; with neither, psql runs each statement after the
-- failure, which adds its tuples again and sets each type node back to this file's values.
--
-- Rollback changes the image alone. The older build installs the newer store at its own
-- version. A document holding an attribute that build does not read answers DOC_NEWER_CONTENT.
-- Returning to this build finds the migration already recorded.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/merges', 'attribute', 'project', 'live',
        '{"kind": "enum", "choices": ["true", "false"], "since": 11, "creatable_since": 12, "name": "merges", "store_name": "merges", "position": 5}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0);

-- The attribute_of tuple ties the node to plan_task. The choices tuple holds the JSON
-- array as text, as 20261125125701 does for check/subject.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/merges', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'choices', 'value', '["true", "false"]', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'creatable_since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'kind', 'value', 'enum', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'name', 'value', 'merges', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'position', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'since', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/merges', 'store_name', 'value', 'merges', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true);

-- Each block type keeps its attributes from version 8 with only the version changed.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 11, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 11, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 11, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 11, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 11, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- Keep the previous version tuples and append the value each type node now holds.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '11', now(), '{"kind": "system", "id": "block-schema-plan-task-merges"}'::jsonb, 0, null, true);
