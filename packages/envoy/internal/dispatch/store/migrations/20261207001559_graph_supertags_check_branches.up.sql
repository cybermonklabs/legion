-- 20261207001559_graph_supertags_check_branches.up.sql
--
-- The block schema moves from version 15 to 16. `pmdoc/schema/blocks.json` declares version 16,
-- the version of the release that reads `check.branches` and `plan_task.size`. The former names
-- the branches whose pull requests a `before_merge` check compares with; the latter holds an
-- optional authored estimate. Both are strings read from version 16 and created from version 17:
-- this release reads them and a later release creates them. Neither has a default.
--
-- The raise keeps uncreatable the elements version 16 stages: the type `plan_role`, read from
-- version 13, and `check`'s attribute `ci_repo`, read from version 14, which
-- 20261201193844_graph_supertags_version_15 left created from version 16. A raise of the version by
-- a change that is not an element's writer sets that element's `creatable_since` to the new version
-- plus one where it stands at the new version or below, and this release writes neither: the file
-- creates each from version 17. This migration moves the `creatable_since` of the type node
-- `plan_role` and of the attribute node `check/ci_repo` from 16 to 17 and leaves their `since` as it
-- was: a store at version 16 whose nodes kept 16 would have every build of this release create
-- them. `plan_role`'s attributes `type` and `model` carry no element versions and follow their
-- type, so their nodes stay as 20261201075933 wrote them. `decision`, `reading`, `decision`'s eight
-- attributes (`uncertainty`, `uncertainty_reason`, `shaped`, `from_ask`, `replaced`, `decided_by`,
-- `kept_by` and `kept_text_sum`) and `ask`'s `shaped` are created from version 15, the release that
-- writes them (20261201193844), which is below this version, so the rule moves none of them: the
-- type nodes `decision` and `reading` keep the `creatable_since` 15 that 20261201193844 left on
-- them, and this migration writes none of those nine attribute nodes.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 16
-- installs version 15, which reads neither `branches` nor `size`. Every block type's supertag node carries the
-- version of the schema the store holds, and the schema the nodes build takes the highest of them,
-- so each of the eight block types goes to 16, not one alone; requireEveryBlockTypeCarriesVersion
-- in cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version
-- served, the highest, would not show it.
--
-- This migration requires 20261201193844_graph_supertags_version_15 and
-- 20261203111020_graph_supertags_ask_waits_on_person applied first, for the order of the versions
-- and the waiting type. The first moves the eight block types from 14 to 15 and the
-- `creatable_since` of `plan_role` and of `check/ci_repo` from 15 to 16; the second adds
-- `waits_on_person: true` to `ask` at version 15. This migration moves the eight from 15 to 16,
-- keeping the whole attributes those migrations left, including `ask`'s waiting flag. Run before
-- either, it would leave version 16 only for that migration to write 15 over it. It sorts above
-- both, so the runner, which applies pending migrations in ascending order, runs it after both
-- on every store. No migration between the waiting-type migration and this one writes a type node.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each tuple as a literal row, with no `on conflict`, and
-- each type or attribute node it changes by an update of its primary key to a literal, and it reads
-- no row to write one. Its release requires a release holding every existing migration through
-- 20261206140100_refs_forms_store_relay_trigger applied first, including the lower-numbered
-- 20261130181700_artifact_reviews_carries_version. This includes
-- 20261202010918_pull_request_link_reads, whose `create sequence` takes the census's size
-- exemptions from every later pending migration, and 20261203165024 and 20261203165025, whose
-- triggers touch graph_nodes and graph_tuples with more than bounded writes. It also includes
-- every earlier migration that creates or replaces a view, function, procedure or trigger, or
-- enables or disables a trigger or rule: questionEarlier refuses such pending code changes even
-- on another table, since it reads no code body. After 20261203165025 those are 20261203165026,
-- 20261203165027, 20261203183106, 20261203200310, 20261204124951, 20261205103100,
-- 20261205103101, 20261206010000, 20261206010001, 20261206010100, 20261206010101 and
-- 20261206140100. While any required migration is pending the census can refuse this migration
-- where graph_nodes or graph_tuples is above its limit. The step ends at 20261206140100, the last
-- earlier code-changing migration by number, not at 20261203165025.
-- The rows are stated here rather than read from the file, since a migration states what the
-- database held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file
-- after a backfill, with the census at a one-byte limit, in the deploy step after 20261206140100
-- (appliedBeforeLaterMigrations in cmd/dispatch/supertag_nodes_test.go), and
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema applies it after
-- 20261201075933, 20261201081635 and 20261201193844 over a backfilled store of the release before
-- 20261201075933.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the nine nodes
-- they name, and the inserts of the attribute nodes take ROW EXCLUSIVE on graph_nodes too; the
-- inserts of the tuples take ROW EXCLUSIVE on graph_tuples. None blocks a read, and no route or
-- command writes a type or attribute node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 12 to 15 installs a store schema above its own version at its
-- own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A build
-- of version 15 or earlier leaves `branches` and `size` out, so it reads a document that holds
-- either as a document it does not know (409 DOC_NEWER_CONTENT); no build creates either before
-- version 17, this one included, so only a build of version 17 or later can introduce them.
-- None of them creates `plan_role` or `ci_repo`, whose `creatable_since` is 17. The way back is the
-- image alone, and the store stays at version 16: a build of version 12 to 15 leaves a version
-- schema_migrations records and it has no file of as it is (pgmigrate.Reconcile) and installs the
-- store's schema at its own version, as above. A later return to this release finds the migration
-- recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) fails on the insert of `check/branches`,
-- whose primary key the first run took, and applies nothing. Every row carries now(), the start of
-- the runner's transaction, so each node's newest `version` and `creatable_since` tuples order
-- after the ones 20261201193844 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's
-- tuples by `at` first); the `source_event` sentinel 0, since the migration records no event; and a
-- writer of its own, so a reader of the store can tell its rows from the seed's and from the
-- earlier type migrations'. graph_tuples_once and graph_tuples_value_once leave out the rows of
-- source_event 0, and no other migration writes nodes `check/branches` or `plan_task/size`.

