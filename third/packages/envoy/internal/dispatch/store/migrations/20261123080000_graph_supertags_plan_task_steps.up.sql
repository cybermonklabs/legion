-- replaces: 20261123080000_graph_supertags_plan_task_steps.up.sql sha256:0d8ff9fd4cc541ce7f525c3a6f6e94dc4a566341d9f2e2b242f48333730c1a93
-- replaces: 20261123080000_graph_supertags_plan_task_steps.up.sql sha256:bfed178763a3fee6a73fcc9022f57215c008cf501ef6d176e0190b9ce08d315f
-- replaces: 20261123080000_graph_supertags_plan_task_steps.up.sql sha256:933b00f2b69abbc692934e8eb0786523801f2443791223cd6f3bedf356f4cec6
-- replaces: 20261123080000_graph_supertags_plan_task_steps.up.sql sha256:153cf989916c706b624c711cb641f21bb9c353a914cee1907ecb0133c16356ac
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/steps', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 5, "creatable_since": 5, "name": "steps", "store_name": "steps", "position": 2}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text. Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/steps', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'creatable_since', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'name', 'value', 'steps', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'position', 'value', '2', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'since', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/steps', 'store_name', 'value', 'steps', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 5, not `plan_task` alone, so
-- every type node goes on carrying the version of the schema the store holds, as 20261113230000
-- left them. A bounded write sets a column to a literal, so each node's whole attributes are
-- written out: what 20261109051232, 20261113230000 and 20261115130000 left on it, its version
-- moved from 4 to 5. Nothing but a migration writes a type node, so that is what each holds, and
-- this rewrites nothing but the version (the census says why). A supertag that declares no block
-- type carries no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 5, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 5, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 5, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 5, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 5, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 5 its row now carries and the 3 and the 4 before
-- it stay in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-task-steps"}'::jsonb, 0, null, true);
