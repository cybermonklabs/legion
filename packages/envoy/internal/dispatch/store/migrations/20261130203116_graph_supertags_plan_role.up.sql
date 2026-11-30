-- 20261130203116_graph_supertags_plan_role.up.sql
--
-- The block schema moves from version 11 to 12. `pmdoc/schema/blocks.json` gave the schema a
-- sixth typed block type, `plan_role`, declared last, after `check`, whose content is `block+` and
-- whose two attributes are the strings `type` and `model`, each with the default "", a type a
-- build reads from version 12 and creates from version 13, and raised the file's version to 12. A
-- `plan_role` block is a role an owner's plan defines: the block's id is the role's name, `type`
-- the type of its step, `model` its model and its text its prompt. A build of this release reads a
-- document that holds one and refuses to put one into a document that holds none (pmdoc's
-- refuseUncreatable); the next release creates it. At 12 a build also creates `plan_task`'s
-- `merges`, which 20261129030553_graph_supertags_plan_task_merges wrote as the attribute node
-- `plan_task/merges` with `creatable_since` 12; this migration leaves that node as it is. A type
-- is a node of the store, and the server installs the schema it builds from those nodes, not the
-- file, so the change reaches a store only as a migration, in the release of the binary that
-- handles its version (20261109051232): without this one a binary built for version 12 installs
-- version 11, which declares no `plan_role`. This migration sorts above 20261129030553, which
-- moves every block type to 11, so the runner, which applies the pending migrations in ascending
-- order, runs it after that one on every store, and it moves them from 11 to 12.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each node and its tuples as literal rows, with no `on
-- conflict`, and each block type's supertag node by an update of its primary key to a literal. It
-- needs the census's size exemptions, which a pending `create extension` takes from every later
-- pending migration, so, as 20261127114415 does, it sorts above 20261125125703_btree_gin, whose
-- release note requires its release to be applied before any release that holds a later
-- migration. It is named by the moment it was created, so it sorts above
-- 20261129203708_pull_request_heads_open_unread, main's newest migration then, and above
-- 20261129073743_pull_request_window_facts, whose `create sequence`, a statement of a kind off the
-- census's keep-on list, takes the same exemptions from every later pending migration while it is
-- pending. Over a store where 20261129073743 is pending, the census therefore refuses this
-- migration where graph_nodes or graph_tuples is above its limit, so this migration's release note
-- requires legion-envoy-v35.69.0, the first release that holds 20261129073743, to be applied
-- first. The rows are stated here rather than read from the file, since a migration states what
-- the database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file
-- after a backfill, with the census at a one-byte limit, and
-- TestThePlanRoleTypeMigrationAfterTheTaskMergesOneLeavesTheFilesSchema runs it over a backfilled
-- store migrated through 20261129203708, the store of the release before, where it is the one
-- pending type migration. The runner applies the file once, in one transaction, and the triggers
-- of 20261109051232 announce the change at its commit; its inserts are not repeatable, so it joins
-- no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go), and a run by hand stops
-- at its first insert, on graph_nodes' primary key (kind, id), and writes nothing. Every row
-- carries the transaction's time, the `source_event` sentinel 0, since the migration records no
-- event, and a writer of its own, so a reader of the store can tell its rows from the seed's and
-- from the earlier type migrations'.
--
-- The way back is the image alone, and the store stays as it is. A build of the release before
-- leaves a version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile),
-- and installs a store schema above its own version at its own version (pmdoc.Install's
-- asOfVersion), so it serves its own version, 11, which leaves `plan_role` out, and keeps serving.
-- No build of this release puts `plan_role` into a document that holds none, so a document holds
-- one only where a build that creates it, at version 13 or later, wrote it. The release before
-- reads such a document as holding an element it does not know (pmdoc.ErrUnknownElement), which
-- the document routes answer 409 DOC_NEWER_CONTENT. It reads `plan_task`'s `merges` from version
-- 11, so a plan into which a build of this release put one stays a document it reads. A later
-- return to this release finds the migration recorded and runs nothing.

-- The type node. Its attributes are what the seed builds for a type of the file, with what
-- 20261115130000 adds for a type that says from which version a build reads and creates it:
-- `block_type`, its content and its render, the schema's version, 12, its position among the
-- file's types counted from 0 (callout, ask, requirement, plan_task and check hold 0 to 4, so
-- plan_role holds 5), its `since`, 12, and its `creatable_since`, 13.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'plan_role', 'supertag', 'project', 'live',
        '{"block_type": true, "content": "block+", "render": "host", "version": 12, "position": 5, "since": 12, "creatable_since": 13}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0);

-- The attribute nodes. Each id is `<supertag>/<store name>`, and each node's attributes are what
-- the seed builds for an attribute of the file: the attribute's own JSON, `{"kind": "string",
-- "default": ""}`, with its name, its store name and its position beside it. Neither `type` nor
-- `model` is the name of a base attribute, so each store name is its own name
-- (pmdoc/schemanodes/schemanodestest.StoreName). Their positions are their places among the
-- type's attributes, counted from 0: type holds 0 and model 1.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_role/type', 'attribute', 'project', 'live',
        '{"kind": "string", "default": "", "name": "type", "store_name": "type", "position": 0}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0),
       ('attribute', 'plan_role/model', 'attribute', 'project', 'live',
        '{"kind": "string", "default": "", "name": "model", "store_name": "model", "position": 1}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0);

-- Each node's facts as the tuples they are, as the seed states a type node's and an attribute
-- node's: its two base attributes, a `value` tuple for each value its row carries, whose kind is
-- the value's name and whose far end is the value as text (a string default "" is the empty
-- text), and for an attribute node the `attribute_of` tuple that ties it to `plan_role` (a reader
-- of the schema follows this tuple, never the spelling of the node's id, so without it the node is
-- no attribute of any type). Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'plan_role', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'block_type', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'content', 'value', 'block+', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'position', 'value', '5', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'attribute_of', 'supertag', 'plan_role', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'default', 'value', '', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'name', 'value', 'type', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'position', 'value', '0', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/type', 'store_name', 'value', 'type', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'attribute_of', 'supertag', 'plan_role', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'default', 'value', '', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'name', 'value', 'model', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'position', 'value', '1', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'plan_role/model', 'store_name', 'value', 'model', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the five other block types moves to 12,
-- not `plan_role` alone, so every type node goes on carrying the version of the schema the store
-- holds, as 20261129030553 left them at 11; requireEveryBlockTypeCarriesTheFilesVersion fails
-- naming a type that does not, since the version served, the highest, would not show it.
-- A bounded write sets a column to a literal, so each node's whole
-- attributes are written out: what 20261129030553 left on it, its version moved from 11 to 12.
-- Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but the version (the census says why). A supertag that declares no block type carries
-- no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 12, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 12, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 12 its row now carries, and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true);
