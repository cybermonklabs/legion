-- 20261127114415_graph_supertags_plan_task_parent.up.sql
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:4e32b759bbe38e842c42b27c39682a58688d9c9d5362069bd3a388a018fad21c
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:6e5975d596939f60606fc313a8e8d522d8e01d42cfba890f72c204af9e940ff6
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:712ed011c1c081d3f490bb5c62a4dfc5ae8f1586bd9067d9d6d75a57fb2a5574
-- replaces: 20261127114415_graph_supertags_plan_task_parent.up.sql sha256:13443f6800206535813c88b8e0d2265a0ed59ba47c78a11df2e3882a674759eb
--
-- The block schema moves to version 7. `pmdoc/schema/blocks.json` gave the `plan_task` type a
-- fourth attribute, `parent`, a `block[]` declared after `steps` that a build reads from version 7
-- and creates from version 8, and raised the file's version from 6 to 7. A task block names the
-- block it stands under in `parent`, at most one. A build of this release reads a plan that holds
-- it and refuses to put it into a plan that holds none (pmdoc's refuseUncreatable); the next
-- release creates it. Version 6 is 20261125125701's, which every release from legion-envoy-v35.18.0
-- on ships, so this one takes 7. At 7 a build also creates `check`'s `subject` and
-- `program`, which 20261125125701 declared read from 6 and created from 7; their nodes stay as that
-- migration wrote them. A type is a node of the store, and the server installs the schema it
-- builds from those nodes, not the file, so the change reaches a store only as a migration: a type
-- changes by a migration, in the release of the binary that handles its version (20261109051232).
-- Without this one a binary built for version 7 installs version 6, whose `plan_task` declares no
-- `parent`, so a plan that holds one is a document this build cannot read.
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
-- value, at version 7.
--
-- The way back is the image alone, and the store stays as it is. A build of the release before
-- leaves a version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile),
-- and installs a store schema above its own version at its own version (pmdoc.Install's
-- asOfVersion), so it serves version 6 and keeps serving. No build of this release puts `parent`
-- into a plan that holds none, so a plan holds one only where a build that creates it wrote it.
-- The release before reads such a plan as holding an element it does not know
-- (pmdoc.ErrUnknownElement), which the document routes answer 409 DOC_NEWER_CONTENT. A later
-- return to this release finds the migration recorded and runs nothing.
--
-- The change is stated here as rows rather than read from the file, for the reason the seed
-- copies its text in: a migration states what the database held at one version and must not
-- change when the file does. What it leaves is what the seed would build from the file as it
-- stands at version 7. TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the store that
-- every migration leaves to the file as it stands now: the attribute nodes field by field, and
-- every block type's node to the file's version (requireEveryBlockTypeCarriesTheFilesVersion).
-- That check still covers the `plan_task/parent` node as this file writes it in every field but
-- its position, since the file still declares `parent` so. 20261222135642 places `attests` at 2
-- and moves this node from position 3 to 4, and the check holds it to 4, its place in the file
-- now. It does not cover the type nodes this file moves to version 7: each later type migration
-- that moves the version writes them again, and no test holds them to the version-7 file. So the
-- body's comment above the updates of graph_nodes, that requireEveryBlockTypeCarriesTheFilesVersion
-- "fails naming a type that does not", no longer holds for a type this file would leave out:
-- 20261128205540 moves every block type again.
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
-- Apply `20261125125701` first.
--
-- The body's comment "(the census says why)" above the updates of graph_nodes names the
-- pre-deploy migration census, which held a migration to bounded writes when this file was
-- written. Dispatch has no such census now, and no check holds this file to bounded writes. The
-- runner's lock timeouts bound this migration's lock waits (internal/pgmigrate/doc.go, "Lock waits
-- and retries"), and before merge pgmigrate.CheckEdits, which CI's edited_migrations test runs,
-- refuses a change of its statements.

-- The attribute node. Its id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, `{"kind": "block[]", "since":
-- 7, "creatable_since": 8}`, with its name, its store name and its position beside it. `parent`
-- is the name of no base attribute, so its store name is its own name
-- (pmdoc/schemanodes.StoreName). The position is its place among the type's attributes when this
-- file was written, counted from 0: serves, needs and steps held 0 to 2, so parent took 3.
-- 20261222135642 later placed `attests` at 2 and moved parent to 4.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/parent', 'attribute', 'project', 'live',
        '{"kind": "block[]", "since": 7, "creatable_since": 8, "name": "parent", "store_name": "parent", "position": 3}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, the `attribute_of` tuple that ties it to `plan_task` (a reader of the schema follows
-- this tuple, never the spelling of the node's id, so without it the node is no attribute of any
-- type), and a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text. Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/parent', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'creatable_since', 'value', '8', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'position', 'value', '3', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'since', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'store_name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true);

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each one moves to 7, not `plan_task` alone,
-- so every type node goes on carrying the version of the schema the store holds, as
-- 20261125125701 left them; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type that
-- does not, since the version served, the highest, would not show it.
-- A bounded write sets a column to a literal, so each node's whole
-- attributes are written out: what 20261125125701 left on it, its version moved from 6 to 7.
-- Nothing but a migration writes a type node, so that is what each holds, and this rewrites
-- nothing but the version (the census says why). A supertag that declares no block type carries
-- no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 7, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 7, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 7, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 7 its row now carries, and the earlier ones stay
-- in its history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '7', now(), '{"kind": "system", "id": "block-schema-plan-task-parent"}'::jsonb, 0, null, true);
