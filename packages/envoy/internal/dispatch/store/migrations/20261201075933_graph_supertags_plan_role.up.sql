-- 20261201075933_graph_supertags_plan_role.up.sql
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:de1fcf5c1e8dd0b683c085cf48a98a88396baadceba41fb4b4d94f35ff9dcc3a
-- replaces: 20261201075933_graph_supertags_plan_role.up.sql sha256:0f2a971b7207506d42078f7ddf5f633fd3c7495bd5bb046dea57f7ad8d1cee0c
--
-- The block schema moves from version 12 to 13. `pmdoc/schema/blocks.json` gives the schema an
-- eighth typed block type, `plan_role`, declared last, after `reading`, whose content is `block+`
-- and whose two attributes are the strings `type` and `model`, each with the default "", a type a
-- build reads from version 13 and creates from version 14, and declares version 13. A
-- `plan_role` block is a role an owner's plan defines: the block's id is the role's name, `type`
-- the type of its step, `model` its model and its text its prompt. A build of this release reads a
-- document that holds one and refuses to put one into a document that holds none (pmdoc's
-- refuseUncreatable); the next release creates it.
--
-- The raise keeps uncreatable the elements 20261129151022_graph_supertags_decision_reading
-- stages: the block types `decision` and `reading`, `decision`'s eight attributes (`uncertainty`,
-- `uncertainty_reason`, `shaped`, `from_ask`, `replaced`, `decided_by`, `kept_by` and
-- `kept_text_sum`) and `ask`'s `shaped`, each read from version 12. A raise of the version by a
-- change that is not an element's writer sets that element's `creatable_since` to the new version
-- plus one where it was the new version or less, so none of them is created before the release
-- that holds the pass that writes their nodes. This migration moves the `creatable_since` of each
-- of their nodes from 13 to 14 and leaves its `since` at 12: a store at version 13 whose nodes
-- kept 13 would have every build of this release create them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 13
-- installs version 12, which declares no `plan_role`. This migration sorts above 20261129151022,
-- which moves every block type to 12, so the runner, which applies the pending migrations in
-- ascending order, runs it after that one on every store, and it moves them from 12 to 13.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each node and its tuples as literal rows, with no `on
-- conflict`, and each type or attribute node it changes by an update of its primary key to a
-- literal. It needs the census's size exemptions, which a pending `create extension` takes from
-- every later pending migration, so, as 20261127114415 does, it sorts above
-- 20261125125703_btree_gin, whose release note requires its release to be applied before any
-- release that holds a later migration. It also sorts above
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
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it over a
-- backfilled store of the release before (releaseBeforePlanRole in
-- cmd/dispatch/supertag_nodes_test.go), where it is the one pending type migration. The runner
-- applies the file once, in one transaction, and the triggers of 20261109051232 announce the
-- change at its commit; its inserts are not repeatable, so it joins no second run (typeMigrations
-- in cmd/dispatch/supertag_nodes_test.go), and a run by hand stops at its first insert, on
-- graph_nodes' primary key (kind, id), and writes nothing. Every row carries the transaction's
-- time, the `source_event` sentinel 0, since the migration records no event, and a writer of its
-- own, so a reader of the store can tell its rows from the seed's and from the earlier type
-- migrations'.
--
-- The way back is the image alone, and the store stays as it is. A build of the release before
-- leaves a version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile),
-- and installs a store schema above its own version at its own version (pmdoc.Install's
-- asOfVersion), so it serves its own version, 12, which leaves `plan_role` out, and keeps serving.
-- No build of this release puts `plan_role` into a document that holds none, so a document holds
-- one only where a build that creates it, at version 14 or later, wrote it. The release before
-- reads such a document as holding an element it does not know (pmdoc.ErrUnknownElement), which
-- the document routes answer 409 DOC_NEWER_CONTENT. It reads `decision`, `reading`, their
-- attributes and `ask`'s `shaped` from version 12 and creates none of them at 12, whether their
-- nodes hold `creatable_since` 13 or 14. A later return to this release finds the migration
-- recorded and runs nothing.
--
-- The `plan_role/type` and `plan_role/model` nodes have no separate element-version fields;
-- the 13/14 gates belong to the `plan_role` type. Each update sets the whole `attributes` of a
-- type node to what `20261129151022` left, with the version raised and `creatable_since` raised
-- for `decision` and `reading` as described above.
--
-- `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` runs `pgmigrate.Census`
-- for this file after applying the migrations through `20261129073743`.

