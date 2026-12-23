-- 20261222150000_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 22 to 23. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 23 (the node's `attribute_versions`), and
-- declares version 23. A build of this release writes a linked image, so it creates up to 23, and
-- a page of an editor built before it, which presents version 22 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- gain no element.
--
-- One staged creation moves, from 23 to 24: plan_task's `pull_request`, read from 20
-- (20261222135642_graph_supertags_plan_task_pull_request), which
-- 20261222142100_graph_supertags_plan_task_workspace staged at 23. This release does not write it,
-- and a raise by a release that does not write a staged element moves that element's creation to
-- the version after the raise, so a build of 23 creates none of the staged elements. plan_task's
-- `attests` and `workspace`, and a plan_task `needs` into the issue tree (its
-- `issue_tree_creatable_since`), which 20261222142100 staged at 24, stay there. Every other element
-- keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 23
-- installs version 22, which reads no image link. The image's attributes are no node of the store:
-- the nodes and marks of the Proof schema, the attributes a node gives versions to among them, are
-- the build's own, which the server installs beside the store's types (pmdoc.Install), so this
-- migration writes nothing of the image. Every block type's supertag node carries the version of
-- the schema the store holds, and the schema the nodes build takes the highest of them, so each of
-- the eight block types goes to 23, not one alone; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it.
--
-- This migration requires 20261222142100_graph_supertags_plan_task_workspace applied first, which
-- moves the eight block types from 21 to 22 and gives plan_task's `pull_request` its
-- creatable_since of 23, after 20261222135642 and 20261222135742, which add `pull_request` and the
-- issue-tree creation of `needs`. Run before it, this migration would find no value to move, and
-- its 22s and 23 would be written over this one's numbers. It sorts above it, so the runner, which
-- applies pending migrations in ascending order, runs it after it on every store. A store can hold
-- migrations above this one's version before it runs, 20261222174908 to 20261222194310 among them:
-- the runner applies every version schema_migrations lacks, not only those above the highest it
-- records (TestMigrateAppliesAMigrationThatArrivedBelowOneAlreadyApplied), and none of those writes
-- a graph node or tuple, so either order leaves one store
-- (TestTheAddedAndMergedMigrationsAgreeInBothOrders).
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
-- nodes by their `block_type` key, and of one attribute node by its primary key, each returning
-- the nodes it moved, and an insert of one tuple for each moved node. It rewrites no application
-- row.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the nine nodes
-- they move; the inserts take ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks. On a store that
-- carries the backlink-count triggers (20261221015408), the update of the attribute node marks
-- every kept backlink count stale (backlink_pending 'everything'), as every attribute node write
-- does, so ask reads count live until the count workers fill the counts again. Its tuples and the
-- supertag updates fire no backlink trigger.
--
-- Rolling deploy. A build of version 12 to 22 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. It
-- knows no image link: it reads a document that holds one and drops the link from what it writes,
-- as it does on every write. A build of 20 to 22 reads plan_task's `pull_request` and never
-- creates it, as before the move. A page of 22 presents 22/18 and is admitted read-only while a
-- process of 23 serves (docs' schemaFleet). The way back is the image alone, and the store
-- stays at version 23: a build of version 12 to 22 leaves a version schema_migrations records and
-- it has no file of as it is (pgmigrate.Reconcile) and installs the store's schema at its own
-- version, as above. A later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go):
-- a second run all the same (the file applied by hand) finds no block type below 23 and
-- `pull_request` not at 23, so it moves nothing and appends no tuple. Every row carries now(), the
-- start of the runner's transaction, so each node's newest tuple of a moved value orders after the
-- ones 20261222142100 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's tuples by
-- `at` first); the `source_event` sentinel 0, since the migration records no event; and a writer of
-- its own, so a reader of the store can tell its rows from the seed's and from the earlier type
-- migrations'.

-- The version. Each block type's supertag node moves from 22 to 23 and gets a later `version` tuple
-- of 23, so its newest `version` tuple is the 23 its row now carries and the earlier ones stay in
-- its history. A supertag that declares no block type carries no version and is left alone.
with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '23'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 23
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '23', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from raised order by id;

-- The staged creation. plan_task's `pull_request` moves from being creatable at 23 to 24, with a
-- later tuple of the moved value.
with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '24'::jsonb)
    where kind = 'attribute' and id = 'plan_task/pull_request'
      and (attributes->>'creatable_since')::int = 23
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'creatable_since', 'value', '24', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved;
