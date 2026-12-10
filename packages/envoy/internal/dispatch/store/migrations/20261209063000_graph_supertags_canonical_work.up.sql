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
-- holds the declarations alone.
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
-- TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema applies this file over a
-- backfilled store. This post-backfill migration runs once, as the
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
