-- 20261129151022_graph_supertags_decision_reading.up.sql
-- replaces: 20261129151022_graph_supertags_decision_reading.up.sql sha256:430c6e3479ad9e8a9a649187d37b63f230780feb729343642d10bf4bc59cdf3a
-- replaces: 20261129151022_graph_supertags_decision_reading.up.sql sha256:5175b48b3b05914fa6d5a3e11286ee67cd3dade60c21dafc60b765d61e34a5d2
-- replaces: 20261129151022_graph_supertags_decision_reading.up.sql sha256:55f1f5ead6f0652b412f822e96973cc0b1ab0c598b3a2fcd9925808c370ecca0
-- replaces: 20261129151022_graph_supertags_decision_reading.up.sql sha256:6c9104a5eac7b97278d0cc66e36607ea64fc1233dc07bae9819e34cf59061e76
--
-- The block schema moves from version 11 to version 12, for the decision and reading block
-- types. `pmdoc/schema/blocks.json` added two typed blocks and one attribute of `ask`, each read
-- from version 12. This file declares `decision` and `reading`, every attribute of `decision`, and
-- `ask`'s `shaped` created only from version 13 (`creatable_since` 13), so a build of version 12
-- reads and validates a stored one and refuses to create one:
--
-- - `decision`, an agent's decision, holding any blocks (`block+`), with the attributes
--   `uncertainty` (an enum of low, medium and high with no default), `uncertainty_reason`,
--   `shaped` (a `block[]` with no targets), `from_ask` (of the kind `ask`), `replaced` (a bool,
--   default false), and three the server owns and markdown never carries: `decided_by`,
--   `kept_by` and `kept_text_sum`;
-- - `reading`, an agent's reading of a decision, holding paragraphs (`paragraph+`), which names
--   its parents, `decision` and `ask`: it stands only at the end of one of them, after that
--   block's own content, and in no node group;
-- - `ask`'s `shaped`, a `block[]` with no targets, after `copied_from_document`.
--
-- Later type migrations raised that `creatable_since` on each of them: 20261201075933 to 14, and
-- 20261201081635 to 15, the value pmdoc/schema/blocks.json holds now.
--
-- The file also gives `ask`'s `invalid` the field `markdown: false`, which the server read by the
-- attribute's name before: markdown never carries it. `ask` keeps its content rule.
--
-- Version 11 is 20261129030553's, which added `plan_task`'s `merges` read from version 11 and
-- created from version 12, and this file applies after it. Version 8 is 20261128205540's, which
-- added `plan_task`'s `owner` read from version 8 and created from version 9, and version 7 is
-- 20261127114415's, which added `plan_task`'s `parent` read from version 7 and created from
-- version 8. At version 12 a build creates `plan_task`'s `merges`, and continues to create
-- `plan_task`'s `owner` and `parent` and `check`'s `subject` and `program` (which 20261125125701
-- declared read from version 6 and created from version 7). Their attribute nodes stay as those
-- migrations wrote them: a type's attributes are its attribute nodes and their `attribute_of`
-- tuples (pmdoc/schemanodes), never its supertag node's row, so this file writes none of them, and
-- the update below that moves `plan_task`'s supertag node to version 12 leaves `merges`, `owner`,
-- `parent` and `steps` as they are.
--
-- A type is a node of the store, and the server installs the schema it builds from those nodes,
-- not the file (20261109051232), so the change reaches a store only as this migration, in the
-- release of the binary that handles version 12. The seed already holds a `supertag` node for
-- `decision` and one for `reading`, which the closed list names, carrying no attribute: this
-- moves both to block types. A build of version 11, which holds
-- 20261129030553_graph_supertags_plan_task_merges and not this file, reads the store's schema at
-- its own version (pmdoc.Install, asOfVersion): it leaves out every element whose `since` is 12,
-- and its decoder ignores the two fields it does not know (`parents`, `markdown`). So it installs
-- the schema it installed then and keeps serving.
--
-- It is written after the store's backfill, as 20261123080000, 20261125125701, 20261127114415,
-- 20261128205540 and 20261129030553 are: it is numbered above backfillVersion
-- (cmd/dispatch/supertag_nodes_test.go) and above every earlier type migration, 20261129030553
-- the newest of them, so it runs after all of them on every store that applies the files one by
-- one. On each store that runs it, it finds what 20261129030553 left and leaves the same values.
-- A store whose schema_migrations records no version runs the baseline 20261222175100 instead,
-- which covers this file: it records the file and runs none of its statements.
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema runs it, and every migration
-- after it, over a backfilled store and holds the resulting schema to the file as it stands now.
--
-- The change is stated here as rows rather than read from the file, for the reason the seed
-- copies its text in: a migration states what the database held at one version and must not
-- change when the file does. What it leaves is what the seed would build from the file as it
-- stands at version 12. TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the store that
-- every migration leaves to the file as it stands now, field by field. Later type migrations write
-- the type nodes again and raise the `creatable_since` of the nine attribute nodes this file adds,
-- so no test holds what this file leaves to the version-12 file. Every value a row carries is also
-- stated as the tuple it is, a `value` tuple whose kind is the attribute's name and whose far end
-- is its value as text, since a node row's attributes column is the projection of its tuples.
--
-- The runner applies this file in one transaction, so the commit is the one moment the schema
-- changes, and the triggers of 20261109051232 announce it once, at that commit, so every running
-- server installs the new types and the new version together.
--
-- Every statement inserts literal rows or updates a row named by its primary key `(kind, id)`
-- (20261109013400), setting columns to literals. No statement reads a row to write one: each node and
-- each tuple is written out below as the row it is, a tuple states the value the node row above
-- it carries, and an update sets a node's whole `attributes`, the value the node held before this
-- migration with this migration's values in it. Every row it inserts carries now(), the start of
-- the runner's transaction, as the moment it was made or stated, as the rows of 20261123080000,
-- 20261125125701, 20261127114415, 20261128205540 and 20261129030553 do; a node it updates keeps
-- the `made_at` and `made_by` it had. 20261129030553 stamps its `version`
-- tuples with now() at its own apply, so this file's, stamped with now() at a later apply, carry a
-- later `at`. A reader at a moment (graphstore.AsOfOut, in graphstore/read.go) keeps the newest
-- tuple at or before that moment for each far end (`order by kind, to_kind, to_id, at desc, seq
-- desc`), so `at` orders only tuples that share a far end: the `version` tuples 11 and 12 have
-- different far ends, and a read after this apply answers both.
--
-- It runs once, as the runner applies every file: its inserts are not repeatable, so it joins no
-- second run (typeMigrations in cmd/dispatch/supertag_nodes_test.go). A second run all the same
-- (the file applied by hand) has no runner transaction around it. It fails at its first insert
-- into graph_nodes, on the primary key of a row the first run wrote, after the two updates of the
-- `decision` and `reading` nodes above that insert have run. Under psql's --single-transaction the
-- failure takes those updates back. Outside one transaction they stay and set both nodes back to
-- this file's values, and without ON_ERROR_STOP psql then runs every statement after the failure
-- too. The
-- migration records no event, so every tuple it writes carries the `source_event` sentinel 0, and
-- its rows carry a writer of their own, so a reader of the store can tell them from the seed's
-- and from the earlier type migrations'.
--
-- The body's comment "(the census says why)" above the updates of graph_nodes that move the five
-- older block types to version 12 names the pre-deploy migration census, which held a migration to
-- bounded writes when this file was written. Dispatch has no such census now, and no check holds
-- this file to bounded writes. The runner's lock timeouts bound this migration's lock waits
-- (internal/pgmigrate/doc.go, "Lock waits and retries"), and before merge pgmigrate.CheckEdits,
-- which CI's edited_migrations test runs, refuses a change of its statements.

