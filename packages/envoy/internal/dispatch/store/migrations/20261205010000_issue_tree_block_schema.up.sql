-- 20261205010000_issue_tree_block_schema.up.sql
--
-- The block schema moves from version 15 to version 16 (this change's spec, R2, R3, R10, R11, R18
-- and R21), after 20261201193844_graph_supertags_version_15 moved every block type to 15.
-- `pmdoc/schema/blocks.json` adds, each read and created from version 16:
--
-- - the `criterion` block type, a person's statement of what they want to be able to do, holding
--   paragraphs (`paragraph+`) and carrying `parent`, declared last, after `plan_role`;
-- - `parent`, a `block[]` attribute holding at most one reference, whose `items` are ask, comment
--   and message and which names no `targets`, on `criterion`, `requirement` and `check`, after each
--   type's other attributes: the one place a node's parent is written where its rendering cannot
--   give it;
-- - `requirement`'s `serves`, a `block[]` with the targets criterion and requirement, before its
--   `parent`;
-- - `plan_task`'s `size`, of the kind `minutes`, after its other attributes (`serves`, `needs`,
--   `steps`, `parent`, `owner` and `merges`): a duration its block's text writes in hours and
--   minutes (`45m`, `2h`, `1h30m`), which its node holds in whole minutes;
-- - `plan_task`'s `skills` and `docs`, each of the kind `string[]` with no default, after `size`:
--   the skills and the repository paths its implementer should read.
--
-- `plan_task` holds a `parent` already: 20261127114415_graph_supertags_plan_task_parent declared it
-- a `block[]` read from version 7 and created from version 8, the task block a task stands under.
-- The file keeps those numbers and gives it the `items` ask, comment and message, each an item
-- kind read and created from version 16 (`item_versions`), so a task's parent may be an ask, a
-- comment or a message, as a criterion's, a requirement's and a check's may. The file declares
-- `size`, `skills` and `docs` after `parent`, `owner` (20261128205540_graph_supertags_plan_task_owner)
-- and `merges` (20261129030553_graph_supertags_plan_task_merges), so those three keep the positions
-- 3, 4 and 5 among `plan_task`'s attributes that their migrations gave them, and the new three
-- take 6, 7 and 8. On `check`, `parent` is declared after `ci_repo`
-- (20261201081635_graph_supertags_check_ci_repo, position 8), so `ci_repo` keeps 8 and `parent`
-- takes 9. No node a type migration before this one wrote moves its position.
--
-- It also widens `plan_task`'s `needs`, which every version has read: its `scope` of `document`
-- goes, so it names a plan task of its issue or of an issue above it, and it gains `items` of
-- issue, so it names an issue under its issue as well, an item kind read and created from version
-- 16 (`item_versions`). A build of version 15 reads the store's schema at its own version
-- (pmdoc.Install, asOfVersion), which leaves out every element whose `since` is 16, and its decoder
-- ignores `items` and `item_versions`, so it reads `needs` naming no scope, which takes more than
-- it took, and `parent` as the pointer at a block it was. It would read an issue a `needs` names,
-- or an ask, a comment or a message a `parent` names, as a value outside the schema, not as newer
-- content, so a build of version 16 introduces one only while every process serving the database
-- reads version 16 (pmdoc.CheckBlockPointers under docs' schemaFleet.creatable), as a page of
-- version 16 is writable only then.
--
-- The raise keeps uncreatable the elements version 16 stages: the type `plan_role`, which
-- 20261201075933_graph_supertags_plan_role adds, read from version 13, and `check`'s attribute
-- `ci_repo`, which 20261201081635_graph_supertags_check_ci_repo adds, read from version 14. A raise
-- of the version by a change that is not an element's writer sets that element's `creatable_since`
-- to the new version plus one where it stands at the new version or below, and this release writes
-- neither: the file creates each from version 17, and this migration moves the `creatable_since` of
-- the type node `plan_role` and of the attribute node `check/ci_repo` from 16 to 17 and leaves
-- their `since` as it was, as 20261201193844 moved them from 15 to 16. Every other element keeps
-- the numbers the type migrations before it gave it: `check`'s `subject` and `program` read from 6
-- and created from 7 (20261125125701_graph_supertags_check_subject), and `decision`, `reading`,
-- `decision`'s eight attributes and `ask`'s `shaped` read from 12 and created from 15
-- (20261201081635 and 20261201193844).
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file (20261109051232), so the change reaches a store only as this migration, in the
-- release of the binary that handles version 16: without it a build of version 16 installs version
-- 15, which declares none of the above. The seed already holds a `supertag` node for `criterion`,
-- which the closed list names, carrying no attribute: this makes it a block type.
--
-- Order. It is a type migration written after the store's backfill, as
-- 20261123080000_graph_supertags_plan_task_steps and every type migration after it are: it is
-- numbered above backfillVersion (cmd/dispatch/supertag_nodes_test.go), the newest migration of the
-- releases that may have run `backfill-graph-store` over graph_nodes and graph_tuples, and above
-- every type migration before it, 20261201193844 the last that moves a block type, so the runner,
-- which applies the pending migrations in ascending order, runs it after them on every store and
-- finds what they left: the version 15 on every block type, in the supertag rows 20261201193844
-- sets whole, which keep the `since` 12 and `creatable_since` 15 of `decision` and `reading` and
-- set the `since` 13 and `creatable_since` 16 of `plan_role`; the attribute row of `check`'s
-- `ci_repo` as 20261201193844 left it (position 8, `since` 14, `creatable_since` 16); the attribute
-- row of `plan_task`'s `parent` as 20261127114415 wrote it; and `plan_task`'s `needs` as the seed
-- wrote it. The issue tree's 20261205010001_issue_tree_head is dated after it, as after every type
-- migration of its release: while that migration is pending, the census reads its triggers on
-- graph_nodes and graph_tuples as a change of both tables, and a type migration after it in the
-- same deploy could no longer be admitted for bounded writes (pgmigrate's census). It needs the
-- census's size exemptions, as 20261201193844 does, and 20261129073743_pull_request_window_facts'
-- `create sequence`, a statement off the census's keep-on list, takes them from every later pending
-- migration while it is pending, so this migration's release, as 20261201193844's, requires
-- legion-envoy-v35.69.0, the first release that holds 20261129073743, to be applied first.
-- 20261202010918_pull_request_link_reads, numbered between 20261201193844 and this one, opens with
-- a `create sequence` too, so this release also requires legion-envoy-v35.108.0, the first release
-- that holds 20261202010918, to be applied first: while 20261202010918 is pending, the census
-- refuses this migration where graph_nodes or graph_tuples is above its limit. cmd/dispatch's
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs it after a backfill,
-- with the census at a one-byte limit, and holds what it leaves to the file, and
-- TestTheIssueTreeSpecMovesTheBlockSchemaOneVersion reads version 15 on a store migrated through
-- 20261201193844 and version 16 once it runs this one.
--
-- The change is stated here as rows rather than read from the file, for the reason the seed
-- copies its text in: a migration states what the database held at one version and must not
-- change when the file does. What it leaves is what the seed would build from the file as it
-- stands at version 16, and TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the two
-- together field by field. Every value a row carries is also stated as the tuple it is, a `value`
-- tuple whose kind is the attribute's name and whose far end is its value as text, and the value
-- `needs` stops carrying is retracted, as the newest tuple of an attribute decides whether a node
-- holds it (graphstore.CurrentValue).
--
-- The runner applies a migration in one transaction, so the commit is the one moment the schema
-- changes, and the triggers of 20261109051232 announce it once, at that commit, so every running
-- server installs the new types and the new version together.
--
-- Every statement is one of the two shapes the pre-deploy census admits on a table past
-- pgmigrate.CensusTableLimit, which graph_nodes and graph_tuples can be once the node store's
-- backfill has filled them: an `insert … values` of literal rows, and an `update` that sets a
-- node's whole `attributes` to a literal on the row its `where` names by the primary key,
-- `kind = … and id = …` (20261109013400), which store's
-- TestThisChildsMigrationsTouchNoTableAboveTheCensusLimit reads as an update of a type node too.
-- So no statement reads a row to write one. Every row carries now(), the start of the runner's
-- transaction, as the moment it was made or stated, as the rows of 20261201193844 do, so a reader
-- at a moment (graphstore.AsOfOut) orders this file's version-16 tuples after that file's
-- version-15 ones.
--
-- Locks. The updates take ROW EXCLUSIVE on graph_nodes and a row lock on each type or attribute
-- node they name; the inserts take ROW EXCLUSIVE on graph_nodes and graph_tuples. None blocks a
-- read, and no route or command writes a type or attribute node (requireNoRouteOrCommandWritesAType
-- in cmd/dispatch/supertag_nodes_test.go), so no request waits on those row locks.
--
-- Rolling deploy. A build of version 15 installs a store schema above its own version at its own
-- version (pmdoc.Install, asOfVersion), so it serves beside this build on one database, and reads a
-- document this build writes with an element whose `since` is 16 as holding an element it does not
-- know (pmdoc.ErrUnknownElement), which the document routes answer 409 DOC_NEWER_CONTENT. Neither
-- build creates `plan_role` or `ci_repo`, whose `creatable_since` is 17. The way back is the image
-- alone, and the store stays at version 16: a build of version 15 leaves a version
-- schema_migrations records and it has no file of as it is (pgmigrate.Reconcile) and installs the
-- store's schema at its own version, as above. A later return to this release finds the migration
-- recorded and runs nothing.
--
-- It runs once, as the runner applies every file: its inserts are not repeatable, so it joins no
-- second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go). A second run all the same
-- (the file applied by hand) stops at its first insert into graph_nodes, on the primary key of a
-- row the first run wrote, and the runner's one transaction takes back everything it wrote. The
-- migration records no event, so every tuple it writes carries the `source_event` sentinel 0, and
-- its rows carry a writer of their own, so a reader of the store can tell them from the seed's and
-- from the earlier type migrations'.

-- The supertag node becomes a block type: what the seed builds for a type of the file, its
-- content rule, who draws it, the schema's version and its place among the types (callout, ask,
-- requirement, plan_task, check, decision, reading and plan_role hold 0 to 7, so criterion holds
-- 8), with its element versions. The seed gave it no attribute (20261109051232), so the value below
-- is the whole of what the node carries. The node is changed in place and keeps the `made_at` and
-- `made_by` the seed gave it.
update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 16, "position": 8, "since": 16, "creatable_since": 16}'::jsonb
where kind = 'supertag' and id = 'criterion';

