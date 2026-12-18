-- 20261218120000_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 18 to 19. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 19 (the node's `attribute_versions`), and
-- declares version 19. A build of this release writes a linked image, so it creates up to 19, and
-- a page of an editor built before it, which presents version 18 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- gain no element.
--
-- The raise keeps uncreatable the elements version 18 stages: the type `plan_role`, read from
-- version 13, `check`'s attributes `ci_repo`, read from version 14, and `branches`, read from
-- version 18, and `plan_task`'s attributes `size`, read from version 16, and `issue`, read from
-- version 17, which 20261211221433_graph_supertags_check_branches and
-- 20261212000635_graph_supertags_plan_task_size_creatable_19 left created from version 19. A raise
-- of the version by a change that is not an element's writer sets that element's
-- `creatable_since` to the new version plus one where it stands at the new version or below, and
-- this release writes none of them: the file creates each from version 20. This migration moves
-- the `creatable_since` of the type node `plan_role` and of the attribute nodes `check/ci_repo`,
-- `check/branches`, `plan_task/size` and `plan_task/issue` from 19 to 20 and leaves their `since`
-- as it was: a store at version 19 whose nodes kept 19 would have every build of this release
-- create them, and a build that creates `size` writes it as a plain integer, which a build of 16 to
-- 18 does not write. `plan_role`'s attributes `type` and `model` carry no element versions and
-- follow their type, so their nodes stay as 20261201075933 wrote them. `decision`, `reading`,
-- `decision`'s eight attributes and `ask`'s `shaped` are created from version 15, and
-- `plan_task`'s `skills` and `docs` from version 16, both below this version, so the rule moves
-- none of them: the type nodes `decision` and `reading` keep the `creatable_since` 15 that
-- 20261211221433 left on them, and this migration writes none of those attribute nodes.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 19
-- installs version 18, which reads no image link. The image's attributes are no node of the store:
-- the nodes and marks of the Proof schema, the attributes a node gives versions to among them, are
-- the build's own, which the server installs beside the store's types (pmdoc.Install), so this
-- migration writes nothing of the image. Every block type's supertag node carries the version of
-- the schema the store holds, and the schema the nodes build takes the highest of them, so each of
-- the eight block types goes to 19, not one alone; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it.
--
-- This migration requires 20261211221433_graph_supertags_check_branches and
-- 20261212000635_graph_supertags_plan_task_size_creatable_19 applied first, for the order of the
-- versions and the waiting type. The first moves the eight block types from 17 to 18, keeps on
-- `ask` the `waits_on_person: true` that 20261203111020_graph_supertags_ask_waits_on_person added,
-- and leaves `plan_role`, `check/ci_repo`, `check/branches` and `plan_task/issue` created from 19;
-- the second leaves `plan_task/size` created from 19. Run before either, this migration's 19s and
-- 20s would be written over. It sorts above both, so the runner, which applies pending migrations
-- in ascending order, runs it after them on every store. No migration after 20261212000635 writes
-- a type or attribute node.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
--
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this
-- file over a backfilled store with the rest of the pending migrations and checks the resulting
-- schema, node values and tuples, and
-- TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before, where it is the one pending migration.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the thirteen
-- nodes they name, and the inserts of the tuples take ROW EXCLUSIVE on graph_tuples. None blocks a
-- read, and no route or command writes a type or attribute node
-- (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go), so no request waits
-- on those row locks.
--
-- Rolling deploy. A build of version 12 to 18 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. It
-- knows no image link: it reads a document that holds one and drops the link from what it writes,
-- as it does on every write. No build before version 20, this one included, creates `plan_role`,
-- `ci_repo`, `branches` or `issue`, or writes `size` as a plain integer. The way back is the image
-- alone, and the store stays at version 19: a build of version 12 to 18 leaves a version
-- schema_migrations records and it has no file of as it is (pgmigrate.Reconcile) and installs the
-- store's schema at its own version, as above. A later return to this release finds the migration
-- recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go):
-- a second run all the same (the file applied by hand) sets each node to the same literal and
-- appends a second tuple of each moved value. Every row carries now(), the start of the runner's
-- transaction, so each node's newest `version` and `creatable_since` tuples order after the ones
-- 20261211221433 and 20261212000635 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a
-- node's tuples by `at` first); the `source_event` sentinel 0, since the migration records no
-- event; and a writer of its own, so a reader of the store can tell its rows from the seed's and
-- from the earlier type migrations'.

-- The version. Each update sets the node's whole attributes to a literal: what 20261211221433
-- left on it, with the version at 19 in place of 18, on `ask` the `waits_on_person` flag
-- 20261203111020 added and 20261211221433 kept, and on `plan_role` its `creatable_since` at 20 in
-- place of 19. `decision` and `reading` keep the `creatable_since` 15 that 20261211221433 left on
-- them. Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but those values. No two carry the same value, so each is a statement of its own. A
-- supertag that declares no block type carries no version and is left alone.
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
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 19, "position": 7, "since": 13, "creatable_since": 20}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attributes. Each attribute node is set to its whole attributes as a literal: what
-- 20261211221433 left on `check/ci_repo` and `plan_task/issue` and wrote on `check/branches`, and
-- what 20261212000635 left on `plan_task/size`, each with its `creatable_since` at 20 in place of
-- 19. Nothing but a migration writes an attribute node, so that is what each holds, and this
-- rewrites nothing but `creatable_since`; each node keeps the `made_at` and `made_by` the
-- migration that added it gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 20, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

update graph_nodes
set attributes = '{"kind": "string", "since": 18, "creatable_since": 20, "name": "branches", "store_name": "branches", "position": 9}'::jsonb
where kind = 'attribute' and id = 'check/branches';

update graph_nodes
set attributes = '{"kind": "minutes", "since": 16, "creatable_since": 20, "name": "size", "store_name": "size", "position": 6}'::jsonb
where kind = 'attribute' and id = 'plan_task/size';

update graph_nodes
set attributes = '{"kind": "issue", "since": 17, "creatable_since": 20, "name": "issue", "store_name": "issue", "position": 9}'::jsonb
where kind = 'attribute' and id = 'plan_task/issue';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 19 its row now carries, the newest
-- `creatable_since` tuples of `plan_role`, `check/ci_repo`, `check/branches`, `plan_task/size` and
-- `plan_task/issue` are the 20 their rows carry, and the earlier ones stay in each node's history.
-- The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/issue', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '20', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '19', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true);
