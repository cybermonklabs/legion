-- 20261205050631_graph_supertags_check_ci_repo_creatable.up.sql
--
-- The block schema moves from version 15 to 16, the version pmdoc/schema/blocks.json declares.
-- Version 14 reads `check`'s `ci_repo`, a string naming one GitHub repository as `owner/repo`;
-- version 16 creates it and holds its rules for every check block a write adds or changes.
-- The attribute node `check/ci_repo` already has `since` 14 and `creatable_since` 16, so this
-- migration changes neither that node nor its tuples. The decision group (`decision`, `reading`,
-- `decision`'s eight attributes and `ask`'s `shaped`) stays creatable from version 15.
--
-- This change does not write `plan_role`. A version raise by a change that is not an element's
-- writer keeps that element staged by moving its `creatable_since` to the new version plus one.
-- This migration therefore moves `plan_role`'s `creatable_since` from 16 to 17 and keeps its
-- `since` at 13. Its attributes `type` and `model` carry no element versions and follow their
-- type, so their nodes stay as they are.
--
-- The server installs the schema built from the store's type nodes, not from the file, so the
-- version raise must reach the store as a migration. Every block type's supertag node carries
-- the store's schema version, and the schema built from those nodes takes their highest version.
-- Each of the eight block types therefore moves to 16; moving only one would serve version 16
-- while leaving other types behind. requireEveryBlockTypeCarriesTheFilesVersion in
-- cmd/dispatch/supertag_nodes_test.go checks each type.
--
-- The runner applies pending migrations in ascending order, so this runs after
-- 20261201193844_graph_supertags_version_15 and
-- 20261203111020_graph_supertags_ask_waits_on_person. It preserves the attributes those migrations
-- wrote, including `ask`'s `waits_on_person: true`, while raising each type's version.
-- The rows are stated here rather than read from the file: a migration states what the database
-- held at one version and must not change when the file does.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight nodes
-- they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 13, 14 or 15 installs a store schema above its own version at
-- its own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A
-- build of version 14 or 15 reads `ci_repo` and creates none, so it reads a document a build of this
-- release wrote `ci_repo` into, edits it and holds the rules of `ci_repo` in it; a build of version
-- 13 reads such a document as holding an element it does not know (pmdoc.ErrUnknownElement), which
-- the document routes answer 409 DOC_NEWER_CONTENT. None of them creates `plan_role`, and neither
-- does this build, whose `creatable_since` is 17, so a document holds one only where a build of
-- version 17 or later wrote it. The way back is the image alone, and the store stays at version 16:
-- a build of version 13, 14 or 15 leaves a version recorded in schema_migrations unchanged when
-- the build has no migration file for that version (pgmigrate.Reconcile).
-- It installs the store's schema at its own version, as above.
-- A later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) sets the same attributes again and appends
-- one more `version` tuple of 16 to each block type and one more `creatable_since` tuple of 17 to
-- `plan_role`, which read as the same values. Every row carries now(), the start of the runner's
-- transaction, so each node's newest `version` and `creatable_since` tuples order after the ones
-- 20261201193844 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's tuples by `at`
-- first); the `source_event` sentinel 0, since the migration records no event; and a writer of its
-- own, so a reader of the store can tell its rows from the seed's and from the earlier type
-- migrations'.

-- The version. Each update sets a node's whole attributes to what 20261201193844 left on it,
-- and on `ask` what 20261203111020 left on it, with version 16 in place of 15 and, on `plan_role`,
-- `creatable_since` 17 in place of 16. `ask` keeps `waits_on_person: true`; `decision` and
-- `reading` keep `creatable_since` 15. Nothing but a migration writes a type node, so these are
-- the attributes each holds. No two carry the same value, so each is a statement of its own.
-- A supertag that declares no block type carries no version and is left alone.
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

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 16 its row now carries, the newest
-- `creatable_since` tuple of `plan_role` is the 17 its row carries, and the earlier ones stay in
-- each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true);
