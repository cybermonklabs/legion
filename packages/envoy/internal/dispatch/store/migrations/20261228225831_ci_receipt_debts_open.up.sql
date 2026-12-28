-- pgmigrate:non-transactional
-- 20261228225831_ci_receipt_debts_open.up.sql
--
-- The receipt rows the CI loss scan pages through and the finish read checks: those no per-row
-- mark covers (cievents rangeReceipts, ci_loss_range_finished). The scan marks each covered row it
-- passes (covered_seq = raw_seq), so the index holds owed, ended and parked receipts and the rows
-- covered since the scan last passed them.
--
-- It is built `concurrently`, outside the runner's transaction, because every CI receipt the
-- intake applies writes ci_receipt_debts: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists ci_receipt_debts_open
    on ci_receipt_debts (raw_stream, stream_epoch, raw_seq, (coalesce(receipt_seq, 0)), delivery_guid)
    where raw_seq > covered_seq;