-- The attribute nodes. Each id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, with its name, its store name
-- and its position beside it. None is named for a base attribute, so each store name is its own
-- name (pmdoc/schemanodes.StoreName). A position is the attribute's place among its type's
-- attributes, counted from 0: check holds nine before parent - serves, surface, run, when,
-- negative_control, ci_check, subject, program and ci_repo - so its parent holds 9; requirement's
-- serves holds 0 and its parent 1; criterion's parent holds 0; and plan_task holds six before size
-- - serves, needs, steps, parent, owner and merges - so size holds 6, skills 7 and docs 8. The
-- store holds none of the seven before this runs: plan_task's `parent` is 20261127114415's node,
-- which an update below widens, and check's `ci_repo` is 20261201081635's node, whose
-- `creatable_since` an update below moves to 17.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'check/parent', 'attribute', 'project', 'live',
        '{"kind": "block[]", "items": ["ask", "comment", "message"], "since": 16, "creatable_since": 16, "name": "parent", "store_name": "parent", "position": 9}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'criterion/parent', 'attribute', 'project', 'live',
        '{"kind": "block[]", "items": ["ask", "comment", "message"], "since": 16, "creatable_since": 16, "name": "parent", "store_name": "parent", "position": 0}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'plan_task/docs', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "docs", "store_name": "docs", "position": 8}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'plan_task/size', 'attribute', 'project', 'live',
        '{"kind": "minutes", "since": 16, "creatable_since": 16, "name": "size", "store_name": "size", "position": 6}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'plan_task/skills', 'attribute', 'project', 'live',
        '{"kind": "string[]", "since": 16, "creatable_since": 16, "name": "skills", "store_name": "skills", "position": 7}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'requirement/parent', 'attribute', 'project', 'live',
        '{"kind": "block[]", "items": ["ask", "comment", "message"], "since": 16, "creatable_since": 16, "name": "parent", "store_name": "parent", "position": 1}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0),
       ('attribute', 'requirement/serves', 'attribute', 'project', 'live',
        '{"kind": "block[]", "targets": ["criterion", "requirement"], "since": 16, "creatable_since": 16, "name": "serves", "store_name": "serves", "position": 0}'::jsonb,
        now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0);

