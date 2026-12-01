-- 20261201081635_graph_supertags_check_ci_repo.up.sql
--
-- The block schema moves from version 12 to version 13, for the check block's `ci_repo`.
-- `pmdoc/schema/blocks.json` gives `check` one attribute after `program`: `ci_repo`, a string that
-- names one GitHub repository as `owner/repo`, read from version 13 and created only from version
-- 14 (`creatable_since` 14). So a build of version 13 reads and validates a stored check that
-- carries one, and refuses a write that adds one to a document that holds none.
--
-- Version 12 is 20261129151022's, which made `decision` and `reading` block types and added
-- `decision`'s eight attributes and `ask`'s `shaped`, each read from version 12 and created from
-- version 13. This file requires 20261129151022 applied first: it sets each block type's supertag
-- node to the whole attributes that file left on it, and nothing before that file states
-- `decision` or `reading` as a block type. At version 13 a build creates `decision`, `reading`,
-- every attribute of `decision` and `ask`'s `shaped`, and continues to create `plan_task`'s
-- `merges`, `owner` and `parent` and `check`'s `subject` and `program`. Their attribute nodes
-- stay as 20261125125701, 20261127114415, 20261128205540, 20261129030553 and 20261129151022 wrote
-- them: a type's attributes are its attribute nodes and their `attribute_of` tuples, never its
-- supertag node's row (pmdoc/schemanodes), so this file writes none of them, and the updates below
-- that move `decision` and `reading` to version 13 leave their `since` 12 and `creatable_since`
-- 13 as 20261129151022 gave them. The version alone makes those elements creatable.
--
-- Its release follows a deployed release that reads version 12: the first legion-envoy release
-- that carries #5542, whose migration is 20261129151022. A build of version 13 adds a `decision`
-- block, a `reading` block or an ask's `shaped` to a document that holds none. A build of version
-- 11 does not declare them, so it reads such a document as holding an element it does not know
-- (pmdoc.ErrUnknownElement) and answers 409 DOC_NEWER_CONTENT for it: while a release of this file
-- rolls, the build it replaces must read them already, and a build of version 12 does. That build
-- reads the store's schema at its own version (pmdoc.Install, asOfVersion): it leaves out
-- `ci_repo`, whose `since` is 13, and installs the schema it installed before, so it keeps
-- serving beside this one. No build of version 13 adds `ci_repo` to a document, so a build of
-- version 12 meets none until a build of version 14 writes one.
--
-- The way back is the image alone, and the store stays as it is. A build of version 12 leaves a
-- version schema_migrations records and it has no file of as it is (pgmigrate.Reconcile), installs
-- the store's schema at its own version, and reads and edits a document that holds a `decision`,
-- a `reading` or an ask's `shaped` that a build of version 13 wrote, since it reads each from
-- version 12. A later return to this release finds the migration recorded and runs nothing.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file (20261109051232), so the change reaches a store only as this migration, in the
-- release of the binary that handles version 13. The change is stated here as rows rather than
-- read from the file, for the reason the seed copies its text in: a migration states what the
-- database held at one version and must not change when the file does. What it leaves is what
-- the seed would build from the file as it stands at version 13, and
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the two together field by field.
-- Every value a row carries is also stated as the tuple it is, a `value` tuple whose kind is the
-- attribute's name and whose far end is its value as text, since a node row's attributes column
-- is the projection of its tuples.
--
-- It sorts above 20261125125703_btree_gin and 20261129073743_pull_request_window_facts: a pending
-- `create extension` or `create sequence`, each off the census's keep-on list (pgmigrate's
-- listedKind), takes the census's size exemptions from every later pending migration, and this
-- one needs them. A store that runs it has both applied already, since the release it follows
-- holds 20261129151022, which needs both applied too. No migration numbered between
-- 20261129151022 and this one holds a statement off that list: each creates or alters a table, an
-- index, a trigger or a plpgsql or sql function, drops a function it created, selects, or updates
-- rows. It is written after the store's backfill, as 20261123080000, 20261125125701,
-- 20261127114415, 20261128205540, 20261129030553 and 20261129151022 are: it is numbered above
-- backfillVersion (cmd/dispatch/supertag_nodes_test.go) and above every earlier type migration,
-- 20261129151022 the newest of them, so it runs after all of them on every store, fresh and
-- upgraded alike. Both ways it finds what 20261129151022 left and leaves the same values.
-- cmd/dispatch's TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs it after
-- a backfill, with the census at a one-byte limit, and holds what it leaves to the file.
--
-- The runner applies a migration in one transaction, so the commit is the one moment the schema
-- changes, and the triggers of 20261109051232 announce it once, at that commit, so every running
-- server installs the new attribute and the new version together.
--
-- Every statement is one of the two shapes the pre-deploy census admits on a table past
-- pgmigrate.CensusTableLimit, which graph_nodes and graph_tuples can be once the node store's
-- backfill has filled them: an `insert … values` of literal rows, and an `update` that sets
-- columns to literals on the row its `where` names by its primary key, `(kind, id)`
-- (20261109013400), in literal values. So no statement reads a row to write one: the node and each
-- tuple are written out below as the rows they are, a tuple states the value the node row above
-- it carries, and an update sets a node's whole `attributes`, the value the node held before this
-- migration with this migration's version in it. Every row carries now(), the start of the
-- runner's transaction, as the moment it was made or stated, as the rows of 20261123080000,
-- 20261125125701, 20261127114415, 20261128205540, 20261129030553 and 20261129151022 do. A reader at
-- a moment (graphstore.AsOfOut, in graphstore/read.go) orders a node's tuples by `at` first
-- (`order by kind, to_kind, to_id, at desc, seq desc`), and 20261129151022 stamps its `version`
-- tuples with now() at its own apply, so a literal stamp from before that apply would order this
-- file's version-13 tuples before that file's version-12 ones. With now(), a later apply always
-- stamps later.
--
-- It runs once, as the runner applies every file: its inserts are not repeatable, so it joins no
-- second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go). A second run all the same
-- (the file applied by hand) stops at its first insert, on graph_nodes' primary key (kind, id),
-- and the runner's one transaction takes back everything it wrote. The migration records no
-- event, so every tuple it writes carries the `source_event` sentinel 0, and its rows carry a
-- writer of their own, so a reader of the store can tell them from the seed's and from the
-- earlier type migrations'.