-- The type node. Its attributes are what the seed builds for a type of the file, with what
-- 20261115130000 adds for a type that says from which version a build reads and creates it:
-- `block_type`, its content and its render, the schema's version, 13, its position among the
-- file's types counted from 0 (callout, ask, requirement, plan_task and check hold 0 to 4, and
-- 20261129151022 gives decision 5 and reading 6, so plan_role holds 7), its `since`, 13, and its
-- `creatable_since`, 14.
--
-- Migration `20261201075933` requires `20261129151022` to be applied first.
-- It adds the typed block `plan_role`, after `reading`, with its `type` and `model` attribute
-- nodes, read from version 13 and created from version 14, and moves every block type from 12 to
-- 13, writing on each type node the attributes `20261129151022` left on it but the version.
-- It moves `creatable_since` from 13 to 14 on `decision` and `reading` and on the attribute nodes
-- of `decision`'s eight attributes and `ask`'s `shaped`, which `20261129151022` wrote, and leaves
-- their `since` at 12, so a build at version 13 creates none of them: a raise of the version by a
-- change that is not an element's writer sets that element's `creatable_since` to the new version
-- plus one.
-- It also requires `20261129073743_pull_request_window_facts` to be applied first: that
-- migration's `create sequence` takes the census's size exemptions from every later pending
-- migration, as `btree_gin`'s `create extension` does, so its release, `legion-envoy-v35.69.0`, is
-- applied before this one, and
-- `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes this migration's
-- census with the migrations through `20261129073743` applied first.
-- `TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema` runs it, `20261201081635`
-- and `20261201193844` over a backfilled store of the release before (`releaseBeforePlanRole` in
-- `supertag_nodes_test.go`), where the three are the pending type migrations: the census at a
-- one-byte table limit must judge all three and admit each for bounded writes, and the store they
-- leave must build the file's schema.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('supertag', 'plan_role', 'supertag', 'project', 'live',
        '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 7, "since": 13, "creatable_since": 14}'::jsonb,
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
       ('supertag', 'plan_role', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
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

-- The staged attributes. Each of the nine attribute nodes 20261129151022 wrote, `decision`'s eight
-- and `ask/shaped`, is set to its whole attributes, as a bounded write sets a column to a literal:
-- what 20261129151022 wrote on it, its `creatable_since` moved from 13 to 14. Nothing but a
-- migration writes an attribute node, so that is what each holds, and this rewrites nothing but
-- `creatable_since` (the census says why). No two carry the same value, so each is a statement of
-- its own, and each node keeps the `made_at` and `made_by` 20261129151022 gave it. The type nodes
-- `decision` and `reading` take their 14 with the version below.
update graph_nodes
set attributes = '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 14, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty';

update graph_nodes
set attributes = '{"kind": "string", "since": 12, "creatable_since": 14, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty_reason';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 14, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb
where kind = 'attribute' and id = 'decision/shaped';

update graph_nodes
set attributes = '{"kind": "ask", "since": 12, "creatable_since": 14, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb
where kind = 'attribute' and id = 'decision/from_ask';

update graph_nodes
set attributes = '{"kind": "bool", "default": false, "since": 12, "creatable_since": 14, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb
where kind = 'attribute' and id = 'decision/replaced';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb
where kind = 'attribute' and id = 'decision/decided_by';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb
where kind = 'attribute' and id = 'decision/kept_by';

update graph_nodes
set attributes = '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 14, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb
where kind = 'attribute' and id = 'decision/kept_text_sum';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 14, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb
where kind = 'attribute' and id = 'ask/shaped';

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the seven other block types moves to
-- 13, not `plan_role` alone, so every type node goes on carrying the version of the schema the
-- store holds, as 20261129151022 left them at 12; requireEveryBlockTypeCarriesTheFilesVersion fails
-- naming a type that does not, since the version served, the highest, would not show it. A bounded
-- write sets a column to a literal, so each node's whole attributes are written out: what
-- 20261129151022 left on it, its version moved from 12 to 13, and on `decision` and `reading` their
-- `creatable_since` moved from 13 to 14. Nothing but a migration writes a type node, so that is what
-- each holds, and this rewrites nothing but those values (the census says why). A supertag that
-- declares no block type carries no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 13, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 5, "since": 12, "creatable_since": 14}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 6, "since": 12, "creatable_since": 14, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each node's newest `version` and `creatable_since` tuples are the 13 and the 14 its row now
-- carries, and the earlier ones stay in its history. The tuples carry this migration's writer and
-- its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-plan-role"}'::jsonb, 0, null, true);