-- `plan_task`'s `needs` widens: its `scope` goes and it takes `items` of issue, read and created
-- from version 16. The rest of the value is what the seed gave it, which no migration since has
-- moved.
update graph_nodes
set attributes = '{"kind": "block[]", "targets": ["plan_task"], "items": ["issue"], "item_versions": {"issue": {"since": 16, "creatable_since": 16}}, "name": "needs", "store_name": "needs", "position": 1}'::jsonb
where kind = 'attribute' and id = 'plan_task/needs';

-- `plan_task`'s `parent` widens too: its attribute node is set to its whole attributes, the literal
-- 20261127114415 wrote on it, with its `items` of ask, comment and message, each read and created
-- from version 16, beside the `since` 7, the `creatable_since` 8 and the position 3 it keeps. No
-- migration since writes the node, so that is what it holds, and this rewrites nothing but those
-- values. The node keeps the `made_at` and `made_by` 20261127114415 gave it.
update graph_nodes
set attributes = '{"kind": "block[]", "items": ["ask", "comment", "message"], "item_versions": {"ask": {"since": 16, "creatable_since": 16}, "comment": {"since": 16, "creatable_since": 16}, "message": {"since": 16, "creatable_since": 16}}, "since": 7, "creatable_since": 8, "name": "parent", "store_name": "parent", "position": 3}'::jsonb
where kind = 'attribute' and id = 'plan_task/parent';

