-- 20261128205540_graph_supertags_plan_task_owner.up.sql
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:632763163a4558f5cf7649f4ad2ccf1ac2697c07f4f3ac98d74159c325b3514a
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:ecdc2eb242295b8640755670d748a0dfdafcc98935219b994060cb473344a828
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:83795bd5bb0c8ccef9b64addbe6cffad6407dd6e09439774dec21e9b80a2d67a
-- replaces: 20261128205540_graph_supertags_plan_task_owner.up.sql sha256:96a11c98b11793dc66cc0f4d30da84c77bf0eb7949b0747c44db96fed7056465
--
-- The block schema moves to version 8. `pmdoc/schema/blocks.json` gave the `plan_task` type a
-- fifth attribute, `owner`, a `string` declared after `parent` that a build reads from version 8
-- and creates from version 9, and raised the file's version from 7 to 8. A task block names the
-- role of its task's sub-owner in `owner`. A build of this release reads a plan that holds it and
-- refuses to put it into a plan that holds none (pmdoc's refuseUncreatable); the next release
-- creates it. Version 7 is 20261127114415's, so this one takes 8. At 8 a build also creates
-- `plan_task`'s `parent`, which 20261127114415 declared read from 7 and created from 8; this file
-- leaves its node as that migration wrote it, and 20261222135642 later moves it from position 3 to
-- 4. A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration: a type changes by a migration,
-- in the release of the binary that handles its version (20261109051232). Without this one a
-- binary built for version 8 installs version 7, whose `plan_task` declares no `owner`, so a plan
-- that holds one is a document this build cannot read.
--
-- It is written after the store's backfill, as 20261123080000 is, and writes the node and its
-- tuples as literal rows, with no `on conflict`, and each block type's supertag node by an update
-- of its primary key to a literal. TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema
-- runs this file, and every migration after it, over a backfilled store and holds the resulting
-- schema to the file as it stands now.
--
-- It runs once, as the runner applies every file: its inserts are not repeatable, so it joins no
-- second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go). A second run all the same
-- (the file applied by hand) has no runner transaction around it. It fails at its first
-- statement, the insert into graph_nodes, on that table's primary key (kind, id). With psql's
-- ON_ERROR_STOP, or under its --single-transaction, it has written nothing. With neither, psql
-- runs every statement after the failure: the tuples, which fall under no unique key at
-- `source_event` 0, are added again, and each update below sets its type node back to this file's
-- value, at version 8.
--
-- The way back is the image alone, and the store stays as it is. A build of the release before
-- leaves a version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile),
-- and installs a store schema above its own version at its own version (pmdoc.Install's
-- asOfVersion), so it serves version 7 and keeps serving. No build of this release puts `owner`
-- into a plan that holds none, so a plan holds one only where a build that creates it wrote it.
-- The release before reads such a plan as holding an element it does not know
-- (pmdoc.ErrUnknownElement), which the document routes answer 409 DOC_NEWER_CONTENT. A later
-- return to this release finds the migration recorded and runs nothing.
--
-- The change is stated here as rows rather than read from the file, for the reason the seed
-- copies its text in: a migration states what the database held at one version and must not
-- change when the file does. What it leaves is what the seed would build from the file as it
-- stands at version 8. TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the store that
-- every migration leaves to the file as it stands now: the attribute nodes field by field, and
-- every block type's node to the file's version (requireEveryBlockTypeCarriesTheFilesVersion).
-- That check still covers the `plan_task/owner` node as this file writes it in every field but its
-- position, since the file still declares `owner` so. 20261222135642 places `attests` at 2 and
-- moves this node from position 4 to 5, and the check holds it to 5, its place in the file now. It
-- does not cover the type nodes this file moves to version 8: each later type migration that moves
-- the version writes them again, and no test holds them to the version-8 file. So the body's
-- comment above the updates of graph_nodes, that requireEveryBlockTypeCarriesTheFilesVersion
-- "fails naming a type that does not", no longer holds for a type this file would leave out:
-- 20261129030553 moves every block type again.
--
-- The runner applies a migration in one transaction, so the commit is the one moment the schema
-- changes: a server reads the new attribute and the new version together, or neither. The
-- triggers of 20261109051232 announce the change once, at that commit, however many rows it
-- writes, and every running server installs the schema the nodes then build. now() is the
-- transaction's start, so every row this file inserts carries one time. The migration records no
-- event, so every row it inserts carries the `source_event` sentinel 0 and a writer of its own, so
-- a reader of the store can tell those rows from the seed's and from the earlier type migrations'.
-- A type node it updates keeps the `made_at`, `made_by` and `source_event` it had.
--
-- Apply `20261127114415` first; this file advances the schema it leaves at version 7.
--
-- The body's comment "(the census says why)" above the updates of graph_nodes names the
-- pre-deploy migration census, which held a migration to bounded writes when this file was
-- written. Dispatch has no such census now, and no check holds this file to bounded writes. The
-- runner's lock timeouts bound this migration's lock waits (internal/pgmigrate/doc.go, "Lock waits
-- and retries"), and before merge pgmigrate.CheckEdits, which CI's edited_migrations test runs,
-- refuses a change of its statements.

-- The attribute node. Its id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, `{"kind": "string", "since": 8,
-- "creatable_since": 9}`, with its name, its store name and its position beside it. `owner` is
-- the name of no base attribute, so its store name is its own name
-- (pmdoc/schemanodes.StoreName). The position is its place among the type's attributes when this
-- file was written, counted from 0: serves, needs, steps and parent held 0 to 3, so owner took 4.
-- 20261222135642 later placed `attests` at 2 and moved owner to 5.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/owner', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 8, "creatable_since": 9, "name": "owner", "store_name": "owner", "position": 4}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text. Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/owner', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'creatable_since', 'value', '9', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'name', 'value', 'owner', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'position', 'value', '4', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'since', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/owner', 'store_name', 'value', 'owner', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 8, not `plan_task` alone,
-- so every type node goes on carrying the version of the schema the store holds, as
-- 20261127114415 left them; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type that
-- does not, since the version served, the highest, would not show it.
-- A bounded write sets a column to a literal, so each node's whole
-- attributes are written out: what 20261127114415 left on it, its version moved from 7 to 8.
-- Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but the version (the census says why). A supertag that declares no block type carries
-- no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 8, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 8, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 8, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 8 its row now carries, and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-owner"}'::jsonb, 0, null, true);
