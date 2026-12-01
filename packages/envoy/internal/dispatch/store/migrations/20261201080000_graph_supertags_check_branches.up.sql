-- 20261201080000_graph_supertags_check_branches.up.sql
--
-- Move the block schema from version 13 to 14 after 20261201075933.
-- Version 14 reads check.branches, and version 15 can create it.
-- The writers of plan_role, decision, reading, decision's attributes and
-- ask.shaped are not on main. Keep their read versions and defer creation
-- to version 15 so this release cannot create them.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/branches', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 14, "creatable_since": 15, "name": "branches", "store_name": "branches", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'store_name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);

-- Write the eight block types with the attributes 20261201075933 left on them.
-- Change only version and the three staged types' creatable_since.
-- The census requires literal writes keyed by primary key.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 14, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 7, "since": 13, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The nine staged attribute nodes keep everything except creatable_since.
update graph_nodes
set attributes = '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 15, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty';

update graph_nodes
set attributes = '{"kind": "string", "since": 12, "creatable_since": 15, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty_reason';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 15, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb
where kind = 'attribute' and id = 'decision/shaped';

update graph_nodes
set attributes = '{"kind": "ask", "since": 12, "creatable_since": 15, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb
where kind = 'attribute' and id = 'decision/from_ask';

update graph_nodes
set attributes = '{"kind": "bool", "default": false, "since": 12, "creatable_since": 15, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb
where kind = 'attribute' and id = 'decision/replaced';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb
where kind = 'attribute' and id = 'decision/decided_by';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb
where kind = 'attribute' and id = 'decision/kept_by';

update graph_nodes
set attributes = '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb
where kind = 'attribute' and id = 'decision/kept_text_sum';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 15, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb
where kind = 'attribute' and id = 'ask/shaped';

-- The new version and creation gates as value tuples.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'callout', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'ask/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);
