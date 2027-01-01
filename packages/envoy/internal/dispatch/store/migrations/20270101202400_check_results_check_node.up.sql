-- 20270101202400_check_results_check_node.up.sql — a result recorded against a check node.
--
-- A check of an issue's conversation tree is a graph node (graph_nodes kind 'check', addressed
-- dispatch://check/<uuid>), not a block of a document. Its result is a row of this table, as a
-- block's is, so every reader of results reads one table. Such a row names no document:
-- check_artifact_id is null and check_block_id holds the node's address, which no block id can
-- hold, so every reader that prints a check by its block id prints the node's address.
-- check_revision is the revision of the node's accepted version the result was recorded against
-- (the seq of the last tuple from the node at that version, as the tree read's revision gives it),
-- and is null on a block's result. check_version is 0 on a node's result and check_sha256 the
-- digest of the accepted version's words.
--
-- check_results_check_node holds a row to one of the two: not valid, so it scans no stored row
-- and refuses every row written after it; 20270101202401 validates it.
--
-- Rolling deploy: the release before writes only block results, which keep to the check. A row
-- for a node is written only by this release. Each list read of the release before filters on
-- check_artifact_id, so it leaves a node's result out. Through the release before, a retraction
-- of a node's result by PUT /api/v2/results/{id}/state is stored and answered 500, and a
-- supersession of one is answered 500 and stores nothing. Dropping not null and adding a nullable
-- column rewrite nothing. A rollback is an image rollback: the release before writes nothing this
-- migration refuses.
set local lock_timeout = '3s';

alter table check_results
    -- A node's result names no document; the release before leaves such a row out (above).
    -- squawk-ignore ban-drop-not-null
    alter column check_artifact_id drop not null,
    add column check_revision bigint,
    add constraint check_results_check_node check (
        (check_artifact_id is not null and check_revision is null)
        or (check_artifact_id is null and check_revision is not null
            and check_block_id ~ '^dispatch://check/[0-9a-f]{8}-([0-9a-f]{4}-){3}[0-9a-f]{12}$')
    ) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (check_revision) on check_results to dispatch_reader;
  end if;
end
$$;
