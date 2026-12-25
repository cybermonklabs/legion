-- 20261223070300_related_checks_cross_project_leg.up.sql
--
-- The related-item check of a write that is a question also reads the answered questions of the
-- other projects, on a leg of its own, and waits for that leg at most its grace once its meaning
-- stage has answered. These columns record the leg beside keyword_ms, meaning_ms and total_ms.
-- Null in all three means the leg did not run, as for a write that is not a question, a check that
-- ran no meaning search, and a check whose meaning stage fell back to keywords, as its reason says.
--
-- cross_project_ms is the leg's own time in milliseconds, from its start to its answer, or to the
-- end of the check's wait for it where it had not answered by then; null for a leg that never
-- started (no_connection). cross_project_dropped is false where the check's answer carries the
-- leg's answer, true where it carries nothing of the leg. cross_project_drop_reason, null unless
-- the leg was dropped, says why: grace_ended, the check's wait for it ended while it read;
-- slot_wait, the wait ended while it still waited for a meaning-search slot; read_failed, its read
-- failed; no_connection, the store refused the connection the leg reads on.
--
-- The columns are nullable with no default, so adding them rewrites no row, and the release before
-- this one, which names each column it inserts, writes null in all three. Both checks are added
-- not valid, so they read no stored row; every stored row holds null in the columns they read,
-- which both admit. Rollback: an image rollback alone; this file's .down.sql drops the columns.
alter table related_checks
    -- Milliseconds, as keyword_ms, meaning_ms and total_ms beside it are integer.
    -- squawk-ignore prefer-bigint-over-int
    add column cross_project_ms integer,
    add column cross_project_dropped boolean,
    add column cross_project_drop_reason text,
    add constraint related_checks_cross_project_drop_reason_check
        check (cross_project_drop_reason in ('grace_ended', 'slot_wait', 'read_failed', 'no_connection')) not valid,
    add constraint related_checks_cross_project_dropped_check
        check ((cross_project_drop_reason is not null) = coalesce(cross_project_dropped, false)) not valid;
