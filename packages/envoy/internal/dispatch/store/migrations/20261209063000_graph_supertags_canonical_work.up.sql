-- 20261209063000_graph_supertags_canonical_work.up.sql
--
-- The types of canonical work and of its operations: one supertag node each, canonical_work and
-- canonical_work_operation, with the two base-attribute tuples every node of this store carries.
-- A canonical work's node and an operation's node carry these supertags (graphstore's
-- KindCanonicalWork and KindCanonicalWorkOperation, workgraph's KindNode and KindOperationNode),
-- and the store's writer refuses a node whose supertag the store holds no type of
-- (graphstore.ErrSupertagNotHeld), so the canonical writers need both types before they write.
-- Neither declares block_type: canonical work and operations are not document blocks, so the
-- block schema the server installs reads past both and stays at version 17. Neither has an
-- attribute node: the facts of a work and of an operation are value tuples their writer states.
--
-- The seven canonical tables are created by 20261210030531_canonical_work_records, and this file
-- holds the declarations alone. graph_tuples carries the question-map triggers of 20261203165025,
-- which are not on the census's reviewed list, and the census admits a write of graph_tuples beside
-- them only where it proves that none runs for the migration's writes. It proves that only where
-- every statement of the migration is a bounded insert into graph_tuples naming kind and to_kind as
-- bare constants, a bounded write of an ordinary table the database holds before the pending
-- migrations, or a set or reset of lock_timeout or statement_timeout (cmd/dispatch/README.md,
-- "Pre-deploy census"). A create table is none of them.
--
-- Prerequisites: apply the releases holding 20261125125703_btree_gin,
-- 20261129073743_pull_request_window_facts and 20261202010918_pull_request_link_reads first, and
-- a release holding 20261207134734_event_write_ids, as 20261208121500_graph_supertags_plan_task_issue
-- requires: the first three remove the census's size exemptions from later pending migrations, and
-- the last installs the question-revision triggers of 20261203165024 on graph_nodes and
-- 20261203165025 on graph_tuples, whose installed definitions the census reads.
--
-- It sorts below 20261209083726_primary_version_issue_lock_order on purpose, and a deployment can
-- meet both pending in one census. The graph_tuples proof refuses a migration after an earlier
-- pending migration that creates or replaces a function, a procedure, a trigger or a view, since a
-- write of graph_tuples can run that code and the census reads no function's body (pgmigrate's
-- questionEarlier and codeChange, internal/pgmigrate/question_triggers.go), and
-- 20261209083726 replaces the function embeddings_enqueue_issue_spec. Sorted below it, this file
-- meets that definition as a later pending migration, which the proof does not read. The two
-- migrations that can be pending before it change nothing the proof reads:
-- 20261208121500_graph_supertags_plan_task_issue writes graph_nodes by literal inserts and updates
-- by primary key and graph_tuples by literal inserts naming kind and to_kind as bare constants, none
-- a copied_from tuple to an ask, each a write the proof reads whole (questionWrite); and
-- 20261208152428_definition_question_owed adds a column with a constant default to definitions and
-- an index of it, statements that name neither graph table nor any relation this file writes and
-- create no code.
--
-- Bounded writes only: two literal node rows and four literal tuple rows, with no select, CTE or
-- on conflict, and no other statement. No existing row is read. The nodes stand in ascending
-- (kind, id), before every tuple, and the tuples in the order of their node, then their kind.
-- Every row is dated '2026-12-09 06:30:00+00', a literal at this migration's version, and signed by
-- a writer of its own, `{"kind": "system", "id": "canonical-work-graph"}`, which no other migration
-- signs with.
-- The stamp is not now(), as 20261123174710_lens_catalogue's is not, since no later `at` has to win
-- over one of these: nothing else states a tuple out of either node, as no route or command writes
-- a type node. The migration records no event, so every row carries the source_event sentinel 0.
-- The triggers of 20261109051232 announce the two supertag rows once, at commit, and the server
-- installs the block schema it installed before.
-- TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt holds the store to the closed list of types
-- (closedSupertags in cmd/dispatch/supertag_nodes_test.go), which names both, and
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema judges this file's census
-- over a backfilled store at a one-byte table limit, in the step after the 20261207134734 checkpoint
-- (appliedBeforeLaterMigrations), where 20261208121500 and 20261208152428 are pending before it and
-- 20261209083726 after it. This post-backfill migration runs once, as the
-- runner applies every file, and joins no second run (typeMigrations); a run by hand stops at its
-- first insert, on graph_nodes' primary key (kind, id), and writes nothing.
--
-- Rolling deploy and rollback: roll back the image alone, leaving the two nodes, their four tuples
-- and this migration's record in place. The release before, read at 843acbaa181a (paths under
-- packages/envoy), does this with each:
-- - The record: pgmigrate.Reconcile leaves a recorded version it has no file of as it is
--   (internal/pgmigrate/identity.go:265-267 and 305-308), so its boot passes this record. Its
--   `envoy-dispatch versions` reports the version as NO FILE and exits 1
--   (internal/pgmigrate/identity.go:592-594 and 608-610, cmd/dispatch/census.go:131-133 and
--   145-147), as it does for every version a later release applied.
-- - The two nodes and their tuples: its boot installs the block schema from the store
--   (cmd/dispatch/startup_database.go:74, internal/dispatch/pmdoc/schemanodes/install.go:66-72).
--   schemanodes.Read decodes each node's attributes, `{}`, as SupertagAttributes that set nothing
--   (internal/dispatch/graphstore/attributes.go:189-194) and skips a supertag node that declares no
--   block type (internal/dispatch/pmdoc/schemanodes/schemanodes.go:196-199), so pmdoc.Install gets
--   the schema it got before. GET /api/v1/schema/blocks lists both as store types with no attribute
--   (internal/dispatch/pmdoc/schemanodes/store_types.go:56-70, internal/dispatch/api/schema.go:129-141).
--   No code of that release names either type, so it writes no node of one.
-- A later return to this image finds the migration recorded and runs nothing. After canonical
-- activation the way back is the one 20261210030531's header gives: a compatible fix-forward
-- release, never an incapable writer over activated canonical work.

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values
  ('supertag', 'canonical_work', 'supertag', 'project', 'live', '{}'::jsonb, '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0),
  ('supertag', 'canonical_work_operation', 'supertag', 'project', 'live', '{}'::jsonb, '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0);

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
values
  ('supertag', 'canonical_work', 'state', 'value', 'live', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work', 'visibility', 'value', 'project', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work_operation', 'state', 'value', 'live', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true),
  ('supertag', 'canonical_work_operation', 'visibility', 'value', 'project', '2026-12-09 06:30:00+00', '{"id": "canonical-work-graph", "kind": "system"}', 0, null, true);
