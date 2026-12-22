-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:3e7e7c2151e244b64be95c58f3f2f98280efb4dfd82b3c020df516f26fc1d7fd
-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:616b669746f2a7397ec1c011378686590a67c381c1b02ef7cad1f7df6afeb93a
-- replaces: 20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql sha256:c125ca3386513a93278957231fd30135cd52029c517900b11b90951714abf111
-- Block schema 16 reads a task's optional duration, skills and repository documents, and
-- this file made each creatable from 16; 20261212000635 later moved the duration's (size's)
-- creation to 19. While processes at 15 and 16 run together, fleet admission
-- makes every document editor read-only on every process; editing resumes once every
-- process runs 16. After a rollback to 15, a page loaded at 16 stays read-only until
-- reloaded, and a reload does not lift 15's refusal of newer content.
-- This release writes neither plan_role nor check/ci_repo: this file moved the creation of each
-- to 17, and later migrations moved it to 18 (20261211210457) and then to 19 (20261211221433).
-- The server installs the schema from these nodes, not from blocks.json.
--
-- Only migrations write type nodes. The eight supertags keep every field left by
-- 20261201193844_graph_supertags_version_15 and, on ask, waits_on_person from
-- 20261203111020_graph_supertags_ask_waits_on_person, but for two fields: version, which moves
-- to 16 on all eight, and plan_role's creatable_since, which moves from 16 to 17 as
-- check/ci_repo's does.
-- The new attribute nodes follow plan_task/merges at positions 6, 7 and 8: size of kind
-- minutes, and skills and docs of kind string[], each read and created from 16 as this file
-- writes them; 20261212000635 later moved size's creation to 19.
-- TestThePlanTaskBumpInstallsFromTheStore (cmd/dispatch/supertag_nodes_test.go) runs this file and
-- the migrations after it over a backfilled store of the release before, and holds the schema
-- they install to blocks.json.
--
-- Every statement is a literal write: each update names a primary key, and every
-- node and tuple is a literal row, so the migration reads no table.
-- It requires 20261203111020_graph_supertags_ask_waits_on_person to be applied first.
--
-- Locks are ROW EXCLUSIVE on graph_nodes and graph_tuples, and row locks on the
-- nine updated nodes. No request writes a type node, and reads are not blocked.
-- The runner applies this file once in one transaction; the type-node triggers
-- announce the change at commit. A manual second run fails at its first statement,
-- the insert into graph_nodes, on that table's primary key (kind, id). Under psql's
-- ON_ERROR_STOP or --single-transaction it writes nothing; without them psql runs the
-- later statements, which append the tuples again and set the nine nodes' attributes
-- again. Roll back the image alone: an older build installs
-- the newer store at its own version and refuses documents with unknown elements
-- as DOC_NEWER_CONTENT. Returning to this image finds the migration recorded.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/size', 'attribute', 'project', 'live',
        '{"kind": "minutes", "since": 16, "creatable_since": 16, "name": "size", "store_name": "size", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0),
       ('attribute', 'plan_task/skills', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "skills", "store_name": "skills", "position": 7}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0),
       ('attribute', 'plan_task/docs', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "docs", "store_name": "docs", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'kind', 'value', 'minutes', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'store_name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'store_name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'store_name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true);

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 16, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 7, "since": 13, "creatable_since": 17}'::jsonb
where kind = 'supertag' and id = 'plan_role';

update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 17, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- Keep the earlier tuples in history and append each node's new value.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-size-skills-docs"}'::jsonb, 0, null, true);
