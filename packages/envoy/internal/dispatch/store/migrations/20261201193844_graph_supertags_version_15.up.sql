-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:7d0862fd0d3d22c5e20560430470f404a6035a05ab7d84313a1b78a65e7a5723
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:52b32192184ce040f0ab0a06f4651d2c7fb0e4136cc41d7d2fba784829d2a891
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:7e6a68fdd4dbefb6092a9d5b6ca303a771131e152a14ad1dfd85684042e0a7a1
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:da8864cf3058a08adde549ecea629c948d7d2c719cece1140de81052260b31b4
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:13192147db09c332df17cca278cc0c9d132a51eee1936fb18f87776374e6b804
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:14dbd5150a79a84020d1c1cef015bfd83c3141c75b779018cabd00abcfe3b07c
-- replaces: 20261201193844_graph_supertags_version_15.up.sql sha256:09560597a2e8c0bed98cdfbb5c634a5ae5c485e384af74a4d8341c76f8219d35
-- 20261201193844_graph_supertags_version_15.up.sql
--
-- The block schema moves from version 14 to 15. `pmdoc/schema/blocks.json` declared version 15,
-- the version of the release that holds the typed-node pass, the pass that writes the nodes of a
-- `decision` block, of a `reading` block and of an ask's `shaped`. So this release creates them:
-- 20261201081635_graph_supertags_check_ci_repo leaves the block types `decision` and `reading`,
-- `decision`'s eight attributes (`uncertainty`, `uncertainty_reason`, `shaped`, `from_ask`,
-- `replaced`, `decided_by`, `kept_by` and `kept_text_sum`) and `ask`'s `shaped` read from version
-- 12 and created from version 15, and a build at version 15 creates each of them. The file changes
-- none of their numbers, so their attribute nodes stay as 20261201081635 left them, and the type
-- nodes `decision` and `reading` keep the `creatable_since` 15 it gave them.
--
-- The raise keeps uncreatable the elements version 15 stages: the type `plan_role`, which
-- 20261201075933_graph_supertags_plan_role adds, read from version 13, and `check`'s attribute
-- `ci_repo`, which 20261201081635 adds, read from version 14. A raise of the version by a change
-- that is not an element's writer sets that element's `creatable_since` to the new version plus one
-- where it stands at the new version or below, and this release writes neither: the file then
-- created each from 16 (20261210181500 moved both to 17, 20261211210457 to 18, and
-- 20261211221433 to 19). This
-- migration moves the `creatable_since` of the type node `plan_role` and the attribute node
-- `check/ci_repo` from 15 to 16 and leaves their
-- `since` as it was: a store at version 15 whose nodes kept 15 would have every build of this
-- release create them. `plan_role`'s attributes `type` and `model` carry no element versions and
-- follow their type, so their nodes stay as 20261201075933 wrote them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 15
-- installs version 14, which creates none of the decision group. Every block type's supertag node
-- carries the version of the schema the store holds, and the schema the nodes build takes the
-- highest of them, so each of the eight block types goes to 15, not one alone;
-- requireEveryBlockTypeCarriesTheFilesVersion in cmd/dispatch/supertag_nodes_test.go fails naming a
-- type that does not, since the version served, the highest, would not show it.
--
-- This migration requires 20261201081635_graph_supertags_check_ci_repo applied first, for the order
-- of the versions: that migration moves the eight block types from 13 to 14, adds the attribute
-- node `check/ci_repo` and moves the `creatable_since` of `plan_role` and of the decision group from
-- 14 to 15, and this one moves the eight from 14 to 15, writing on each node it changes the whole
-- attributes 20261201081635 left on it. Run before that migration, it would leave the store at
-- version 15 only for 20261201081635 to write 14 over it, a version below the file's, and to put
-- `plan_role`'s `creatable_since` back at 15, which a build at version 15 creates; and no node
-- `check/ci_repo` would exist for its update to move. It sorts above 20261201081635, so the runner,
-- which applies the pending migrations in ascending order, runs it after that one on every store
-- that applies the files one by one. A store whose schema_migrations records no version runs
-- neither file: it runs the baseline 20261222175100, which covers both.
--
-- It is written after the store's backfill, as 20261123080000 is, and writes each tuple as a
-- literal row, with no `on conflict`, and each changed type or attribute node by an update of its
-- primary key to a literal, reading no row to write one. The intervening migrations
-- 20261201082431_search_items, 20261201082432_search_items_queue,
-- 20261201131239_spec_check_run_reads and 20261201141645_project_rank_order write no supertag or
-- attribute node. The rows are stated here rather than read from the file, since a
-- migration states what the database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file after a
-- backfill, and TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it after
-- 20261201075933 and 20261201081635 over a backfilled store of the release before 20261201075933
-- (releaseBeforePlanRole in cmd/dispatch/supertag_nodes_test.go), where the three are the pending
-- type migrations.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the nine nodes
-- they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type or attribute node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12, 13 or 14 installs a store schema above its own version at
-- its own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A
-- build of version 12 leaves `plan_role` and `ci_repo` out, a build of version 13 reads `plan_role`
-- and leaves `ci_repo` out, and a build of version 14 reads both. Each reads a document this build
-- writes with a decision, a reading or an ask's `shaped`, and creates none of them, since their
-- `creatable_since`, 15, is above its version. None of them creates `plan_role` or `ci_repo`, whose
-- `creatable_since` was 16 at this release, and neither does this build, so a document held one
-- only where a build of version 16 or above wrote it. The way back is the image alone, and the
-- store stays at version
-- 15: a build of version 12, 13 or 14 leaves a version schema_migrations records and it has no file
-- of as it is (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A
-- later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) right after the first sets the same
-- attributes again and appends one more `version` tuple of 15 to each block type and one more
-- `creatable_since` tuple of 16 to `plan_role` and to `check/ci_repo`, which read as the same
-- values. Run by hand over a store that later type migrations moved on, it puts back this file's
-- version and attributes. Every row carries now(), the start of the runner's transaction, so each
-- node's newest `version` and `creatable_since` tuples order after the ones 20261201081635
-- stamped (graphstore.AsOfOut, in graphstore/read.go, orders each far end's tuples by `at`, then
-- `seq`, and a value tuple's far end is the value); the `source_event` sentinel 0, since the
-- migration records no event; and a writer of its own, so a reader of the store can tell its rows
-- from the seed's and from the earlier type migrations'.
--
-- The body's comment "(the census says why)", above the update of the attribute node
-- `check/ci_repo`, is out of date: the pre-deploy migration census was removed. The node holds
-- what 20261201081635 left on it because nothing but a migration writes an attribute node
-- (requireNoRouteOrCommandWritesAType in cmd/dispatch/supertag_nodes_test.go).

-- The version. Each node's attributes are replaced with a literal containing what
-- 20261201081635 left on it, with the version at 15 in place of 14, and on
-- `plan_role` its `creatable_since` at 16 in place of 15. `decision` and `reading` keep the
-- `creatable_since` 15 that 20261201081635 gave them. Nothing but a migration writes a type node,
-- so that is what each holds, and this rewrites nothing but those values. No
-- two carry the same value, so each is a statement of its own. A supertag that declares no block
-- type carries no version and is left alone.

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 15, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 7, "since": 13, "creatable_since": 16}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attribute. The attribute node `check/ci_repo`, which 20261201081635 wrote, is set to
-- its whole attributes, as a bounded write sets a column to a literal: what 20261201081635 left on
-- it, its `creatable_since` at 16 in place of 15. Nothing but a migration writes an attribute node,
-- so that is what it holds, and this rewrites nothing but `creatable_since` (the census says why);
-- the node keeps the `made_at` and `made_by` 20261201081635 gave it. The attribute nodes of
-- `decision`'s eight attributes and of `ask/shaped` keep the `creatable_since` 15 that
-- 20261201081635 gave them, so this migration writes none of them.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 16, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 15 its row now carries, the newest
-- `creatable_since` tuples of `plan_role` and `check/ci_repo` are the 16 their rows carry, and the
-- earlier ones stay in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-15"}'::jsonb, 0, null, true);