-- The two supertag nodes become block types: what the seed builds for a type of the file, its
-- content rule, who draws it, the schema's version and its place among the types (callout, ask,
-- requirement, plan_task and check hold 0 to 4, so decision holds 5 and reading 6), with the
-- element versions the file gives each and, on `reading`, its parents. The seed gave neither an
-- attribute (20261109051232), so each value below is the whole of what the node carries. Each
-- node is changed in place and keeps the `made_at` and `made_by` the seed gave it. The two take
-- different values, so each is a statement of its own.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 12, "position": 5, "since": 12, "creatable_since": 13}'::jsonb
where kind = 'supertag' and id = 'decision';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 6, "since": 12, "creatable_since": 13, "parents": ["decision", "ask"]}'::jsonb
where kind = 'supertag' and id = 'reading';

-- The attribute nodes. Each id is `<supertag>/<store name>`, and its attributes are what the seed
-- builds for an attribute of the file: the attribute's own JSON, with its name, its store name
-- and its position beside it. None is named for a base attribute, so each store name is its own
-- name (pmdoc/schemanodes.StoreName). A position is the attribute's place among its type's
-- attributes, counted from 0: `ask` holds ten before `shaped`, so `shaped` holds 10. The store
-- holds none of the nine before this runs: the seed writes no attribute of `decision` and none
-- of `ask` named `shaped`, 20261123080000 writes `plan_task/steps`, 20261125125701 writes
-- `check/subject` and `check/program`, 20261127114415 writes `plan_task/parent`,
-- 20261128205540 writes `plan_task/owner`, and 20261129030553 writes `plan_task/merges`.
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('attribute', 'decision/uncertainty', 'attribute', 'project', 'live',
   '{"kind": "enum", "choices": ["low", "medium", "high"], "since": 12, "creatable_since": 13, "name": "uncertainty", "store_name": "uncertainty", "position": 0}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/uncertainty_reason', 'attribute', 'project', 'live',
   '{"kind": "string", "since": 12, "creatable_since": 13, "name": "uncertainty_reason", "store_name": "uncertainty_reason", "position": 1}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/shaped', 'attribute', 'project', 'live',
   '{"kind": "block[]", "since": 12, "creatable_since": 13, "name": "shaped", "store_name": "shaped", "position": 2}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/from_ask', 'attribute', 'project', 'live',
   '{"kind": "ask", "since": 12, "creatable_since": 13, "name": "from_ask", "store_name": "from_ask", "position": 3}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/replaced', 'attribute', 'project', 'live',
   '{"kind": "bool", "default": false, "since": 12, "creatable_since": 13, "name": "replaced", "store_name": "replaced", "position": 4}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/decided_by', 'attribute', 'project', 'live',
   '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 13, "name": "decided_by", "store_name": "decided_by", "position": 5}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/kept_by', 'attribute', 'project', 'live',
   '{"kind": "actor", "server": true, "markdown": false, "since": 12, "creatable_since": 13, "name": "kept_by", "store_name": "kept_by", "position": 6}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'decision/kept_text_sum', 'attribute', 'project', 'live',
   '{"kind": "string", "server": true, "markdown": false, "since": 12, "creatable_since": 13, "name": "kept_text_sum", "store_name": "kept_text_sum", "position": 7}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0),
  ('attribute', 'ask/shaped', 'attribute', 'project', 'live',
   '{"kind": "block[]", "since": 12, "creatable_since": 13, "name": "shaped", "store_name": "shaped", "position": 10}'::jsonb,
   now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0);

-- `ask`'s `invalid` takes `markdown: false` and nothing else changes on it: the rest of the value
-- is what the seed gave it.
update graph_nodes
set attributes = '{"kind": "string", "server": true, "name": "invalid", "store_name": "invalid", "position": 7, "markdown": false}'::jsonb
where kind = 'attribute' and id = 'ask/invalid';

-- The two base attributes each new attribute node carries, as the tuples they are, as the seed
-- states them: at the time and by the writer of the node's row.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'ask/shaped', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'state', 'value', 'live', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'visibility', 'value', 'project', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true);

-- What ties each attribute to its type. A reader of the schema follows this tuple, never the
-- spelling of the node's id, so without it a node is no attribute of any type.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'ask/shaped', 'attribute_of', 'supertag', 'ask', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'attribute_of', 'supertag', 'decision', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true);

-- The values each node this migration writes or moves carries, as the tuples they are, as the
-- seed states every type node's: a value the row holds as JSON is written as that JSON's text and
-- a string as itself, so `version` is `12`, `parents` is `["decision", "ask"]` and `markdown` is
-- `false`. A value a node already states as its tuple is left as the seed wrote it: `ask/invalid`
-- states its kind, server flag, name, store name and position already, so it gains `markdown`
-- alone; and the two supertag nodes, to which the seed gave no attribute, gain every value above.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('attribute', 'ask/invalid', 'markdown', 'value', 'false', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'name', 'value', 'shaped', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'position', 'value', '10', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'ask/shaped', 'store_name', 'value', 'shaped', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'kind', 'value', 'actor', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'markdown', 'value', 'false', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'name', 'value', 'decided_by', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'position', 'value', '5', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'server', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/decided_by', 'store_name', 'value', 'decided_by', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'kind', 'value', 'ask', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'name', 'value', 'from_ask', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'position', 'value', '3', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/from_ask', 'store_name', 'value', 'from_ask', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'kind', 'value', 'actor', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'markdown', 'value', 'false', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'name', 'value', 'kept_by', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'server', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_by', 'store_name', 'value', 'kept_by', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'markdown', 'value', 'false', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'name', 'value', 'kept_text_sum', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'position', 'value', '7', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'server', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/kept_text_sum', 'store_name', 'value', 'kept_text_sum', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'default', 'value', 'false', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'kind', 'value', 'bool', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'name', 'value', 'replaced', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'position', 'value', '4', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/replaced', 'store_name', 'value', 'replaced', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'kind', 'value', 'block[]', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'name', 'value', 'shaped', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'position', 'value', '2', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/shaped', 'store_name', 'value', 'shaped', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'choices', 'value', '["low", "medium", "high"]', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'kind', 'value', 'enum', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'name', 'value', 'uncertainty', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'position', 'value', '0', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty', 'store_name', 'value', 'uncertainty', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'kind', 'value', 'string', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'name', 'value', 'uncertainty_reason', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'position', 'value', '1', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('attribute', 'decision/uncertainty_reason', 'store_name', 'value', 'uncertainty_reason', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'block_type', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'content', 'value', 'block+', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'position', 'value', '5', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'decision', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'block_type', 'value', 'true', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'content', 'value', 'paragraph+', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'creatable_since', 'value', '13', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'parents', 'value', '["decision", "ask"]', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'position', 'value', '6', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'render', 'value', 'host', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'since', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'reading', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true);

-- The version. Every block type's supertag node carries the version of the schema the store
-- holds, and the schema the nodes build takes the highest of them, so each one moves to 12, not
-- the two new types alone. A supertag that declares no block type carries no version and is left
-- alone. The block types the store holds at this version are the five below, and `decision` and
-- `reading`, which took 12 with their values above. A bounded write sets a column to a literal, so
-- each of the five is set to its whole attributes: what 20261129030553 left on it, its version
-- moved from 11 to 12. Nothing but a migration writes a type node, so that is what each holds, and
-- this rewrites nothing but the version (the census says why). No two carry the same value, so
-- each is a statement of its own.
update graph_nodes
set attributes = '{"block_type": true, "content": "block+", "render": "host", "version": 12, "position": 0}'::jsonb
where kind = 'supertag' and id = 'callout';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+ bullet_list?", "render": "host", "version": 12, "position": 1}'::jsonb
where kind = 'supertag' and id = 'ask';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 2, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'requirement';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 3, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'plan_task';

update graph_nodes
set attributes = '{"block_type": true, "content": "paragraph+", "render": "host", "version": 12, "position": 4, "since": 3, "creatable_since": 3}'::jsonb
where kind = 'supertag' and id = 'check';

-- The move, as the tuple it is: a moved attribute is a later value appended under its name, so
-- each block type's newest `version` tuple is the 12 its row now carries, and the earlier ones
-- stay in its history. `decision` and `reading` state their 12 among their values above.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'ask', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'callout', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'check', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'plan_task', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true),
  ('supertag', 'requirement', 'version', 'value', '12', now(), '{"kind": "system", "id": "block-schema-decision-reading"}'::jsonb, 0, null, true);