-- The staged attribute. The attribute node `check/ci_repo`, which 20261201081635 wrote and
-- 20261201193844 moved to `creatable_since` 16, is set to its whole attributes, as a bounded write
-- sets a column to a literal: what 20261201193844 left on it, its `creatable_since` at 17 in place
-- of 16. Nothing but a migration writes an attribute node, so that is what it holds, and this
-- rewrites nothing but `creatable_since` (the census says why); the node keeps the `made_at` and
-- `made_by` 20261201081635 gave it.
update graph_nodes
set attributes = '{"kind": "string", "since": 14, "creatable_since": 17, "name": "ci_repo", "store_name": "ci_repo", "position": 8}'::jsonb
where kind = 'attribute' and id = 'check/ci_repo';

-- The two base attributes each new attribute node carries, as the tuples they are, as the seed
-- states them: at the time and by the writer of the node's row.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/parent', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true);

-- What ties each new attribute to its type. A reader of the schema follows this tuple, never the
-- spelling of the node's id, so without it a node is no attribute of any type.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/parent', 'attribute_of', 'supertag', 'check', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'attribute_of', 'supertag', 'criterion', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'attribute_of', 'supertag', 'plan_task', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'attribute_of', 'supertag', 'requirement', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'attribute_of', 'supertag', 'requirement', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true);

