-- replaces: 20261201081635_graph_supertags_check_ci_repo.up.sql sha256:f9999474e1e1a60aee9eba8f5bff652ae61110bdd3ce704ffad1b4e27fff9e57
-- replaces: 20261201081635_graph_supertags_check_ci_repo.up.sql sha256:a1ec6a4473548a8bec262b27c9607a70792009e01ee7aa34d94f3ca1095d3b48
-- replaces: 20261201081635_graph_supertags_check_ci_repo.up.sql sha256:dab7220de45d8e4b21f19fa00330527fcdfa740323170b68081d73f84c3c4f57
-- replaces: 20261201081635_graph_supertags_check_ci_repo.up.sql sha256:0cf41fce85d7b9f626faf69399eb5eb0fbfc5366c1a18d6b835023862ccf1e8c
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/ci_repo', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 14, "creatable_since": 15, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text, and the `attribute_of` tuple that ties it to `check` (a
-- reader of the schema follows this tuple, never the spelling of the node's id, so without it the
-- node is no attribute of any type). Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'store_name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);

-- The staged attributes. Each of the nine attribute nodes 20261129151022 wrote, `decision`'s eight
-- and `ask/shaped`, is set to its whole attributes, as a bounded write sets a column to a literal:
-- what 20261201075933 left on it, its `creatable_since` moved from 14 to 15. Nothing but a
-- migration writes an attribute node, so that is what each holds, and this rewrites nothing but
-- `creatable_since` (the census says why). No two carry the same value, so each is a statement of
-- its own, and each node keeps the `made_at` and `made_by` 20261129151022 gave it. The type nodes
-- `decision`, `reading` and `plan_role` take their 15 with the version below.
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

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the eight block types moves to 14, not
-- `check` alone, so every type node goes on carrying the version of the schema the store holds, as
-- 20261201075933 left them at 13; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type
-- that does not, since the version served, the highest, would not show it. A bounded write sets a
-- column to a literal, so each node's whole attributes are written out: what 20261201075933 left
-- on it, its version moved from 13 to 14, and on `decision`, `reading` and `plan_role` their
-- `creatable_since` moved from 14 to 15. Nothing but a migration writes a type node, so that is
-- what each holds, and this rewrites nothing but those values (the census says why). A supertag
-- that declares no block type carries no version and is left alone.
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

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each node's newest `version` and `creatable_since` tuples are the 14 and the 15 its row now
-- carries, and the earlier ones stay in its history. The tuples carry this migration's writer and
-- its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);
