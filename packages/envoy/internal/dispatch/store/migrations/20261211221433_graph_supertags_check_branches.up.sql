-- Reader release: block schema 18 reads check.branches; creation stays at 19.
-- It names the branches whose pull requests a before_merge check compares with.
-- This release also defers plan_role, check.ci_repo and plan_task.issue from creation
-- version 18 to 19 without changing their since values. It activates none of them.
-- Every unrelated schema raise must defer still-staged elements to its version plus one.
-- decision, reading and their attributes stay creatable from 15; task size, skills and
-- docs stay creatable from 16. Version 18 makes nothing creatable.
--
-- This file requires 20261211210457_graph_supertags_plan_task_issue (schema 17) first.
-- It writes the whole literal attributes that migration left on the eight block types,
-- check/ci_repo and plan_task/issue, changing only each type's version from 17 to 18
-- and the three staged elements' creatable_since from 18 to 19. In particular, ask
-- keeps waits_on_person. check/branches follows check/ci_repo at position 9.
--
-- Its timestamp sorts after that dependency. pgmigrate.LoadBuilt orders the embedded set
-- by version, and store.migrateSet applies each version schema_migrations does not record,
-- including one below the newest it records. The later 20261212064519 and 20261212234329
-- migrations touch no graph table, so applying this file before or after them leaves the
-- same schema.
--
-- The literals must not read blocks.json: this file must keep its meaning when that file
-- changes. TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt compares the stored nodes
-- and the schema they build with the file, and each node's values with its newest tuples.
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema and
-- TestThePlanTaskBumpInstallsFromTheStore also apply it over backfilled stores with the
-- other pending migrations. It is after the backfill and joins no second run in
-- cmd/dispatch/supertag_nodes_test.go's typeMigrations list.
--
-- Bounded writes only: one new attribute node and primary-key updates of ten schema
-- nodes, with a value tuple for each moved value. No application row is read or rewritten.
-- The writes take ROW EXCLUSIVE on graph_nodes and graph_tuples and row locks on the ten
-- updated nodes. Reads continue, and no route or command writes these schema nodes.
--
-- Rolling deploy and rollback: a build at schema 17 filters branches out before kind
-- validation (pmdoc.Install/asOfVersion), preserves issue, serves legacy documents and
-- refuses stored branches with DOC_NEWER_CONTENT. Builds at 16 or below also omit issue.
-- This build reads all four staged elements but creates none before 19. Roll back the
-- image alone, leaving these additive rows and the migration record. Never run an
-- incapable writer over activated content. A return to this image applies nothing.
-- One transaction publishes the schema at commit through 20261109051232's triggers.
-- The tuples retain history, source_event 0 and this migration's writer; now() orders
-- them after the dependency's tuples. A manual second run fails on check/branches's
-- primary key and commits nothing.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/branches', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 18, "creatable_since": 19, "name": "branches", "store_name": "branches", "position": 9}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'position', 'value', '9', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'since', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'store_name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 18, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 18, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 18, "position": 7, "since": 13, "creatable_since": 19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 19, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

update graph_nodes
set attributes = '{"kind": "issue", "since": 17, "creatable_since": 19, "name": "issue", "store_name": "issue", "position": 9}'::jsonb
where kind = 'attribute' and id = 'plan_task/issue';

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/issue', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '18', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);
