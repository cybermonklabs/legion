-- replaces: 20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql sha256:bbefe58672739b4af71f220954a64f12a569068c81b99b2864420754f87530d5
-- replaces: 20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql sha256:faadb597cebb0c2ec029198d52c3f6121bd523fdcebf352a58443abc9fb4e503
-- Block schema 16 reads a task's optional size, a whole number of minutes written
-- as a base-10 integer, and creates it only from 19, the version that creates
-- check's branches, so that no build creates a size before every build that
-- serves the store reads it. This moves the creatable_since of the plan_task/size
-- attribute node from 16 to 19 and changes nothing else: its since stays 16,
-- every block type keeps its version, and skills and docs stay created from 16.
-- The server installs the schema from these nodes, not from blocks.json.
-- A build at version 16, 17 or 18 sets a size only as the version-16 build of the release
-- before writes it, its count followed by `m`, which every build that serves the store reads;
-- a build at version 19 or above creates it as the whole number of minutes above.
--
-- Only migrations write type nodes. The attribute node keeps every other field
-- 20261210181500_graph_supertags_plan_task_size_skills_docs wrote, and appends its
-- new creatable_since as a value tuple.
--
-- Every statement is a literal write: the update names a primary key, and the
-- tuple is a literal row, so the migration reads no table.
-- It requires 20261210181500_graph_supertags_plan_task_size_skills_docs to be
-- applied first.
--
-- Locks are ROW EXCLUSIVE on graph_nodes and graph_tuples, and a row lock on the
-- one updated node. No request writes a type node, and reads are not blocked.
-- The runner applies this file once in one transaction; the type-node triggers
-- announce the change at commit. A manual second run appends a second tuple of
-- the same value and leaves the node as it was. Roll back the image alone: an
-- older build installs the newer store at its own version, which then creates no
-- size either. Returning to this image finds the migration recorded.
-- TestThePlanTaskSizeCreatableMoveInstallsFromTheStore runs it over a backfilled store of the
-- release before, whose store creates size from 16, and the store it leaves must build the file's
-- schema.

update graph_nodes
set attributes = '{"kind": "minutes", "since": 16, "creatable_since": 19, "name": "size", "store_name": "size", "position": 6}'::jsonb
where kind = 'attribute' and id = 'plan_task/size';

-- Keep the earlier tuple in history and append the node's new value.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-plan-task-size-creatable-19"}'::jsonb, 0, null, true);
