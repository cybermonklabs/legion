-- Block schema 16 reads a task's optional size, a whole number of minutes written
-- as a base-10 integer, and a build creates it only from 19, the version that
-- creates check's branches once the reader of branches raises the schema to 18,
-- so that no build creates a size before every build serving the store reads it.
-- This moves the creatable_since of the plan_task/size attribute node from 16 to 19
-- and changes nothing else: its since stays 16, every block type stays at the
-- version the store holds, and skills and docs stay created from 16.
-- The server installs the schema from these nodes, not from blocks.json.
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

update graph_nodes
set attributes = '{"kind": "minutes", "since": 16, "creatable_since": 19, "name": "size", "store_name": "size", "position": 6}'::jsonb
where kind = 'attribute' and id = 'plan_task/size';

-- Keep the earlier tuple in history and append the node's new value.
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values ('attribute', 'plan_task/size', 'creatable_since', 'value', '19', now(), '{"kind": "system", "id": "block-schema-plan-task-size-creatable-19"}'::jsonb, 0, null, true);
