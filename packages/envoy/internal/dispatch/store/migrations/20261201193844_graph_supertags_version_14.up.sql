-- 20261201193844_graph_supertags_version_14.up.sql
--
-- The block schema moves from version 13 to 14. `pmdoc/schema/blocks.json` declares version 14,
-- the version of the release that holds the typed-node pass, the pass that writes the nodes of a
-- `decision` block, of a `reading` block and of an ask's `shaped`. So this release creates them:
-- 20261201075933_graph_supertags_plan_role leaves the block types `decision` and `reading`,
-- `decision`'s eight attributes (`uncertainty`, `uncertainty_reason`, `shaped`, `from_ask`,
-- `replaced`, `decided_by`, `kept_by` and `kept_text_sum`) and `ask`'s `shaped` read from version
-- 12 and created from version 14, and a build at version 14 creates each of them. The file changes
-- none of their numbers, so their nodes stay as 20261201075933 left them.
--
-- The raise keeps `plan_role` uncreatable. A raise of the version by a change that is not an
-- element's writer sets that element's `creatable_since` to the new version plus one where it
-- stands at the new version or below, and this release writes no `plan_role`: the file reads it
-- from version 13 and creates it from version 15. This migration sets the `creatable_since` of its
-- type node to 15 in place of 14 and leaves its `since` at 13: a store at version 14 whose node
-- kept 14 would have every build of this release create it. Its attribute nodes, `plan_role/type`
-- and `plan_role/model`, carry no numbers of their own and stay as they are.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file (20261109051232): without this migration a build of version 14 installs version
-- 13, which creates none of the decision group. Every block type's supertag node carries the
-- version of the schema the store holds, and the schema the nodes build takes the highest of
-- them, so each of the eight block types goes to 14, not one alone;
-- requireEveryBlockTypeCarriesTheFilesVersion in cmd/dispatch/supertag_nodes_test.go fails naming a
-- type that does not, since the version served, the highest, would not show it.
--
-- Order. It sorts above 20261201075933, which writes the `plan_role` type node and sets every block
-- type to version 13, and it requires that migration to be applied first: each update below sets a
-- node to the whole attributes 20261201075933 leaves on it, with only the values this migration
-- moves changed. The runner applies the pending migrations in ascending order, so it runs this one
-- after that one on every store. It is written after the store's backfill, as 20261123080000 is,
-- and in the same shape: the migration census admits a write of graph_nodes or graph_tuples above
-- its table limit only as a bounded write, so each statement is an update of one node's primary key
-- to a literal or an insert of literal rows with no `on conflict`, and it reads no row to write
-- one. It needs the census's size exemptions, as 20261201075933 does, and
-- 20261129073743_pull_request_window_facts' `create sequence`, a statement off the census's keep-on
-- list, takes them from every later pending migration while it is pending. So this migration's
-- release, as 20261201075933's, requires legion-envoy-v35.69.0, the first release that holds
-- 20261129073743, to be applied first. cmd/dispatch's
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file after a
-- backfill, with the census at a one-byte limit, and
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it over a backfilled
-- store of the release before 20261201075933 (releaseBeforePlanRole in
-- cmd/dispatch/supertag_nodes_test.go), where it and 20261201075933 are the two pending type
-- migrations.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight
-- supertag nodes they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read,
-- and no route or command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12 or 13 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A
-- build of version 12 leaves `plan_role` out, and a build of version 13 reads it; each reads a
-- document this build writes with a decision, a reading or an ask's `shaped`, and creates none of
-- them, since their `creatable_since` is 14. None of them creates `plan_role`, whose
-- `creatable_since` is 15, and neither does this build, so a document holds one only where a build
-- of version 15 or later wrote it. The way back is the image alone, and the store stays at version
-- 14: a build of version 12 or 13 leaves a version schema_migrations records and it has no file of
-- as it is (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A
-- later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) sets the same attributes again and appends
-- one more `version` tuple of 14 to each block type and one more `creatable_since` tuple of 15 to
-- `plan_role`, which read as the same values.
--
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file. Every row
-- carries now(), the start of the runner's transaction, so each node's newest `version` and
-- `creatable_since` tuples order after the ones 20261201075933 stamped (graphstore.AsOfOut orders a
-- node's tuples by `at` first); the `source_event` sentinel 0, since the migration records no
-- event; and a writer of its own, so a reader of the store can tell its rows from the seed's and
-- from the earlier type migrations'.

-- The version. A bounded write sets a column to a literal, so each node is set to its whole
-- attributes: what 20261201075933 leaves on it, with the version at 14 in place of 13, and on
-- `plan_role` its `creatable_since` at 15 in place of 14. Nothing but a migration writes a type
-- node, so that is what each holds, and this rewrites nothing but those values (the census says
-- why). No two carry the same value, so each is a statement of its own. A supertag that declares
-- no block type carries no version and is left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 14, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 5, "since": 12, "creatable_since": 14}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 6, "since": 12, "creatable_since": 14, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 7, "since": 13, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 14 its row carries, `plan_role`'s newest
-- `creatable_since` tuple is the 15 its row carries, and the earlier ones stay in each node's
-- history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-version-14"}'::jsonb, 0, null, true);