-- The attribute. `check/branches` is a string, read from version 16 and created from version 17,
-- placed after `ci_repo`, and its node's tuples state each value it carries.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/branches', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 16, "creatable_since": 17, "name": "branches", "store_name": "branches", "position": 9}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/branches', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'position', 'value', '9', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'check/branches', 'store_name', 'value', 'branches', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);

-- The optional estimate follows `merges` in plan_task's attribute order.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/size', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 16, "creatable_since": 17, "name": "size", "store_name": "size", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'store_name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);

-- The version. A bounded write sets a column to a literal, so each node is set to its whole
-- attributes: what 20261201193844 left on it, with the version at 16 in place of 15, on `ask` the
-- `waits_on_person` flag 20261203111020 added, and on `plan_role` its `creatable_since` at 17 in
-- place of 16. `decision` and `reading` keep the `creatable_since` 15 that 20261201193844 left
-- on them. Nothing but a migration writes a type node, so that is what each holds, and this
-- rewrites nothing but those values (the census says why). No two carry the same value, so each
-- is a statement of its own. A supertag that declares no block type carries no version and is
-- left alone.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 16, "position": 1, "waits_on_person": true}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 7, "since": 13, "creatable_since": 17}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The staged attribute. The attribute node `check/ci_repo` is set to its whole attributes, as a
-- bounded write sets a column to a literal: what 20261201193844 left on it, its `creatable_since`
-- at 17 in place of 16. Nothing but a migration writes an attribute node, so that is what it holds,
-- and this rewrites nothing but `creatable_since` (the census says why); the node keeps the
-- `made_at` and `made_by` 20261201081635 gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 17, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 16 its row now carries, the newest
-- `creatable_since` tuples of `plan_role` and `check/ci_repo` are the 17 their rows carry, and the
-- earlier ones stay in each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-branches"}'::jsonb, 0, null, true);
