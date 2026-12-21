-- 20261221021154_graph_supertags_check_ci_target.up.sql
--
-- The block schema moves from version 19 to 20, and `check` gains three attributes:
-- `ci_target`, the Bazel test target whose CI reports prove the check; `ci_test`, one test case
-- of it; and `ci_config`, the set of Bazel --config names whose result counts. Each is read from
-- version 20 and created from 21, so this release reads a document a later release writes one of
-- them into and creates none of them itself. No element of an earlier version is staged at 20,
-- so the raise moves no other `creatable_since`. Every other element keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232). Every block type's supertag node carries the version
-- of the schema the store holds, and the schema the nodes build takes the highest of them, so each
-- of the eight block types goes to 20; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not.
--
-- This migration requires 20261220103500_graph_supertags_version_19 applied first: it leaves on
-- each of the eight type nodes the whole attributes this migration writes back with the version at
-- 20, `ask`'s `waits_on_person: true` among them. This migration sorts above it, so the runner,
-- which applies pending migrations in ascending order, runs it after it on every store.
-- The three attributes sit after `check`'s `branches`, at positions 10, 11 and 12.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file, and
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies it
-- over a backfilled store with the rest of the pending migrations and checks the resulting schema,
-- node values and tuples.
--
-- Bounded writes only: three inserts of literal attribute nodes, an update of each of the eight
-- type nodes by its primary key to a literal, and one insert of literal tuples. It reads no row
-- and rewrites no application row.
--
-- Locks. The inserts and updates take ROW EXCLUSIVE on graph_nodes and graph_tuples and a row lock
-- on each of the eight type nodes they name. Neither blocks a read, and no route or command writes
-- a type node (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go), so no
-- request waits on those row locks.
--
-- Rolling deploy. A build of version 12 to 19 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. Such a
-- build drops the three attributes, whose `since` is above its version, and reads a document
-- holding one of them as a document it does not know (409 DOC_NEWER_CONTENT); no build creates
-- one before version 21, so no document holds one while this release and the one before it roll.
-- The way back is the image alone, to the release before this one, and the store stays at
-- version 20: that build leaves a version schema_migrations records and it has no file of as it
-- is (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A later
-- return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- Every row carries now(), the start of the runner's transaction, so each node's newest `version`
-- tuple orders after the one 20261220103500 stamped (graphstore.AsOfOut orders a node's tuples by
-- `at` first); the `source_event` sentinel 0, since the migration records no event; and a writer
-- of its own, so a reader of the store can tell its rows from the seed's and from the earlier
-- type migrations'.

-- The three attributes, as literal nodes with no earlier writer.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/ci_target', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 20, "creatable_since": 21, "name": "ci_target", "store_name": "ci_target", "position": 10}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0),
       ('attribute', 'check/ci_test', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 20, "creatable_since": 21, "name": "ci_test", "store_name": "ci_test", "position": 11}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0),
       ('attribute', 'check/ci_config', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 20, "creatable_since": 21, "name": "ci_config", "store_name": "ci_config", "position": 12}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0);

-- The version. Each update sets the node's whole attributes to a literal: what 20261220103500
-- left on it, with the version at 20 in place of 19. Nothing but a migration writes a type node,
-- so that is what each holds, and this rewrites nothing but the version.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 20, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 20, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 20, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 20, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 20, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 20, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 20, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 20, "position": 7, "since": 13, "creatable_since": 19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The tuples: each new attribute's facts, and each block type's move to 20 as a later `version`
-- value appended under its name, the earlier ones staying in each node's history. They carry this
-- migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_target', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'creatable_since', 'value', '21', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'name', 'value', 'ci_target', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'position', 'value', '10', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_target', 'store_name', 'value', 'ci_target', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'creatable_since', 'value', '21', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'name', 'value', 'ci_test', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'position', 'value', '11', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_test', 'store_name', 'value', 'ci_test', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'creatable_since', 'value', '21', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'name', 'value', 'ci_config', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'position', 'value', '12', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_config', 'store_name', 'value', 'ci_config', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-check-ci-target"}'::jsonb, 0, null, true);
