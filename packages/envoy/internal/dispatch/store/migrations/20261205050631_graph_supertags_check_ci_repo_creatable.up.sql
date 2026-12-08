-- 20261205050631_graph_supertags_check_ci_repo_creatable.up.sql
--
-- The block schema moves from version 15 to 16. `pmdoc/schema/blocks.json` declares version 16,
-- the version from which `check`'s `ci_repo` is created: 20261201081635_graph_supertags_check_ci_repo
-- added it, a string that names one GitHub repository as `owner/repo`, read from version 14, and
-- 20261201193844_graph_supertags_version_15 left it created from version 16, so a build of version
-- 14 or 15 reads a check that carries one and refuses to put one into a document that holds none
-- (pmdoc's refuseUncreatable). A build of this release creates it, and holds the rules of `ci_repo`
-- for every check block a write adds or changes. The node `check/ci_repo` stays as 20261201193844
-- left it: its `since` 14 and its `creatable_since` 16 are at or below the new version, so this
-- migration neither updates it nor appends a tuple for it. The decision group (the block types
-- `decision` and `reading`, `decision`'s eight attributes and `ask`'s `shaped`), which
-- 20261201193844 left created from version 15, stays as it is too.
--
-- The raise keeps uncreatable the one element version 16 stages: the type `plan_role`, read from
-- version 13, which 20261201075933_graph_supertags_plan_role adds and 20261201193844 left created
-- from version 16. A raise of the version by a change that is not an element's writer sets that
-- element's `creatable_since` to the new version plus one where it stands at the new version or
-- below, and this change does not write `plan_role`: the file creates it from version 17. This
-- migration moves the `creatable_since` of the type node `plan_role` from 16 to 17 and leaves its
-- `since` as it was: a store at version 16 whose node kept 16 would have every build of this
-- release create it. `plan_role`'s attributes `type` and `model` carry no element versions and
-- follow their type, so their nodes stay as 20261201075933 wrote them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 16
-- installs version 15, which creates no `ci_repo`. Every block type's supertag node carries the
-- version of the schema the store holds, and the schema the nodes build takes the highest of them,
-- so each of the eight block types goes to 16, not one alone;
-- requireEveryBlockTypeCarriesTheFilesVersion in cmd/dispatch/supertag_nodes_test.go fails naming a
-- type that does not, since the version served, the highest, would not show it.
--
-- This migration requires 20261201193844_graph_supertags_version_15 applied first, for the order
-- of the versions: that migration moves the eight block types from 14 to 15 and the
-- `creatable_since` of `plan_role` and of `check/ci_repo` from 15 to 16, and this one moves the
-- eight from 15 to 16, writing on each node it changes the whole attributes 20261201193844 left on
-- it. Run before that migration, it would leave the store at version 16 only for 20261201193844 to
-- write 15 over it, a version below the file's, and to put `plan_role`'s `creatable_since` back at
-- 16, which a build at version 16 creates. It also requires
-- 20261203111020_graph_supertags_ask_waits_on_person applied first: that migration adds
-- `waits_on_person: true` to the `ask` node, and this one writes the `ask` node's whole attributes
-- with that value kept, so run before it, this one would be followed by a write of version 15 over
-- `ask`. It sorts above both, so the runner, which applies the pending migrations in ascending
-- order, runs it after them on every store.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each tuple as a literal row, with no `on conflict`, and
-- each type node it changes by an update of its primary key to a literal, and it reads no row to
-- write one. It needs the census's size exemptions, which a pending `create extension` takes from
-- every later pending migration, so, as 20261127114415 does, it sorts above
-- 20261125125703_btree_gin, whose release note requires its release to be applied before any
-- release that holds a later migration. A pending `create sequence`, a statement of a kind off the
-- census's keep-on list, takes the same exemptions from every later pending migration, and this
-- migration sorts above two that open with one: 20261129073743_pull_request_window_facts and
-- 20261202010918_pull_request_link_reads. It also sorts above
-- 20261203165024_question_revisions_graph_nodes_triggers and
-- 20261203165025_question_revisions_graph_tuples_triggers, which create triggers on graph_nodes and
-- on graph_tuples: the census reads each as touching its table with more than bounded writes, and
-- reads a table's keys, rules and triggers as they stand before any pending migration applies, so
-- while either is pending the census admits no later migration for bounded writes of its table.
-- And it sorts above six that create functions and triggers:
-- 20261130181700_artifact_reviews_carries_version,
-- 20261203165026_question_revisions_project_access_triggers,
-- 20261203165027_question_revisions_projects_triggers,
-- 20261203183106_issue_role_holders_by_session, 20261203200310_pull_request_attribution_tried and
-- 20261204124951_events_issue_sessions. The census reads no function's or trigger's body, so while
-- any of those six is pending it refuses this migration's insert into graph_tuples beside its
-- question triggers. Over a store where one of these ten is pending, the census therefore refuses
-- this migration where graph_nodes or graph_tuples is above its limit.
--
-- The release to apply first. This migration's release note requires legion-envoy-v35.148.0 to be
-- applied before it. Each "first in" below is the lowest-numbered legion-envoy tag whose
-- `git ls-tree --name-only refs/tags/<tag> -- packages/envoy/internal/dispatch/store/migrations/`
-- lists the migration's file:
--   20261129073743 is first in legion-envoy-v35.69.0;
--   20261202010918 is first in legion-envoy-v35.108.0;
--   20261201081635_graph_supertags_check_ci_repo, which makes `ci_repo` readable, is first in
--   legion-envoy-v35.119.0;
--   20261204124951 is first in legion-envoy-v35.123.1;
--   20261203183106 and 20261203200310 are first in legion-envoy-v35.135.0;
--   20261203165024, 20261203165025, 20261203165026 and 20261203165027 are first in
--   legion-envoy-v35.138.2;
--   20261203111020_graph_supertags_ask_waits_on_person, which this migration requires (above), is
--   first in legion-envoy-v35.142.0;
--   20261203222217 and 20261203222218 are first in legion-envoy-v35.145.2;
--   20261119050001, 20261119050002, 20261119050003 and 20261119050006 are first in
--   legion-envoy-v35.147.0;
--   20261130181700 and 20261130181734 are first in legion-envoy-v35.148.0.
-- So legion-envoy-v35.148.0 is the first release that holds all nineteen. The migrations below
-- this one that legion-envoy-v35.148.0 lacks are the lines that
--   M=packages/envoy/internal/dispatch/store/migrations
--   comm -23 <(git ls-tree --name-only HEAD -- $M/ | sed 's#.*/##' | grep 'up.sql$' | \
--     awk -F_ '$1 < 20261205050631' | sort) <(git ls-tree --name-only \
--     refs/tags/legion-envoy-v35.148.0 -- $M/ | sed 's#.*/##' | grep 'up.sql$' | sort)
-- prints: none, at the head that last changed this list.
-- A deployment from that release meets each such migration pending beside this one.
-- A change that adds one names a later prerequisite release that holds it, or has deploySteps in
-- cmd/dispatch/supertag_nodes_test.go leave it pending in this migration's census step.
-- Such a deployment has also applied each migration numbered above this one that the release
-- holds. In that release none of them creates a trigger or a rule on graph_nodes or graph_tuples, or
-- alters either table, so the census reads both tables there as it does in
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema. That test takes the census
-- with every migration through 20261204124951 applied, 20261203111020 among them, over every
-- migration pending after 20261204124951 together with this one, and fails where the census
-- refuses one.
--
-- Over a store where 20261203165025 is applied, the census also
-- reads the three triggers it creates on graph_tuples (graph_tuples_question_revisions_inserted,
-- graph_tuples_question_revisions_changed and graph_tuples_question_revisions_deleted), which
-- pgmigrate's reviewedTriggers does not hold. The census admits this migration's insert into
-- graph_tuples by proving that none of those triggers can run for its rows. Each row gives `kind`
-- as the bare string version or creatable_since and `to_kind` as the bare string value. The insert
-- trigger fires only for `kind` copied_from and `to_kind` ask; the other two fire on an update or
-- a delete alone. The rows are stated here rather than read from the file,
-- since a migration states what the database held at one version and must not change when the file
-- does; TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file
-- after a backfill, with the census at a one-byte limit, and
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it after
-- 20261201075933, 20261201081635 and 20261201193844 over a backfilled store of the release before
-- 20261201075933 (releaseBeforePlanRole in cmd/dispatch/supertag_nodes_test.go).
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each of the eight nodes
-- they name; the insert takes ROW EXCLUSIVE on graph_tuples. Neither blocks a read, and no route or
-- command writes a type node (requireNoRouteOrCommandWritesAType in
-- cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 13, 14 or 15 installs a store schema above its own version at
-- its own version (pmdoc.Install, asOfVersion), so it serves beside this build on one database. A
-- build of version 14 or 15 reads `ci_repo` and creates none, so it reads a document a build of this
-- release wrote `ci_repo` into, edits it and holds the rules of `ci_repo` in it; a build of version
-- 13 reads such a document as holding an element it does not know (pmdoc.ErrUnknownElement), which
-- the document routes answer 409 DOC_NEWER_CONTENT. None of them creates `plan_role`, and neither
-- does this build, whose `creatable_since` is 17, so a document holds one only where a build of
-- version 17 or later wrote it. The way back is the image alone, and the store stays at version 16:
-- a build of version 13, 14 or 15 leaves a version schema_migrations records and it has no file of
-- as it is (pgmigrate.Reconcile) and installs the store's schema at its own version, as above. A
-- later return to this release finds the migration recorded and runs nothing.
--
-- It runs once, as the runner applies every file, in one transaction, and the triggers of
-- 20261109051232 announce the change at its commit, so every running server installs the new
-- version at once. It joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- A second run all the same (the file applied by hand) sets the same attributes again and appends
-- one more `version` tuple of 16 to each block type and one more `creatable_since` tuple of 17 to
-- `plan_role`, which read as the same values. Every row carries now(), the start of the runner's
-- transaction, so each node's newest `version` and `creatable_since` tuples order after the ones
-- 20261201193844 stamped (graphstore.AsOfOut, in graphstore/read.go, orders a node's tuples by `at`
-- first); the `source_event` sentinel 0, since the migration records no event; and a writer of its
-- own, so a reader of the store can tell its rows from the seed's and from the earlier type
-- migrations'.

-- The version. A bounded write sets a column to a literal, so each node is set to its whole
-- attributes: what 20261201193844 left on it, and on `ask` what 20261203111020 left on it, with
-- the version at 16 in place of 15, and on `plan_role` its `creatable_since` at 17 in place of 16.
-- `ask` keeps `waits_on_person: true`; `decision` and `reading` keep the `creatable_since` 15 that
-- 20261201193844 left on them. Nothing but a migration writes a type node, so that is what each
-- holds, and this rewrites nothing but those values (the census says why). No two carry the same
-- value, so each is a statement of its own. A supertag that declares no
-- block type carries no version and is left alone.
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

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each block type's newest `version` tuple is the 16 its row now carries, the newest
-- `creatable_since` tuple of `plan_role` is the 17 its row carries, and the earlier ones stay in
-- each node's history. The tuples carry this migration's writer and its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true);
