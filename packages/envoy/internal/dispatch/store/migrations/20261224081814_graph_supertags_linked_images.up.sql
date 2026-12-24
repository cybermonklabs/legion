-- 20261224081814_graph_supertags_linked_images.up.sql
--
-- The block schema moves from version 23 to 24. `pmdoc/schema/blocks.json` gives the image node
-- two attributes of its own, `link` and `linkTitle`, the address and the title of a link around a
-- whole image, each read and created from version 24 (the node's `attribute_versions`), and
-- declares version 24. A build of this release writes a linked image, so it creates up to 24, and
-- a page of an editor built before it, which presents version 23 and knows neither attribute, is
-- admitted read-only while a process of this release serves (docs' schemaFleet). The typed blocks
-- gain no element.
--
-- Every creation staged at 24 moves to 25: plan_task's `pull_request` and `attests`, read from
-- 20, its `workspace`, read from 22, and a plan_task `needs` into the issue tree (its
-- `issue_tree_creatable_since`), which 20261222142100_graph_supertags_plan_task_workspace and
-- 20261224021908_graph_supertags_change_request left at 24; and the change request's elements,
-- which 20261224021908 reads from 23 and stages at 24: the block types `component` and
-- `conclusion`, every attribute of each, and requirement's `kind`, `under`, `supports`, `about`,
-- `base` and `removes` and check's `statement`, `procedure`, `runner`, `selector`, `job`,
-- `time_limit`, `base` and `removes`. This release writes none of them, and a raise by a release
-- that does not write a staged element moves that element's creation to the version after the
-- raise, so a build of 24 creates none of the staged elements. Every element keeps its since, and
-- every other element keeps its numbers.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 24
-- installs version 23, which reads no image link. The image's attributes are no node of the store:
-- the nodes and marks of the Proof schema, the attributes a node gives versions to among them, are
-- the build's own, which the server installs beside the store's types (pmdoc.Install), so this
-- migration writes nothing of the image. Every block type's supertag node carries the version of
-- the schema the store holds, and the schema the nodes build takes the highest of them, so each of
-- the ten block types goes to 24, not one alone; requireEveryBlockTypeCarriesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it.
--
-- This migration requires 20261224021908_graph_supertags_change_request applied first, which
-- makes `component` a block type, adds `conclusion` and the change request's attributes, moves the
-- block types from 22 to 23 and plan_task's `pull_request` from being creatable at 23 to 24, after
-- 20261222142100, which stages `attests`, `workspace` and the issue-tree creation of `needs` at 24.
-- Run before it, this migration would find no type at 23 and no value at 24 to move, and its
-- writes of each type node's whole attributes would put back 23 and 24. It sorts above it, so the
-- runner, which applies pending migrations in ascending order, runs it after it on every store.
--
-- The values are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file. Each
-- update sets one key of a node's attributes (jsonb_set) and keeps every other key the migrations
-- before it left there.
--
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this
-- file over a backfilled store with the rest of the pending migrations and checks the resulting
-- schema, node values and tuples,
-- TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it over a
-- backfilled store of the release before, and
-- TestTheLinkedImagesMigrationsWayBackLeavesTheSchemaTheChangeRequestMigrationLeft runs its
-- .down.sql after it and applies it again.
--
-- Bounded writes only: updates of the block types' supertag nodes, found among the supertag nodes
-- by their `block_type` key, and of two supertag nodes and twenty-seven attribute nodes by their
-- primary keys, each returning the nodes it moved, and an insert of one tuple for each moved
-- value. It rewrites no application row.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the thirty-seven
-- nodes they move; the inserts take ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no
-- route or command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks. On a store that
-- carries the backlink-count triggers (20261221015408), the updates of the attribute nodes mark
-- every kept backlink count stale (backlink_pending 'everything'), as every attribute node write
-- does, so ask reads count live until the count workers fill the counts again. Its tuples and the
-- supertag updates fire no backlink trigger.
--
-- Rolling deploy. A build of version 12 to 23 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. It
-- knows no image link: it reads a document that holds one and drops the link from what it writes,
-- as it does on every write. A build of 20 to 23 reads plan_task's `pull_request` and never
-- creates it, and a build of 23 reads the change request's elements and creates none of them, as
-- before the move. A page of 23 presents 23/18 and is admitted read-only while a process of 24
-- serves (docs' schemaFleet).
--
-- Rollback. The way back of the image alone serves, and the store stays at version 24: a build of
-- version 12 to 23 leaves a version schema_migrations records and it has no file of as it is
-- (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A later
-- return to this release finds the migration recorded and runs nothing. The way back of the store
-- is this migration's .down.sql, which leaves the schema a reader reads as 20261224021908 left it,
-- appending tuples and deleting none, run with a delete of this version from schema_migrations in
-- one transaction.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go):
-- a second run all the same (the file applied by hand) finds no block type below 24 and no staged
-- value at 24, so it moves nothing and appends no tuple; after the .down.sql and the delete of its
-- version, the next boot finds every one of them again and moves it. Every row carries now(), the
-- start of the runner's transaction, so each node's newest tuple of a moved value orders after the
-- ones 20261224021908 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's tuples
-- by `at`, then `seq`); the `source_event` sentinel 0, since the migration records no event; and a
-- writer of its own, so a reader of the store can tell its rows from the seed's and from the
-- earlier type migrations'.

-- The version. Each block type's supertag node moves from 23 to 24 and gets a later `version` tuple
-- of 24, so its newest `version` tuple is the 24 its row now carries and the earlier ones stay in
-- its history. A supertag that declares no block type carries no version and is left alone.
with raised as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '24'::jsonb)
    where kind = 'supertag' and attributes->>'block_type' = 'true'
      and (attributes->>'version')::int < 24
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '24', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from raised order by id;

-- The staged creations. Each element creatable at 24 moves to 25, with a later tuple of the moved
-- value.
with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '25'::jsonb)
    where ((kind = 'supertag' and id in ('component', 'conclusion'))
        or (kind = 'attribute' and id in (
            'plan_task/pull_request', 'plan_task/attests', 'plan_task/workspace',
            'requirement/kind', 'requirement/under', 'requirement/supports', 'requirement/about',
            'requirement/base', 'requirement/removes',
            'check/statement', 'check/procedure', 'check/runner', 'check/selector', 'check/job',
            'check/time_limit', 'check/base', 'check/removes',
            'component/name', 'component/kind', 'component/under', 'component/joins',
            'component/base', 'component/removes',
            'conclusion/statement', 'conclusion/difference', 'conclusion/no_statement')))
      and (attributes->>'creatable_since')::int = 24
    returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '25', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved order by kind, id;

with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '25'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs'
      and (attributes->>'issue_tree_creatable_since')::int = 24
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '25', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved;
