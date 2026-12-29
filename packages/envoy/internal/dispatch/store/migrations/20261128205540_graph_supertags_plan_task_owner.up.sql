-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:632763163a4558f5cf7649f4ad2ccf1ac2697c07f4f3ac98d74159c325b3514a
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:ecdc2eb242295b8640755670d748a0dfdafcc98935219b994060cb473344a828
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:83795bd5bb0c8ccef9b64addbe6cffad6407dd6e09439774dec21e9b80a2d67a
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:96a11c98b11793dc66cc0f4d30da84c77bf0eb7949b0747c44db96fed7056465
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/owner', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 8, "creatable_since": 9, "name": "owner", "store_name": "owner", "position": 4}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text. Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/owner', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'creatable_since', 'value', '9', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'name', 'value', 'owner', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'position', 'value', '4', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'since', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'store_name', 'value', 'owner', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 8, not `plan_task` alone,
-- so every type node goes on carrying the version of the schema the store holds, as
-- 20261127114415 left them; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type that
-- does not, since the version served, the highest, would not show it.
-- A bounded write sets a column to a literal, so each node's whole
-- attributes are written out: what 20261127114415 left on it, its version moved from 7 to 8.
-- Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but the version (the census says why). A supertag that declares no block type carries
-- no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 8, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 8, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 8 its row now carries, and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true);
