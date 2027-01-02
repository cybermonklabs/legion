-- pgmigrate:non-transactional
-- 20270101091006_ci_receipt_debts_first_receipts.up.sql
--
-- The receipt rows with no accepted copy (copy_seq 0), by the publish time of each one's newest first
-- receipt (first_receipt_at). Each batch that the receipt intake commits reads the rows whose hold
-- that batch ends (ci_receipt_uncovered, 20270101091002_ci_receipt_copy_proof: a receipt published
-- more than a minute after the row's first receipt), to mark the check states of their heads owed;
-- the index keeps that read to a range of those rows (delivery.recordAppliedReceiptsSQL).
--
-- It is built `concurrently`, outside the runner's transaction, because every CI receipt the
-- intake applies writes ci_receipt_debts: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists ci_receipt_debts_first_receipts
    on ci_receipt_debts (first_receipt_at)
    where copy_seq = 0;
