-- 20261222210100_content_versions_creatable.up.sql
--
-- Block schema 23 reads a requirement, plan task, check or reading whose children keep `block+`,
-- the wider content rule, and break the type's own `paragraph+`, and this release creates one too.
-- This moves the `creatable_since` of each of the four types' `content_versions` entry from null
-- to 23: `"content_versions": {"block+": {"since": 23, "creatable_since": 23}}`. A build at
-- version 23 then creates the shape, a block of the four types holding a list or any block a
-- decision holds; a null keeps it created by no build at any version. It changes nothing else:
-- each type keeps `paragraph+` as its content rule, its own `since` and `creatable_since`, and the
-- version 23 that 20261222210000_graph_supertags_content_versions set on every block type, and no
-- other type or attribute node moves.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles it (20261109051232). The value is stated here rather than read from the file, since
-- a migration states what the database held at one version and must not change when the file
-- does; TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to
-- `pmdoc/schema/blocks.json`, and TestTheContentVersionsMigrationOverTheReleaseBeforeLeavesTheFilesSchema
-- in cmd/dispatch/supertag_nodes_test.go applies it, after 20261222210000, over a backfilled store
-- of the release before.
--
-- This migration requires 20261222210000_graph_supertags_content_versions applied first: it sets
-- the `creatable_since` of the entry 20261222210000 wrote, with jsonb_set, and leaves every other
-- attribute of the node as it was. It sorts above 20261222210000, so the runner, which applies
-- pending migrations in ascending order, runs it after that one on every store. No migration
-- between the two writes a type or attribute node.
--
-- Locks. The update takes ROW EXCLUSIVE on graph_nodes and a row lock on each of the four nodes it
-- changes; the insert of the tuples takes ROW EXCLUSIVE on graph_tuples. None blocks a read, and
-- no route or command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks. It reads no other
-- table and rewrites no application row.
--
-- Rolling deploy. A build of version 12 to 22 reads a store above its own version with the read
-- that skips a key its build does not declare (schemanodes' schemaReadOptions), so it skips
-- `content_versions` whatever its `creatable_since`, and keeps the four types at `paragraph+`: it
-- reads a document that holds the shape as a document outside its schema. A process of this
-- release that installed the store between the commit of 20261222210000 and this one's reads the
-- shape and creates none until this commit announces the move. The way back is the image alone,
-- and the store keeps the entries created from 23: the build before reads them as above, and a
-- later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction under the runner's lock and
-- statement timeouts, and the triggers of 20261109051232 announce the change at its commit, so every
-- running server installs it at once. The update skips an entry whose `creatable_since` is already
-- a number, so a manual second run changes no node and appends no tuple. Each type's newest
-- `content_versions` tuple is the entry its row now carries, as Postgres prints the jsonb value
-- (requireTypeNodeValuesAreTheirTuples compares the two), and the null entry stays in each node's
-- history. Every row carries now(), the start of the runner's transaction; the `source_event`
-- sentinel 0, since the migration records no event; and a writer of its own, so a reader of the
-- store can tell its rows from the earlier type migrations'.

with creatable as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{content_versions,block+,creatable_since}', '23'::jsonb)
    where kind = 'supertag' and id in ('check', 'plan_task', 'reading', 'requirement')
      and jsonb_typeof(attributes #> '{content_versions,block+,creatable_since}') = 'null'
    returning id, attributes->'content_versions' as entry
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'content_versions', 'value', entry::text, now(),
       '{"kind": "system", "id": "block-schema-content-versions-creatable"}'::jsonb, 0, null, true
from creatable order by id;