-- The values each node this migration writes or widens carries, as the tuples they are, as the
-- seed states every type node's: a value the row holds as JSON is written as that JSON's text and
-- a string as itself, so `version` is `16` and `items` is `["issue"]`. A value a node already
-- states as its tuple is left as its writer wrote it: `plan_task/needs` states its kind, targets,
-- name, store name and position already, and `plan_task/parent` the rest of its values, so each
-- gains `items` and `item_versions` alone; and the criterion supertag node, to which the seed gave
-- no attribute, gains every value above.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/parent', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'items', 'value', '["ask", "comment", "message"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'position', 'value', '9', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'check/parent', 'store_name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'items', 'value', '["ask", "comment", "message"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'position', 'value', '0', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'criterion/parent', 'store_name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/docs', 'store_name', 'value', 'docs', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/needs', 'item_versions', 'value', '{"issue": {"since": 16, "creatable_since": 16}}', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/needs', 'items', 'value', '["issue"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'item_versions', 'value', '{"ask": {"since": 16, "creatable_since": 16}, "comment": {"since": 16, "creatable_since": 16}, "message": {"since": 16, "creatable_since": 16}}', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/parent', 'items', 'value', '["ask", "comment", "message"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'kind', 'value', 'minutes', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/size', 'store_name', 'value', 'size', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'kind', 'value', 'string[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'plan_task/skills', 'store_name', 'value', 'skills', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'items', 'value', '["ask", "comment", "message"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'position', 'value', '1', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/parent', 'store_name', 'value', 'parent', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'name', 'value', 'serves', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'position', 'value', '0', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'store_name', 'value', 'serves', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('attribute', 'requirement/serves', 'targets', 'value', '["criterion", "requirement"]', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'block_type', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'content', 'value', 'paragraph+', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'creatable_since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'position', 'value', '8', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'since', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'criterion', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true);

-- The scope `needs` no longer carries, as the retraction it is: a later tuple under the
-- attribute's name that asserts nothing, so the newest tuple of `scope` out of the node says it
-- holds none. The seed's assertion stays in its history.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/needs', 'scope', 'value', 'document', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, false);

-- The version. Every block type's supertag node carries the version of the schema the store
-- holds, and the schema the nodes build takes the highest of them, so each one moves to 16, not
-- the new type alone; requireEveryBlockTypeCarriesTheFilesVersion in
-- cmd/dispatch/supertag_nodes_test.go fails naming a type that does not, since the version served,
-- the highest, would not show it. A supertag that declares no block type carries no version and is
-- left alone. The block types the store holds at version 15 are the eight below, and `criterion`,
-- which took 16 with its values above. A bounded write sets a column to a literal, so each of the
-- eight is set to its whole attributes: the literal 20261201193844 sets on it, with 16 in place of
-- 15, and on `plan_role` its `creatable_since` at 17 in place of 16; `decision` and `reading` keep
-- their `since` 12 and `creatable_since` 15. Nothing but a migration writes a type node, and no
-- migration between 20261201193844 and this one writes one, so that is what each holds, and this
-- rewrites nothing but those values (the census says why). No two carry the same value, so each is
-- a statement of its own.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 16, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 16, "position": 1}'::jsonb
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
-- `creatable_since` tuples of `plan_role` and `check/ci_repo` are the 17 their rows carry, and the
-- versions before them stay in each node's history. `criterion` states its 16 among its values
-- above.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'check/ci_repo', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'ask', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'callout', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'check', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'decision', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'creatable_since', 'value', '17', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'plan_role', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'plan_task', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'reading', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true),
       ('supertag', 'requirement', 'version', 'value', '16', now(), '{"kind": "system", "id": "block-schema-issue-tree"}'::jsonb, 0, null, true);
