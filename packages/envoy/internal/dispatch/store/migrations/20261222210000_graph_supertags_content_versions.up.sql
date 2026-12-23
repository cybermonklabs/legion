-- 20261222210000_graph_supertags_content_versions.up.sql
--
-- The block schema moves from version 22 to 23. `pmdoc/schema/blocks.json` declares version 23, the
-- version of the release that reads a requirement, plan task, check or reading whose children keep
-- `block+`, the wider content rule, and break the type's own `paragraph+`. Each of the four types
-- keeps `paragraph+` as its content rule and its own `since` and `creatable_since`, and gains the
-- entry `"content_versions": {"block+": {"since": 23, "creatable_since": null}}`: a build reads such
-- a block from version 23 and no build creates one, at any version, while `creatable_since` is
-- null. 20261222210100_content_versions_creatable sets it to 23.
--
-- This raise is not the writer of the entry 20261222142100 staged for 23: `plan_task`'s
-- `pull_request`, read from 20. A raise of the version by a change that is not an element's writer
-- sets that element's creatable version to the new version plus one where it stands at the new
-- version or below, so this migration moves the `creatable_since` of `plan_task/pull_request` from
-- 23 to 24: no build of version 23 creates it. It moves no other element's numbers: `attests`,
-- `workspace` and the issue-tree form of `needs`, which 20261222142100 staged for 24, stay there.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232). Every block type's supertag node carries the version
-- of the schema the store holds, and the schema the nodes build takes the highest of them, so each
-- of the eight block types goes to 23, not one alone (requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go).
--
-- This migration requires 20261222142100_graph_supertags_plan_task_workspace applied first, for the
-- order of the versions and the staged entry, and it sorts above every migration that writes a type
-- or attribute node, so the runner, which applies pending migrations in ascending order, runs it
-- after them on every store. Each update sets the one attribute it changes with jsonb_set and leaves
-- every other attribute a node holds as an earlier migration left it: `ask`'s `waits_on_person`,
-- `reading`'s parents, `plan_task`'s attribute positions and the attributes `attests`,
-- `pull_request` and `workspace` among them.
--
-- The values are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file, and
-- TestTheContentVersionsMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight type
-- nodes and the attribute node they change; the inserts of the tuples take ROW EXCLUSIVE on
-- graph_tuples. None blocks a read, and no route or command writes a type node
-- (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go), so no request waits
-- on those row locks. It reads no other table and rewrites no application row. On a store that
-- carries the backlink-count triggers (20261221015408, 20261221015409), the update of the attribute
-- node marks every kept backlink count stale (backlink_pending 'everything'), as every attribute
-- node write does, so ask reads count live until the count workers fill the counts again.
--
-- Rolling deploy. A build of version 12 to 22 reads a store above its own version with the read that
-- skips a key its build does not declare (schemanodes' schemaReadOptions), so it skips
-- `content_versions`, installs the store's schema at its own version (pmdoc.Install) and keeps the
-- four types at `paragraph+`: it goes on refusing a list in any of them, and reads a document that
-- holds one as a document outside its schema. A build of 20 to 22 reads `pull_request` and creates
-- none, as before this migration. The way back is the image alone, and the store stays at version
-- 23: the build before reads it as above, and a later return to this release finds the migration
-- recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction under the runner's lock and
-- statement timeouts, and the triggers of 20261109051232 announce the change at its commit, so
-- every running server installs the new version at once. Each update skips a node that already
-- holds its value, so a manual second run changes no node and appends no tuple.
-- Every tuple is the value its node now carries, as Postgres prints it, so each node's newest tuple
-- of a moved attribute is its value (requireTypeNodeValuesAreTheirTuples); every row carries now(),
-- the start of the runner's transaction; the `source_event` sentinel 0, since the migration records
-- no event; and a writer of its own, so a reader of the store can tell its rows from the earlier
-- type migrations'.

with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '23'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 23
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '23', now(),
       '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true
from raised order by id;

with restaged as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '24'::jsonb)
    where kind = 'attribute' and id = 'plan_task/pull_request'
      and (attributes->>'creatable_since')::int <= 23
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'creatable_since', 'value', '24', now(),
       '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true
from restaged order by id;

with widened as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{content_versions}', '{"block+": {"since": 23, "creatable_since": null}}'::jsonb)
    where kind = 'supertag' and id in ('check', 'plan_task', 'reading', 'requirement')
      and not attributes ? 'content_versions'
    returning id, attributes->'content_versions' as entry
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'content_versions', 'value', entry::text, now(),
       '{"kind": "system", "id": "block-schema-content-versions"}'::jsonb, 0, null, true
from widened order by id;
