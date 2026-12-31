-- 20261223070200_search_records_degraded.up.sql
--
-- A search record names the mark of the answer its search gave:
--   degraded        the reason the answer's degraded member names: embedder_unavailable,
--                   meaning_timeout, indexes_building or meaning_partial (api's
--                   SearchRecordDegradedReasons); null for an answer that was not marked.
--   degraded_cause  the reason's cause, where it takes one: graph_missing, graph_cold,
--                   reach_failed, graph_held or filter_budget beside meaning_partial, and
--                   slots_busy, no_embedder, embed_timeout, embed_cancelled or embed_failed
--                   beside embedder_unavailable (api's SearchRecordDegradedCauses); null otherwise.
-- Every record stored before this migration holds null in both.
--
-- Two nullable columns with no default, and their checks added not valid: the add writes the
-- catalog alone, and not valid reads no stored row while it still refuses every row written after
-- it (internal/dispatch/store/README.md, "Rolling releases"). No release validates the checks:
-- every row below them holds nulls. The release before this one names its columns in its insert
-- and neither of these, so it keeps storing records beside this one while the release rolls.
--
-- Locks: ACCESS EXCLUSIVE on search_records, for the catalog writes alone. Every search inserts its
-- record, and each insert queues behind the lock request while it waits, so the lock_timeout is
-- short; the runner tries the migration again within its budget. Rollback: an image rollback alone;
-- this file's .down.sql drops both columns, and their checks with them.
set local lock_timeout = '500ms';
alter table search_records add column degraded text, add column degraded_cause text;
alter table search_records
    add constraint search_records_degraded_check
        check (degraded in ('embedder_unavailable', 'meaning_timeout', 'indexes_building', 'meaning_partial')) not valid,
    add constraint search_records_degraded_cause_check
        check (degraded_cause in ('graph_missing', 'graph_cold', 'reach_failed', 'graph_held', 'filter_budget', 'slots_busy', 'embed_timeout', 'embed_cancelled', 'embed_failed', 'no_embedder')) not valid;
