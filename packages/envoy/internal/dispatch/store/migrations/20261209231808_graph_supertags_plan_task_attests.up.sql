-- 20261209231808_graph_supertags_plan_task_attests.up.sql
--
-- The block schema moves from version 15 to 16. `pmdoc/schema/blocks.json` gives the `plan_task`
-- type a seventh attribute, `attests`, a `block[]` declared after `merges` whose targets are
-- `plan_task` blocks of the task's own document, as `needs`'s are: the tasks whose implementation
-- the steps of a task with no implementation step attest, where they are not every task it needs.
-- A build reads it from version 15 and creates it from version 16. So a build of the release
-- before, at version 15, reads a plan that holds it once it installs the store this migration
-- leaves (pmdoc.Install keeps each element whose since is at or below its own version), and
-- refuses to put it into a plan that holds none, and a build of this release creates it.
--
-- The raise keeps uncreatable the elements version 16 stages: the type `plan_role`, read from
-- version 13, and `check`'s attribute `ci_repo`, read from version 14. A raise of the version by a
-- change that is not an element's writer sets that element's `creatable_since` to the new version
-- plus one where it stands at the new version or below, and this release writes neither: the file
-- creates each from version 17. This migration moves the `creatable_since` of the type node
-- `plan_role` and of the attribute node `check/ci_repo` from 16 to 17 and leaves their `since` as
-- it was: a store at version 16 whose nodes kept 16 would have every build of this release create
-- them. `plan_role`'s attributes `type` and `model` carry no element versions and follow their
-- type, so their nodes stay as 20261201075933 wrote them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 16
-- installs version 15, whose `plan_task` declares no `attests`. Every block type's supertag node
-- carries the version of the schema the store holds, and the schema the nodes build takes the
-- highest of them, so each of the eight block types goes to 16, not `plan_task` alone;
-- requireEveryBlockTypeCarriesTheFilesVersion in cmd/dispatch/supertag_nodes_test.go fails naming a
-- type that does not.
--
-- This migration requires 20261203111020_graph_supertags_ask_waits_on_person applied first, for
-- the attributes of the type node `ask`: that migration added `waits_on_person` to it, and this one
-- writes the node's whole attributes, `waits_on_person` among them. The other seven type nodes and
-- `check/ci_repo` hold what 20261201193844_graph_supertags_version_15 left; no migration between
-- it and this one writes a supertag or attribute node but 20261203111020's write of `ask`.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes the attribute node and each tuple as a literal row, with
-- no `on conflict`, and each type or attribute node it changes by an update of its primary key to
-- a literal, and it reads no row to write one.
--
-- Release order. This migration's release follows legion-envoy-v35.142.0, the first release that
-- holds 20261207023303_graph_nodes_hidden, and with it every migration below that one. graph_tuples
-- carries the question map's three triggers (20261203165025_question_revisions_graph_tuples_triggers),
-- which are not on the census's reviewed list, so the census admits this migration's insert into
-- graph_tuples only where it proves that none of them runs for it (pgmigrate's
-- questionTriggersUnfired). That proof reads each earlier pending migration (pgmigrate's
-- questionEarlier) and refuses this one while any of them creates or replaces a function, a
-- trigger or a view, or names graph_nodes, the other table this migration writes, in a statement
-- that is not an insert or an update it reads whole. 20261203165018 to 20261203165027 create the
-- question map's functions and triggers, 20261203165024 among them on graph_nodes, and the
-- migrations after them create functions and triggers up to
-- 20261206140100_refs_forms_store_relay_trigger, first in legion-envoy-v35.138.0.
-- 20261207023303, first in legion-envoy-v35.142.0, is an ordinary concurrent index that no later
-- migration's schema depends on, but its `create index` names graph_nodes, so the proof refuses
-- this migration while it is pending too. Over a store where any of them is pending, the census
-- refuses this migration where graph_nodes or graph_tuples is above its limit. The migrations that
-- sort between 20261207023303 and this one, 20261207080200_issues_in_flight_projects,
-- 20261207080201_drop_issues_in_flight and 20261207134734_event_write_ids, name neither table and
-- make no function, trigger or view, so a store of a release from legion-envoy-v35.142.0 on meets
-- this migration admitted. cmd/dispatch's appliedBeforeLaterMigrations holds that prefix.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file
-- after a backfill, with the census at a one-byte limit, and
-- TestTheAttestsTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it over a backfilled
-- store of the release before, where it is the one pending type migration.
--
-- Locks. The insert of the node and the updates take ROW EXCLUSIVE on graph_nodes and a row lock
-- on each of the ten nodes they name; the insert of the tuples takes ROW EXCLUSIVE on
-- graph_tuples. Neither blocks a read, and no route or command writes a type or attribute node
-- (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go), so no request waits
-- on those row locks.
--
-- Rolling deploy. A build of version 15 installs the store's schema, at version 16, at its own
-- version (pmdoc.Install, asOfVersion): it keeps `attests`, whose since is 15, with its
-- `creatable_since` of 16, so it reads a plan this build writes with `attests` and creates none,
-- and it keeps `plan_role` and `ci_repo` with their `creatable_since` of 17, which it creates no
-- more than it did. A build of version 14 or below leaves `attests` out, so a plan that holds it is
-- a document it does not read (pmdoc.ErrUnknownElement, answered 409 DOC_NEWER_CONTENT). Neither
-- this build nor a build of version 15 creates `plan_role` or `ci_repo`, so a document holds one
-- only where a build of version 17 or later wrote it. The way back is the image alone, and the
-- store stays at version 16: a build of version 15 leaves a version schema_migrations records and
-- it has no file of as it is (pgmigrate.Reconcile) and installs the store's schema at its own
-- version, as above. A later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once: a server reads the new attribute and the new version together, or neither. Its
-- inserts are not repeatable, so it joins no second run (typeMigrations in
-- cmd/dispatch/supertag_nodes_test.go): a second run all the same (the file applied by hand) stops
-- at its first insert, on graph_nodes' primary key (kind, id), and the runner's one transaction
-- takes back everything it wrote. Every row carries now(), the start of the runner's transaction,
-- so each node's newest `version` and `creatable_since` tuples order after the ones 20261201193844
-- stamped (graphstore.AsOfOut orders a node's tuples by `at` first); the `source_event` sentinel 0,
-- since the migration records no event; and a writer of its own, so a reader of the store can tell
-- its rows from the seed's and from the earlier type migrations'.

-- The attribute node. Its id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, `{"kind": "block[]", "targets":
-- ["plan_task"], "scope": "document", "since": 15, "creatable_since": 16}`, with its name, its store
-- name and its position beside it, as the seed wrote `plan_task/needs`. `attests` is the name of no
-- base attribute, so its store name is its own name (pmdoc/schemanodes.StoreName). The position is
-- its place among the type's attributes, counted from 0: serves, needs, steps, parent, owner and
-- merges hold 0 to 5, so attests holds 6. A pointer's targets are read from this node at each read
-- (block_pointer_targets), so a plan task's `attests` links list only plan tasks.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/attests', 'attribute', 'project', 'live',
        '{"kind": "block[]", "targets": ["plan_task"], "scope": "document", "since": 15, "creatable_since": 16, "name": "attests", "store_name": "attests", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id), and a `value` tuple for each value its row
-- carries, whose kind is the value's name and whose far end is the value as text: a JSON array as
-- its text, as the seed writes `needs`'s targets, `["plan_task"]`.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/attests', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'name', 'value', 'attests', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'scope', 'value', 'document', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'store_name', 'value', 'attests', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/attests', 'targets', 'value', '["plan_task"]', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true);

-- The version. A bounded write sets a column to a literal, so each node is set to its whole
-- attributes: what 20261201193844 left on it, and on `ask` what 20261203111020 left, with the
-- version at 16 in place of 15, and on `plan_role` its `creatable_since` at 17 in place of 16.
-- `decision` and `reading` keep the `creatable_since` 15 that 20261201081635 gave them. Nothing
-- but a migration writes a type node, so that is what each holds, and this rewrites nothing but
-- those values (the census says why). No two carry the same value, so each is a statement of its
-- own. A supertag that declares no block type carries no version and is left alone.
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

-- The staged attribute. The attribute node `check/ci_repo` is set to its whole attributes, as a
-- bounded write sets a column to a literal: what 20261201193844 left on it, its `creatable_since`
-- at 17 in place of 16. Nothing but a migration writes an attribute node, so that is what it holds,
-- and this rewrites nothing but `creatable_since` (the census says why); the node keeps the
-- `made_at` and `made_by` 20261201081635 gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 17, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 16 its row now carries, the newest
-- `creatable_since` tuples of `plan_role` and `check/ci_repo` are the 17 their rows carry, and the
-- earlier ones stay in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-plan-task-attests"}'::jsonb, 0, null, true);
