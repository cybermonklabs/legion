-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:4e32b759bbe38e842c42b27c39682a58688d9c9d5362069bd3a388a018fad21c
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:6e5975d596939f60606fc313a8e8d522d8e01d42cfba890f72c204af9e940ff6
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:712ed011c1c081d3f490bb5c62a4dfc5ae8f1586bd9067d9d6d75a57fb2a5574
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:13443f6800206535813c88b8e0d2265a0ed59ba47c78a11df2e3882a674759eb
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/parent', 'attribute', 'project', 'live',
        '{"kind": "block[]", "since": 7, "creatable_since": 8, "name": "parent", "store_name": "parent", "position": 3}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text. Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/parent', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'creatable_since', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'position', 'value', '3', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'since', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'store_name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 7, not `plan_task` alone,
-- so every type node goes on carrying the version of the schema the store holds, as
-- 20261125125701 left them; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type that
-- does not, since the version served, the highest, would not show it.
-- A bounded write sets a column to a literal, so each node's whole
-- attributes are written out: what 20261125125701 left on it, its version moved from 6 to 7.
-- Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but the version (the census says why). A supertag that declares no block type carries
-- no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 7, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 7, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 7 its row now carries, and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true);
