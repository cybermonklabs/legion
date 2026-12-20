-- 20261220140000_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 19 to 20. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 20 (the node's `attribute_versions`), and
-- declares version 20. A build of this release writes a linked image, so it creates up to 20, and
-- a page of an editor built before it, which presents version 19 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- gain no element. No element stays staged: 20261220103500_graph_supertags_version_19 left each
-- element created from 19 or below, so the raise moves no `creatable_since`, and every element
-- keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 20
-- installs version 19, which reads no image link. The image's attributes are no node of the store:
-- the nodes and marks of the Proof schema, the attributes a node gives versions to among them, are
-- the build's own, which the server installs beside the store's types (pmdoc.Install), so this
-- migration writes nothing of the image. Every block type's supertag node carries the version of
-- the schema the store holds, and the schema the nodes build takes the highest of them, so each of
-- the eight block types goes to 20, not one alone; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it.
--
-- This migration requires 20261220103500_graph_supertags_version_19 applied first, which moves the
-- eight block types from 18 to 19 and leaves on each the whole attributes this migration writes
-- back with the version at 20, `ask`'s `waits_on_person: true` and `plan_role`'s
-- `creatable_since` 19 among them. Run before it, this migration's 20s would be written over. It
-- sorts above it, so the runner, which applies pending migrations in ascending order, runs it
-- after it on every store. No migration between 20261220103500 and this one writes a type or
-- attribute node.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
--
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this
-- file over a backfilled store with the rest of the pending migrations and checks the resulting
-- schema, node values and tuples, and
-- TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before.
--
-- Bounded writes only: an update of each of the eight type nodes by its primary key to a literal,
-- and one insert of literal tuples. It reads no row and rewrites no application row.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight nodes
-- they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12 to 19 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. It
-- knows no image link: it reads a document that holds one and drops the link from what it writes,
-- as it does on every write. The way back is the image alone, and the store stays at version 20:
-- a build of version 12 to 19 leaves a version schema_migrations records and it has no file of as
-- it is (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A later
-- return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go):
-- a second run all the same (the file applied by hand) sets each node to the same literal and
-- appends a second tuple of each moved value. Every row carries now(), the start of the runner's
-- transaction, so each node's newest `version` tuple orders after the one 20261220103500 stamped
-- (graphstore.AsOfOut, in graphstore/read.go, orders a node's tuples by `at` first); the
-- `source_event` sentinel 0, since the migration records no event; and a writer of its own, so a
-- reader of the store can tell its rows from the seed's and from the earlier type migrations'.

-- The version. Each update sets the node's whole attributes to a literal: what 20261220103500 left
-- on it, with the version at 20 in place of 19. Nothing but a migration writes a type node, so
-- that is what each holds, and this rewrites nothing but the version. No two carry the same value,
-- so each is a statement of its own. A supertag that declares no block type carries no version and
-- is left alone.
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

-- The move, as the tuples it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 20 its row now carries, and the earlier ones stay
-- in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true);