-- The attribute node. Its id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, with its name, its store name and
-- its position beside it. `ci_repo` is the name of no base attribute, so its store name is its own
-- name (pmdoc/schemanodes.StoreName). The position is the attribute's place among its type's
-- attributes, counted from 0: serves, surface, run, when and negative_control hold 0 to 4 (the
-- seed), ci_check 5 (20261113230000), and subject and program 6 and 7 (20261125125701), so
-- ci_repo holds 8. The store holds no `check/ci_repo` before this runs.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('attribute', 'check/ci_repo', 'attribute', 'project', 'live',
   '{"kind": "string", "since": 13, "creatable_since": 14, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0);

-- The two base attributes the new attribute node carries, as the tuples they are, as the seed
-- states them: at the time and by the writer of the node's row.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'check/ci_repo', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);

-- What ties the attribute to its type. A reader of the schema follows this tuple, never the
-- spelling of the node's id, so without it the node is no attribute of any type.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'check/ci_repo', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);

-- The values the new attribute node carries, as the tuples they are, as the seed states every
-- type node's: a value the row holds as JSON is written as that JSON's text and a string as
-- itself, so `since` is `13` and `position` is `8`.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'check/ci_repo', 'creatable_since', 'value', '14', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('attribute', 'check/ci_repo', 'store_name', 'value', 'ci_repo', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);

-- The version. Every block type's supertag node carries the version of the schema the store
-- holds, and the schema the nodes build takes the highest of them, so each one moves to 13, not
-- `check` alone. A supertag that declares no block type carries no version and is left alone. The
-- block types the store holds at this version are the seven below. A bounded write sets a column
-- to a literal, so each is set to its whole attributes: what 20261129151022 left on it, its
-- version moved from 12 to 13, with `decision`'s and `reading`'s element versions and `reading`'s
-- parents as that file gave them. Nothing but a migration writes a type node, so that is what
-- each holds, and this rewrites nothing but the version (the census says why). No two carry the
-- same value, so each is a statement of its own. Each node is changed in place and keeps the
-- `made_at` and `made_by` it was given.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 13, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 13, "position": 5, "since": 12, "creatable_since": 13}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 13, "position": 6, "since": 12, "creatable_since": 13, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 13 its row now carries, and the earlier ones
-- stay in its history. Every other value of the seven rows is the one its tuples already state.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'ask', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'callout', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'check', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'plan_task', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true),
  ('supertag', 'requirement', 'version', 'value', '13', now(), '{"kind": "system", "id": "block-schema-check-ci-repo"}'::jsonb, 0, null, true);
