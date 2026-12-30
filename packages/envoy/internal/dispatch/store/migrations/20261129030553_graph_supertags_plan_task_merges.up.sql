-- replaces: 20261129030553_graph_supertags_plan_task_merges.up.sql sha256:0c196ced25490536ee5e2c851d847ad93cbe3d2aba7555deb19c352f552c6ddc
-- replaces: 20261129030553_graph_supertags_plan_task_merges.up.sql sha256:42def8fdccdf2924cec4d1d3980deeeae99f07a82c6216dd63487c63458987b2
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
