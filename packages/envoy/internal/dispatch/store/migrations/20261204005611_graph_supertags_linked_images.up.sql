-- 20261204005611_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 13 to 14. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 14 (the node's `attribute_versions`), and
-- declares version 14. A build of this release writes a linked image, so it creates up to 14, and
-- a page of an editor built before it, which presents version 13 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- do not change.
--
-- The raise keeps uncreatable the elements the earlier type migrations stage: the block types
-- `decision` and `reading`, `decision`'s eight attributes (`uncertainty`, `uncertainty_reason`,
-- `shaped`, `from_ask`, `replaced`, `decided_by`, `kept_by` and `kept_text_sum`) and `ask`'s
-- `shaped`, each read from version 12, which 20261129151022_graph_supertags_decision_reading
-- wrote, and the block type `plan_role`, read from version 13, which
-- 20261201075933_graph_supertags_plan_role wrote. A raise of the version by a change that is not an
-- element's writer sets that element's `creatable_since` to the new version plus one where it was
-- the new version or less, so none of them is created before the release that holds its writer.
-- This migration moves the `creatable_since` of each of their nodes from 14 to 15 and leaves its
-- `since` as it is: a store at version 14 whose nodes kept 14 would have every build of this
-- release create them. `plan_role`'s attribute nodes `plan_role/type` and `plan_role/model` carry
-- no versions of their own, so they stay as they are.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 14
-- installs version 13. The image's attributes are no node of the store: the nodes and marks of the
-- Proof schema, the attributes a node gives versions to among them, are the build's own, which the
-- server installs beside the store's types (pmdoc.Install), so this migration writes the types'
-- version and nothing of the image. This migration sorts above 20261201075933, which moves every
-- block type to 13, so the runner, which applies the pending migrations in ascending order, runs it
-- after that one on every store, and it moves them from 13 to 14.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each node it changes by an update of its primary key to
-- a literal, and each moved value as a literal tuple row, with no `on conflict`. It needs the
-- census's size exemptions, which a pending `create extension` or `create sequence` takes from
-- every later pending migration, so, as 20261201075933 does, it sorts above
-- 20261125125703_btree_gin and 20261129073743_pull_request_window_facts, and its release follows
-- the release of 20261201075933, whose release note requires legion-envoy-v35.69.0, the first
-- release that holds 20261129073743, to be applied first. The rows are stated here rather than
-- read from the file, since a migration states what the database held at one version and must not
-- change when the file does; TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it
-- leaves to the file. cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema
-- runs this file after a backfill, with the census at a one-byte limit, and
-- TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it over a
-- backfilled store of the release before (releaseBeforeLinkedImages in
-- cmd/dispatch/supertag_nodes_test.go), where it is the one pending type migration. The runner
-- applies the file once, in one transaction, and the triggers of 20261109051232 announce the
-- change at its commit; its tuple inserts are not repeatable, so it joins no second run
-- (typeMigrations in cmd/dispatch/supertag_nodes_test.go). Every tuple carries the transaction's
-- time, the `source_event` sentinel 0, since the migration records no event, and a writer of its
-- own, so a reader of the store can tell its rows from the seed's and from the earlier type
-- migrations'.
--
-- The way back is the image alone, and the store stays as it is. A build of the release before
-- leaves a version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile),
-- and installs a store schema above its own version at its own version (pmdoc.Install's
-- asOfVersion), so it serves its own version, 13, and keeps serving. It knows no image link: it
-- reads a document that holds one, drops the link from what it writes, as it does on every write,
-- and creates `decision`, `reading`, their attributes, `ask`'s `shaped` and `plan_role` no more
-- than before, whether their nodes hold `creatable_since` 14 or 15. A later return to this release
-- finds the migration recorded and runs nothing.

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
-- schema the nodes build takes the highest of them. Each of the eight block types moves to 14, so
-- every type node goes on carrying the version of the schema the store holds, as 20261201075933
-- left them at 13; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type that does not,
-- since the version served, the highest, would not show it. A bounded write sets a column to a
-- literal, so each node's whole attributes are written out: what 20261201075933 left on it, its
-- version moved from 13 to 14, and on `decision`, `reading` and `plan_role` their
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
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-linked-images"}'::jsonb, 0, null, true);
