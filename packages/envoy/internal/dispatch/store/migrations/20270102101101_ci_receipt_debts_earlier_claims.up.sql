-- pgmigrate:non-transactional
-- 20270102101101_ci_receipt_debts_earlier_claims.up.sql
--
-- The claims that the loss pass takes back: a claim on a receipt row that names a status version,
-- written outside a transaction that follows the status-version rule, so by a Dispatch of a release
-- before 20270102101100, whose answer that rule refuses to settle. The index serves the pass's
-- timeOlderClaims, which gives such a claim a fresh claimed_at where an earlier release left it at
-- claimed_at = 'infinity' and no ci_repair_outbox row holds its answer, so that releaseLapsedClaims
-- frees it once CIRepairClaimLease has passed (cievents.RepairStep.releaseLapsedClaims). The index
-- holds only such claims, which exist only while a roll or a rollback crosses that release, so each
-- pass reads an empty index.
--
-- It is built `concurrently`, outside the runner's transaction, because every CI receipt the
-- intake applies writes ci_receipt_debts: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists ci_receipt_debts_earlier_claims
    on ci_receipt_debts (stream_epoch)
    where claimed_through > 0 and not claim_versioned and status_created_at is not null;
