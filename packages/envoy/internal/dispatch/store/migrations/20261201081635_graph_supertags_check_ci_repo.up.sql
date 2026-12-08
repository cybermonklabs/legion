-- replaces: 20261201081635_graph_supertags_check_ci_repo.up.sql sha256:f9999474e1e1a60aee9eba8f5bff652ae61110bdd3ce704ffad1b4e27fff9e57
-- 20261201081635_graph_supertags_check_ci_repo.up.sql
--
-- The block schema moves from version 13 to 14. `pmdoc/schema/blocks.json` gives the type `check`
-- one attribute after `program`: `ci_repo`, a string that names one GitHub repository as
-- `owner/repo`, an attribute a build reads from version 14 and creates from version 15, and
-- declares version 14. A build of this release reads and validates a stored check that carries
-- one and refuses to put one into a document that holds none (pmdoc's refuseUncreatable); the next
-- release creates it.
--
-- This migration requires 20261201075933_graph_supertags_plan_role applied first, for the order of
-- the versions: that migration moves every block type from 12 to 13 and adds `plan_role`, the
-- eighth block type, and this one moves the eight from 13 to 14, writing on each node it changes
-- the whole attributes 20261201075933 left on it. Run before that migration, it would leave the
-- store at version 14 only for 20261201075933 to write 13 over it, a version below the file's,
-- and no node `plan_role` would exist for it to move. It sorts above 20261201075933, so the runner,
-- which applies the pending migrations in ascending order, runs it after that one on every store.
--
-- The raise keeps uncreatable the elements version 14 stages: the type `plan_role`, which
-- 20261201075933 adds, read from version 13, and the elements
-- 20261129151022_graph_supertags_decision_reading stages: the block types `decision` and
-- `reading`, `decision`'s eight attributes (`uncertainty`, `uncertainty_reason`, `shaped`,
-- `from_ask`, `replaced`, `decided_by`, `kept_by` and `kept_text_sum`) and `ask`'s `shaped`, each
-- read from version 12. A raise of the version by a change that is not an element's writer sets
-- that element's `creatable_since` to the new version plus one where it was the new version or
-- less, so none of them is created before the release of the change that writes it. This change
-- writes none of them, so this migration moves the `creatable_since` of each of their nodes from
-- 14 to 15 and leaves its `since` as it was: a store at version 14 whose nodes kept 14 would have
-- every build of this release create them. `plan_role`'s attributes `type` and `model` carry no
-- element versions and follow their type, so their nodes stay as 20261201075933 wrote them.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file, so the change reaches a store only as a migration, in the release of the binary
-- that handles its version (20261109051232): without this one a binary built for version 14
-- installs version 13, which declares no `ci_repo`.
--
-- It is written after the store's backfill, as 20261123080000 is, and in the same shape: the
-- migration census admits a write of graph_nodes or graph_tuples above its table limit only as a
-- bounded write, so this migration writes each node and its tuples as literal rows, with no `on
-- conflict`, and each type or attribute node it changes by an update of its primary key to a
-- literal. It needs the census's size exemptions, which a pending `create extension` takes from
-- every later pending migration, so, as 20261127114415 does, it sorts above
-- 20261125125703_btree_gin, whose release note requires its release to be applied before any
-- release that holds a later migration. It also sorts above
-- 20261129073743_pull_request_window_facts, whose `create sequence`, a statement of a kind off the
-- census's keep-on list, takes the same exemptions from every later pending migration while it is
-- pending. Over a store where 20261129073743 is pending, the census therefore refuses this
-- migration where graph_nodes or graph_tuples is above its limit, so this migration's release
-- note, as 20261201075933's does, requires legion-envoy-v35.69.0, the first release that holds
-- 20261129073743, to be applied first. No migration sorts between 20261201075933 and this one. The
-- rows are stated here rather than read from the file, since a migration states what the database
-- held at one version and must not change when the file does;
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds what it leaves to the file.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs this file
-- after a backfill, with the census at a one-byte limit, and
-- TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema runs it after
-- 20261201075933 over a backfilled store of the release before (releaseBeforePlanRole in
-- cmd/dispatch/supertag_nodes_test.go). The runner applies the file once, in one transaction, and
-- the triggers of 20261109051232 announce the change at its commit; its inserts are not
-- repeatable, so it joins no second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go),
-- and a run by hand stops at its first insert, on graph_nodes' primary key (kind, id), and writes
-- nothing. Every row carries the transaction's time, the `source_event` sentinel 0, since the
-- migration records no event, and a writer of its own, so a reader of the store can tell its rows
-- from the seed's and from the earlier type migrations'. A reader at a moment
-- (graphstore.AsOfOut, in graphstore/read.go) orders a node's tuples by `at` first, and
-- 20261201075933 stamps its `version` and `creatable_since` tuples with now() at its own apply, so
-- this file's tuples, stamped with now() at a later apply, order after them.
--
-- The way back is the image alone, and the store stays as it is. A build of a release before this
-- one leaves a version schema_migrations records and it has no file of as it is
-- (pgmigrate.Reconcile), and installs a store schema above its own version at its own version
-- (pmdoc.Install's asOfVersion), so it serves its own version, 13 or below, which leaves `ci_repo`
-- out, and keeps serving. No build of this release puts `ci_repo` into a document that holds none,
-- so a document holds one only where a build that creates it, at version 15 or later, wrote it. A
-- build of a release before reads such a document as holding an element it does not know
-- (pmdoc.ErrUnknownElement), which the document routes answer 409 DOC_NEWER_CONTENT. It creates
-- none of `decision`, `reading`, their attributes, `ask`'s `shaped` and `plan_role` at its version,
-- whether their nodes hold `creatable_since` 14 or 15. A later return to this release finds the
-- migration recorded and runs nothing.

-- The attribute node. Its id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, `{"kind": "string", "since": 14,
-- "creatable_since": 15}`, with its name, its store name and its position beside it. `ci_repo` is
-- the name of no base attribute, so its store name is its own name
-- (pmdoc/schemanodes/schemanodestest.StoreName). The position is the attribute's place among its
-- type's attributes, counted from 0: serves, surface, run, when and negative_control hold 0 to 4
-- (the seed), ci_check 5 (20261113230000), and subject and program 6 and 7 (20261125125701), so
-- ci_repo holds 8.
--
-- Migration `20261201081635` requires `20261201075933` to be applied first, for the order of the
-- versions: it moves every block type from 13 to 14, writing on each type node the attributes
-- `20261201075933` left on it but the version.
-- It adds `check`'s `ci_repo` attribute node, a string read from version 14 and created from
-- version 15, and moves all eight block types, `plan_role` among them, to version 14 in the same
-- bounded shape.
-- It moves `creatable_since` from 14 to 15 on `decision`, `reading` and `plan_role` and on the
-- attribute nodes of `decision`'s eight attributes and `ask`'s `shaped`, and leaves their `since`
-- as it was, so a build at version 14 creates none of them, by the same rule: this change writes
-- none of them.
-- It requires `20261129073743` to be applied first, as `20261201075933` does, so its release
-- follows `legion-envoy-v35.69.0` too.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/ci_repo', 'attribute', 'project', 'live',
        '{"kind": "string", "since": 14, "creatable_since": 15, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0);

-- The node's facts as the tuples they are, as the seed states an attribute node's: its two base
-- attributes, a `value` tuple for each value its row carries, whose kind is the value's name and
-- whose far end is the value as text, and the `attribute_of` tuple that ties it to `check` (a
-- reader of the schema follows this tuple, never the spelling of the node's id, so without it the
-- node is no attribute of any type). Each carries the node's time and writer.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'check/ci_repo', 'store_name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);

