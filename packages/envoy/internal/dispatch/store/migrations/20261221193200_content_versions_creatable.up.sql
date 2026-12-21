-- 20261221193200_content_versions_creatable.up.sql
--
-- Block schema 20 reads a requirement, plan task, check or reading whose children keep `block+`,
-- the wider content rule, and break the type's own `paragraph+`, and this release creates one too.
-- This moves the `creatable_since` of each of the four types' `content_versions` entry from null
-- to 20: `"content_versions": {"block+": {"since": 20, "creatable_since": 20}}`. A build at
-- version 20 then creates the shape, a block of the four types holding a list or any block a
-- decision holds, where the creation hold allows a document's first one; a null keeps it created by
-- no build at any version. It changes nothing else: each type keeps `paragraph+` as its content
-- rule, its own `since` and `creatable_since`, and the version 20 that
-- 20261221190000_graph_supertags_content_versions set on every block type, and no other type or
-- attribute node moves.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles it (20261109051232). The rows are stated here rather than read from the file, since
-- a migration states what the database held at one version and must not change when the file
-- does; TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to
-- `pmdoc/schema/blocks.json`, and TestTheContentVersionsMigrationOverTheReleaseBeforeLeavesTheFilesSchema
-- in cmd/dispatch/supertag_nodes_test.go applies it, after 20261221190000, over a backfilled store
-- of the release before.
--
-- This migration requires 20261221190000_graph_supertags_content_versions applied first: each
-- update writes back the whole attributes 20261221190000 left on its node, with the entry's
-- `creatable_since` at 20 in place of null, `reading`'s parents among them. It sorts above
-- 20261221190000, so the runner, which applies pending migrations in ascending order, runs it
-- after that one on every store. No migration between the two writes a type or attribute node.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the four nodes
-- they name, by primary key; the insert of the tuples takes ROW EXCLUSIVE on graph_tuples. None
-- blocks a read, and no route or command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks. It reads no table
-- and rewrites no application row.
--
-- Rolling deploy. A build of version 12 to 19 reads a store above its own version with the read
-- that skips a key its build does not declare (schemanodes' schemaReadOptions), so it skips
-- `content_versions` whatever its `creatable_since`, and keeps the four types at `paragraph+`: it
-- reads a document that holds the shape as a document outside its schema, and the storage guard
-- (20261221193000) refuses its writes to a document whose read floor is above its version. A
-- process of this release that installed the store between the commit of 20261221190000 and this
-- one's reads the shape and creates none until this commit announces the move. The way back is the
-- image alone, and the store keeps the entries created from 20: the build before reads them as
-- above, and a later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction under the runner's lock and
-- statement timeouts, and the triggers of 20261109051232 announce the change at its commit, so every
-- running server installs it at once. It joins no second run (typeMigrations in
-- cmd/dispatch/supertag_nodes_test.go); a manual second run appends a second tuple of each value
-- and leaves the nodes as they were. Every row carries now(), the start of the runner's
-- transaction; the `source_event` sentinel 0, since the migration records no event; and a writer of
-- its own, so a reader of the store can tell its rows from the earlier type migrations'.

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 20, "creatable_since": 20}}, "render": "host", "version": 20, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 20, "creatable_since": 20}}, "render": "host", "version": 20, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 20, "creatable_since": 20}}, "render": "host", "version": 20, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "content_versions": {"block+": {"since": 20, "creatable_since": 20}}, "render": "host", "version": 20, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

-- Each type's newest `content_versions` tuple is the entry its row now carries, as Postgres prints
-- the jsonb value (requireTypeNodeValuesAreTheirTuples compares the two); the null entry stays in
-- each node's history.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'check', 'content_versions', 'value', '{"block+": {"since": 20, "creatable_since": 20}}', now(), '{"kind": "system", "id": "block-schema-content-versions-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'content_versions', 'value', '{"block+": {"since": 20, "creatable_since": 20}}', now(), '{"kind": "system", "id": "block-schema-content-versions-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'content_versions', 'value', '{"block+": {"since": 20, "creatable_since": 20}}', now(), '{"kind": "system", "id": "block-schema-content-versions-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'content_versions', 'value', '{"block+": {"since": 20, "creatable_since": 20}}', now(), '{"kind": "system", "id": "block-schema-content-versions-creatable"}'::jsonb, 0, null, true);
