-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:de1fcf5c1e8dd0b683c085cf48a98a88396baadceba41fb4b4d94f35ff9dcc3a
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:0f2a971b7207506d42078f7ddf5f633fd3c7495bd5bb046dea57f7ad8d1cee0c
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:021303c354bdbc00931b34df4341a67f70b489676b10f23037179bcf66f1dccb
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:994e293c2f81ed259c92bdae569b632578ab76ffc41cb261aa643797bfcd3611
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:d395625903596822b65fc94d5a40898d0b7b120022dbaa989b6364228d0e7754
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'plan_role', 'supertag', 'project', 'live',
        '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 7, "since": 13, "creatable_since": 14}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0);

-- The attribute nodes. Each id is `<supertag>/<store name>`, and each node's attributes are what
-- the seed builds for an attribute of the file: the attribute's own JSON, `{"kind": "string",
-- "default": ""}`, with its name, its store name and its position beside it. Neither `type` nor
-- `model` is the name of a base attribute, so each store name is its own name
-- (pmdoc/schemanodes/schemanodestest.StoreName). Their positions are their places among the
-- type's attributes, counted from 0: type holds 0 and model 1.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_role/type', 'attribute', 'project', 'live',
        '{"kind": "string", "default": "", "name": "type", "store_name": "type", "position": 0}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0),
       ('attribute', 'plan_role/model', 'attribute', 'project', 'live',
        '{"kind": "string", "default": "", "name": "model", "store_name": "model", "position": 1}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0);

-- Each node's facts as the tuples they are, as the seed states a type node's and an attribute
-- node's: its two base attributes, a `value` tuple for each value its row carries, whose kind is
-- the value's name and whose far end is the value as text (a string default "" is the empty
-- text), and for an attribute node the `attribute_of` tuple that ties it to `plan_role` (a reader
-- of the schema follows this tuple, never the spelling of the node's id, so without it the node is
-- no attribute of any type). Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'plan_role', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'block_type', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'content', 'value', 'block+', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'attribute_of', 'supertag', 'plan_role', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'default', 'value', '', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'name', 'value', 'type', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'position', 'value', '0', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'store_name', 'value', 'type', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'attribute_of', 'supertag', 'plan_role', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'default', 'value', '', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'name', 'value', 'model', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'position', 'value', '1', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'store_name', 'value', 'model', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true);

-- The staged attributes. Each of the nine attribute nodes 20261129151022 wrote, `decision`'s eight
-- and `ask/shaped`, is set to its whole attributes, as a bounded write sets a column to a literal:
-- what 20261129151022 wrote on it, its `creatable_since` moved from 13 to 14. Nothing but a
-- migration writes an attribute node, so that is what each holds, and this rewrites nothing but
-- `creatable_since` (the census says why). No two carry the same value, so each is a statement of
-- its own, and each node keeps the `made_at` and `made_by` 20261129151022 gave it. The type nodes
-- `decision` and `reading` take their 14 with the version below.
update graph_nodes
set attributes = '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 14, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty';

update graph_nodes
set attributes = '{"kind": "string", "since": 12, "creatable_since": 14, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty_reason';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 14, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb
where kind = 'attribute' and id = 'decision/shaped';

update graph_nodes
set attributes = '{"kind": "ask", "since": 12, "creatable_since": 14, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb
where kind = 'attribute' and id = 'decision/from_ask';

update graph_nodes
set attributes = '{"kind": "bool", "default": false, "since": 12, "creatable_since": 14, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb
where kind = 'attribute' and id = 'decision/replaced';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb
where kind = 'attribute' and id = 'decision/decided_by';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb
where kind = 'attribute' and id = 'decision/kept_by';

update graph_nodes
set attributes = '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb
where kind = 'attribute' and id = 'decision/kept_text_sum';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 14, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb
where kind = 'attribute' and id = 'ask/shaped';

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the seven other block types moves to
-- 13, not `plan_role` alone, so every type node goes on carrying the version of the schema the
-- store holds, as 20261129151022 left them at 12; requireEveryBlockTypeCarriesTheFilesVersion fails
-- naming a type that does not, since the version served, the highest, would not show it. A bounded
-- write sets a column to a literal, so each node's whole attributes are written out: what
-- 20261129151022 left on it, its version moved from 12 to 13, and on `decision` and `reading` their
-- `creatable_since` moved from 13 to 14. Nothing but a migration writes a type node, so that is what
-- each holds, and this rewrites nothing but those values (the census says why). A supertag that
-- declares no block type carries no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 13, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 5, "since": 12, "creatable_since": 14}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 6, "since": 12, "creatable_since": 14, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each node's newest `version` and `creatable_since` tuples are the 13 and the 14 its row now
-- carries, and the earlier ones stay in its history. The tuples carry this migration's writer and
-- its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true);
