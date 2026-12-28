-- pgmigrate:non-transactional
-- 20261228225832_ci_loss_recovery_scan.up.sql
--
-- The loss ranges the CI repair pass reads, the least recently inspected first: every range not
-- 'unknown', ordered by checked_at, which each pass moves for every range it inspects, so no range
-- is passed over for good (cievents pendingLossRanges).
--
-- It is built `concurrently` for the reasons 20261228225831 gives; a failed build leaves an
-- INVALID index, which the runner drops and builds again.
create index concurrently if not exists ci_loss_recovery_scan
    on ci_loss_recovery (checked_at, id)
    where phase <> 'unknown';
