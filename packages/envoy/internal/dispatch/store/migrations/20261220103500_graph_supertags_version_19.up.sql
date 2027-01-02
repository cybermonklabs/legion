-- 20261220103500_graph_supertags_version_19.up.sql
--
-- The block schema moves from version 18 to 19. `pmdoc/schema/blocks.json` declares version 19,
-- the version of the release that writes the five elements the earlier releases read and staged:
-- the type `plan_role`, read from version 13; `check`'s `ci_repo`, read from version 14;
-- `plan_task`'s `size`, read from version 16; `plan_task`'s `issue`, read from version 17; and
-- `check`'s `branches`, read from version 18. Each is created from version 19: the migrations
-- before this one left that number on its node (20261211221433_graph_supertags_check_branches on
-- `plan_role`, `check/ci_repo`, `plan_task/issue` and `check/branches`, and
-- 20261212000635_graph_supertags_plan_task_size_creatable_19 on `plan_task/size`), so a build at
-- version 19 creates each of them and this migration writes none of their nodes. No element stays
-- staged, so the raise moves no `creatable_since`. Every other element keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 19
-- installs version 18, which creates none of the five. Every block type's supertag node carries
-- the version of the schema the store holds, and the schema the nodes build takes the highest of
-- them, so each of the eight block types goes to 19, not one alone;
-- requireEveryBlockTypeCarriesVersion in cmd/dispatch/supertag_nodes_test.go fails naming a type
-- that does not.
--
-- This migration requires 20261211221433_graph_supertags_check_branches and
-- 20261212000635_graph_supertags_plan_task_size_creatable_19 applied first. 20261211221433 moves
-- the eight block types from 17 to 18 and leaves on each the whole attributes this migration
-- writes back with the version at 19, `ask`'s `waits_on_person: true` among them. 20261212000635
-- writes no type node. This migration sorts above both, so the runner, which applies pending
-- migrations in ascending order, runs it after them on every store. No migration between
-- 20261212000635 and this one writes a type or attribute node.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file, and
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies it
-- over a backfilled store with the rest of the pending migrations and checks the resulting schema,
-- node values and tuples.
--
-- Bounded writes only: an update of each of the eight type nodes by its primary key to a literal,
-- and one insert of literal tuples. It reads no row and rewrites no application row.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight nodes
-- they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12 to 18 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A
-- build of version 18 reads each of the five. It creates none of `plan_role`, `check`'s `ci_repo`
-- and `branches`, and `plan_task`'s `issue`, since their `creatable_since`, 19, is above its
-- version: it reads a document this build wrote one of them into, edits beside it and keeps it,
-- and refuses a write that adds one to a document that holds none. It sets and changes
-- `plan_task`'s `size` as the release before does, and writes each size as its count followed by
-- one `m`, which this build reads (pmdoc's refuseUncreatableIn and refuseSetMinutes leave a
-- `minutes` attribute to that bridge). A build below an element's `since` drops that element
-- (asOfVersion) and reads a document holding it as a document it does not know (409
-- DOC_NEWER_CONTENT). The way back is the image alone, to legion-envoy-v40.3.0 or a later release,
-- the build of 18 that bridges sizes, and the store stays at version 19: that build leaves a
-- version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile) and
-- installs the store's schema at its own version, as above. A later return to this release finds
-- the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) sets the same attributes again and appends
-- one more `version` tuple of 19 to each block type, which reads as the same value. Every row
-- carries now(), the start of the runner's transaction, so each node's newest `version` tuple
-- orders after the one 20261211221433 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a
-- node's tuples by `at` first); the `source_event` sentinel 0, since the migration records no
-- event; and a writer of its own, so a reader of the store can tell its rows from the seed's and
-- from the earlier type migrations'.

-- The version. Each update sets the node's whole attributes to a literal: what 20261211221433
-- left on it, with the version at 19 in place of 18. Nothing but a migration writes a type node,
-- so that is what each holds, and this rewrites nothing but the version. No two carry the same
-- value, so each is a statement of its own. A supertag that declares no block type carries no
-- version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 19, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 19, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 19, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 19, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 19, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 7, "since": 13, "creatable_since": 19}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The move, as the tuples it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 19 its row now carries, and the earlier ones stay
-- in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-version-19"}'::jsonb, 0, null, true);
