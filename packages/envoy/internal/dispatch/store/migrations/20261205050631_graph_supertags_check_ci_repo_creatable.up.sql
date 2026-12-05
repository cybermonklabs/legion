-- 20261205050631_graph_supertags_check_ci_repo_creatable.up.sql
--
-- The block schema moves from version 14 to 15. `pmdoc/schema/blocks.json` declares version 15,
-- the version from which `check`'s `ci_repo` is created: 20261201081635_graph_supertags_check_ci_repo
-- added it, a string that names one GitHub repository as `owner/repo`, read from version 14 and
-- created from version 15, so a build of the release before reads a check that carries one and
-- refuses to put one into a document that holds none (pmdoc's refuseUncreatable). A build of this
-- release creates it, and holds the rules of `ci_repo` for every check block a write adds or
-- changes. The node `check/ci_repo` stays as 20261201081635 wrote it: its `since` 14 and its
-- `creatable_since` 15 are at or below the new version, so this migration neither updates it nor
-- appends a tuple for it.
--
-- This migration requires 20261201081635_graph_supertags_check_ci_repo applied first, for the order
-- of the versions: that migration moves every block type from 13 to 14 and adds the node
-- `check/ci_repo`, and this one moves the eight block types from 14 to 15, writing on each node it
-- changes the whole attributes 20261201081635 left on it. Run before that migration, it would
-- leave the store at version 15 only for 20261201081635 to write 14 over it, a version below the
-- file's, and no node `check/ci_repo` would exist for the version to make creatable. It sorts above
-- 20261201081635, so the runner, which applies the pending migrations in ascending order, runs it
-- after that one on every store.
--
-- The raise makes `ci_repo` alone creatable, and keeps uncreatable the other elements version 15
-- stages: the type `plan_role`, read from version 13, which 20261201075933_graph_supertags_plan_role
-- adds, and the elements 20261129151022_graph_supertags_decision_reading stages: the block types
-- `decision` and `reading`, `decision`'s eight attributes (`uncertainty`, `uncertainty_reason`,
-- `shaped`, `from_ask`, `replaced`, `decided_by`, `kept_by` and `kept_text_sum`) and `ask`'s
-- `shaped`, each read from version 12. A raise of the version by a change that is not an
-- element's writer sets that element's `creatable_since` to the new version plus one where it was
-- the new version or less, so none of them is created before the release of the change that
-- writes it. This change writes none of them, so this migration moves the `creatable_since` of
-- each of their nodes from 15 to 16 and leaves its `since` as it was: a store at version 15 whose
-- nodes kept 15 would have every build of this release create them. `plan_role`'s attributes
-- `type` and `model` carry no element versions and follow their type, so their nodes stay as
-- 20261201075933 wrote them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 15
-- installs version 14, which creates no `ci_repo`.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each tuple as a literal row, with no `on conflict`, and
-- each type or attribute node it changes by an update of its primary key to a literal. It needs
-- the census's size exemptions, which a pending `create extension` takes from every later pending
-- migration, so, as 20261127114415 does, it sorts above 20261125125703_btree_gin, whose release
-- note requires its release to be applied before any release that holds a later migration. A
-- pending `create sequence`, a statement of a kind off the census's keep-on list, takes the same
-- exemptions from every later pending migration, and this migration sorts above two that open
-- with one: 20261129073743_pull_request_window_facts, first in legion-envoy-v35.69.0, and
-- 20261202010918_pull_request_link_reads, first in legion-envoy-v35.108.0. Over a store where
-- either is pending, the census therefore refuses this migration where graph_nodes or graph_tuples
-- is above its limit, so this migration's release note requires legion-envoy-v35.119.0, the first
-- release that holds 20261201081635 and a release that holds both, to be applied first. A store
-- that release migrated can still meet, pending beside this one, the ten migrations that sort below
-- it and that a later release first holds: 20261203072649, 20261203134531, 20261204071104,
-- 20261204071105, 20261204124950, 20261204124951, 20261204124952, 20261204124953, 20261204124954
-- and 20261204150510. None of them takes this migration's exemptions:
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema takes the census over every
-- migration pending after 20261202010918 together with this one, and fails where one does. The
-- rows are stated here
-- rather than read from the file, since a migration states what the database held at one version
-- and must not change when the file does; TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt
-- holds what it leaves to the file. cmd/dispatch's
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file after a
-- backfill, with the census at a one-byte limit, and
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it after
-- 20261201075933 and 20261201081635 over a backfilled store of the release before
-- (releaseBeforePlanRole in cmd/dispatch/supertag_nodes_test.go). The runner applies the file
-- once, in one transaction, and the triggers of 20261109051232 announce the change at its commit;
-- the tuples it inserts at source_event 0 fall under no unique key, so a second run would append
-- them again, and it joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go).
-- Every row carries the transaction's time, the `source_event` sentinel 0, since the migration
-- records no event, and a writer of its own, so a reader of the store can tell its rows from the
-- seed's and from the earlier type migrations'. A reader at a moment (graphstore.AsOfOut, in
-- graphstore/read.go) orders a node's tuples by `at` first, and 20261201081635 stamps its
-- `version` and `creatable_since` tuples with now() at its own apply, so this file's tuples,
-- stamped with now() at a later apply, order after them.
--
-- The way back is the image alone, and the store stays as it is. A build of a release before this
-- one leaves a version schema_migrations records and it has no file of as it is
-- (pgmigrate.Reconcile), and installs a store schema above its own version at its own version
-- (pmdoc.Install's asOfVersion), so it serves its own version, 14 or below, and keeps serving. A
-- build at version 14 reads `ci_repo` and creates none, so it reads a document a build of this
-- release wrote `ci_repo` into, edits it and holds the rules of `ci_repo` in it; a build at
-- version 13 or below reads such a document as holding an element it does not know
-- (pmdoc.ErrUnknownElement), which the document routes answer 409 DOC_NEWER_CONTENT. It creates
-- none of `decision`, `reading`, their attributes, `ask`'s `shaped` and `plan_role` at its version,
-- whether their nodes hold `creatable_since` 15 or 16. A later return to this release finds the
-- migration recorded and runs nothing.

-- The staged attributes. Each of the nine attribute nodes 20261129151022 wrote, `decision`'s eight
-- and `ask/shaped`, is set to its whole attributes, as a bounded write sets a column to a literal:
-- what 20261201081635 left on it, its `creatable_since` moved from 15 to 16. Nothing but a
-- migration writes an attribute node, so that is what each holds, and this rewrites nothing but
-- `creatable_since` (the census says why). No two carry the same value, so each is a statement of
-- its own, and each node keeps the `made_at` and `made_by` 20261129151022 gave it. The type nodes
-- `decision`, `reading` and `plan_role` take their 16 with the version below.
update graph_nodes
set attributes = '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 16, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty';

update graph_nodes
set attributes = '{"kind": "string", "since": 12, "creatable_since": 16, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty_reason';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 16, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb
where kind = 'attribute' and id = 'decision/shaped';

update graph_nodes
set attributes = '{"kind": "ask", "since": 12, "creatable_since": 16, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb
where kind = 'attribute' and id = 'decision/from_ask';

update graph_nodes
set attributes = '{"kind": "bool", "default": false, "since": 12, "creatable_since": 16, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb
where kind = 'attribute' and id = 'decision/replaced';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 16, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb
where kind = 'attribute' and id = 'decision/decided_by';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 16, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb
where kind = 'attribute' and id = 'decision/kept_by';

update graph_nodes
set attributes = '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 16, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb
where kind = 'attribute' and id = 'decision/kept_text_sum';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 16, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb
where kind = 'attribute' and id = 'ask/shaped';

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the eight block types moves to 15, not
-- `check` alone, so every type node goes on carrying the version of the schema the store holds, as
-- 20261201081635 left them at 14; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type
-- that does not, since the version served, the highest, would not show it. A bounded write sets a
-- column to a literal, so each node's whole attributes are written out: what 20261201081635 left
-- on it, its version moved from 14 to 15, and on `decision`, `reading` and `plan_role` their
-- `creatable_since` moved from 15 to 16. Nothing but a migration writes a type node, so that is
-- what each holds, and this rewrites nothing but those values (the census says why). A supertag
-- that declares no block type carries no version and is left alone.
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
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 5, "since": 12, "creatable_since": 16}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 15, "position": 6, "since": 12, "creatable_since": 16, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 15, "position": 7, "since": 13, "creatable_since": 16}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each node's newest `version` and `creatable_since` tuples are the 15 and the 16 its row now
-- carries, and the earlier ones stay in its history. The tuples carry this migration's writer and
-- its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo-creatable"}'::jsonb, 0, null, true);
