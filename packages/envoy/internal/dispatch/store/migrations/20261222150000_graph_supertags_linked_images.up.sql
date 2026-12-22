-- 20261222150000_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 21 to 22. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 22 (the node's `attribute_versions`), and
-- declares version 22. A build of this release writes a linked image, so it creates up to 22, and
-- a page of an editor built before it, which presents version 21 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- gain no element.
--
-- Three creations stay staged, and the raise moves each from 22 to 23: plan_task's `attests` and
-- `pull_request`, read from 20 (20261222135642_graph_supertags_plan_task_pull_request), and a
-- plan_task `needs` into the issue tree, its `issue_tree_creatable_since`
-- (20261222135742_graph_supertags_plan_task_needs). This release writes none of the three, and a
-- raise by a release that does not write a staged element moves that element's creation to the
-- version after the raise, so a build of 22 creates none of them and their writer's release
-- creates them at 23. Every other element keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 22
-- installs version 21, which reads no image link. The image's attributes are no node of the store:
-- the nodes and marks of the Proof schema, the attributes a node gives versions to among them, are
-- the build's own, which the server installs beside the store's types (pmdoc.Install), so this
-- migration writes nothing of the image. Every block type's supertag node carries the version of
-- the schema the store holds, and the schema the nodes build takes the highest of them, so each of
-- the eight block types goes to 22, not one alone; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it.
--
-- This migration requires 20261222135742_graph_supertags_plan_task_needs applied first, which
-- moves the eight block types from 20 to 21 and gives plan_task's `needs` its
-- `issue_tree_creatable_since` of 22, after 20261222135642_graph_supertags_plan_task_pull_request,
-- which adds plan_task's `attests` and `pull_request`, created from 22, and writes each block
-- type's whole attributes at version 20. Run before them, this migration would find none of the
-- three values to move, and their 20, 21 and 22s would be written over its numbers. It sorts above
-- both, so the runner, which applies pending migrations in ascending order, runs it after them on
-- every store. No migration between 20261222135742 and this one writes a type or attribute node.
--
-- The values are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file. Each
-- update sets one key of a node's attributes (jsonb_set) and keeps every other key the migrations
-- before it left there.
--
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this
-- file over a backfilled store with the rest of the pending migrations and checks the resulting
-- schema, node values and tuples, and
-- TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before.
--
-- Bounded writes only: an update of the block types' supertag nodes, found among the supertag
-- nodes by their `block_type` key, and of three attribute nodes by their primary keys, each
-- returning the nodes it moved, and an insert of one tuple for each moved node. It rewrites no
-- application row.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eleven nodes
-- they move; the inserts take ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks. On a store that
-- carries the backlink-count triggers (20261221015408), each update of an attribute node marks
-- every kept backlink count stale (backlink_pending 'everything'), as every attribute node write
-- does, so ask reads count live until the count workers fill the counts again. Its tuples and the
-- supertag updates fire no backlink trigger.
--
-- Rolling deploy. A build of version 12 to 21 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. It
-- knows no image link: it reads a document that holds one and drops the link from what it writes,
-- as it does on every write. A build of 20 or 21 reads plan_task's `attests` and `pull_request`
-- and creates neither, and a build of 21 introduces no `needs` into the issue tree, as each did
-- with their creation at 22. A page of 21 presents 21/18 and is admitted read-only while a process
-- of 22 serves (docs' schemaFleet). The way back is the image alone, and the store stays at
-- version 22: a build of version 12 to 21 leaves a version schema_migrations records and it has no
-- file of as it is (pgmigrate.Reconcile) and installs the store's schema at its own version, as
-- above. A later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go):
-- a second run all the same (the file applied by hand) finds no block type below 22 and none of
-- the three values at 22, so it moves nothing and appends no tuple. Every row carries now(), the
-- start of the runner's transaction, so each node's newest tuple of a moved value orders after the
-- ones 20261222135642 and 20261222135742 stamped (graphstore.AsOfOut, in graphstore/read.go,
-- orders a node's tuples by `at` first); the `source_event` sentinel 0, since the migration records
-- no event; and a writer of its own, so a reader of the store can tell its rows from the seed's
-- and from the earlier type migrations'.

-- The version. Each block type's supertag node moves from 21 to 22 and gets a later `version` tuple
-- of 22, so its newest `version` tuple is the 22 its row now carries and the earlier ones stay in
-- its history. A supertag that declares no block type carries no version and is left alone.
with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '22'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 22
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '22', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from raised order by id;

-- The staged creations. plan_task's `attests` and `pull_request` move from being creatable at 22
-- to 23, and so does a plan_task `needs` into the issue tree, each with a later tuple of the moved
-- value.
with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '23'::jsonb)
    where kind = 'attribute' and id in ('plan_task/attests', 'plan_task/pull_request')
      and (attributes->>'creatable_since')::int = 22
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'creatable_since', 'value', '23', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved order by id;

with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '23'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs'
      and (attributes->>'issue_tree_creatable_since')::int = 22
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '23', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved;
