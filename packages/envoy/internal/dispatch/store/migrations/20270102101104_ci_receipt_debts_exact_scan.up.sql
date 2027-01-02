-- pgmigrate:non-transactional
-- 20270102101104_ci_receipt_debts_exact_scan.up.sql
--
-- The receipt rows that the loss pass reads, in the order it reads them. Its ranges, its order and its
-- cursor use the exact sequence of each row's copy (ci_receipt_exact_copy_seq,
-- 20270102101102_ci_receipt_copy_proof), where ci_receipt_debts_loss_scan orders the same rows by
-- raw_seq. The index holds only the rows that no claim, answer or finished check covers.
--
-- It is built `concurrently`, outside the runner's transaction, because every CI receipt the
-- intake applies writes ci_receipt_debts: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists ci_receipt_debts_exact_scan
    on ci_receipt_debts (stream_epoch, ci_receipt_exact_copy_seq(copy_seq, raw_seq), coalesce(receipt_seq, 0), delivery_guid)
    where raw_seq > claimed_through and raw_seq > answered_through and not recovery_checked;