-- The staged attributes. Each of the nine attribute nodes 20261129151022 wrote, `decision`'s eight
-- and `ask/shaped`, is set to its whole attributes, as a bounded write sets a column to a literal:
-- what 20261201075933 left on it, its `creatable_since` moved from 14 to 15. Nothing but a
-- migration writes an attribute node, so that is what each holds, and this rewrites nothing but
-- `creatable_since` (the census says why). No two carry the same value, so each is a statement of
-- its own, and each node keeps the `made_at` and `made_by` 20261129151022 gave it. The type nodes
-- `decision`, `reading` and `plan_role` take their 15 with the version below.
update graph_nodes
set attributes = '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 15, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty';

update graph_nodes
set attributes = '{"kind": "string", "since": 12, "creatable_since": 15, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb
where kind = 'attribute' and id = 'decision/uncertainty_reason';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 15, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb
where kind = 'attribute' and id = 'decision/shaped';

update graph_nodes
set attributes = '{"kind": "ask", "since": 12, "creatable_since": 15, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb
where kind = 'attribute' and id = 'decision/from_ask';

update graph_nodes
set attributes = '{"kind": "bool", "default": false, "since": 12, "creatable_since": 15, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb
where kind = 'attribute' and id = 'decision/replaced';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb
where kind = 'attribute' and id = 'decision/decided_by';

update graph_nodes
set attributes = '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb
where kind = 'attribute' and id = 'decision/kept_by';

update graph_nodes
set attributes = '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 15, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb
where kind = 'attribute' and id = 'decision/kept_text_sum';

update graph_nodes
set attributes = '{"kind": "block[]", "since": 12, "creatable_since": 15, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb
where kind = 'attribute' and id = 'ask/shaped';

-- The version. The seed wrote the schema's version on every block type's supertag node, and the
-- schema the nodes build takes the highest of them. Each of the eight block types moves to 14, not
-- `check` alone, so every type node goes on carrying the version of the schema the store holds, as
-- 20261201075933 left them at 13; requireEveryBlockTypeCarriesTheFilesVersion fails naming a type
-- that does not, since the version served, the highest, would not show it. A bounded write sets a
-- column to a literal, so each node's whole attributes are written out: what 20261201075933 left
-- on it, its version moved from 13 to 14, and on `decision`, `reading` and `plan_role` their
-- `creatable_since` moved from 14 to 15. Nothing but a migration writes a type node, so that is
-- what each holds, and this rewrites nothing but those values (the census says why). A supertag
-- that declares no block type carries no version and is left alone.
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
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 5, "since": 12, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 14, "position": 6, "since": 12, "creatable_since": 15, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 14, "position": 7, "since": 13, "creatable_since": 15}'::jsonb
where kind = 'supertag' and id = 'plan_role';

-- The moves, as the tuples they are: a moved attribute is a later value appended under its name,
-- so each node's newest `version` and `creatable_since` tuples are the 14 and the 15 its row now
-- carries, and the earlier ones stay in its history. The tuples carry this migration's writer and
-- its time.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'ask/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/decided_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/from_ask', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_by', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/replaced', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/shaped', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'creatable_since', 'value', '15', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);
