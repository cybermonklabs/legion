-- pgmigrate:non-transactional
-- 20270101091005_ci_receipt_debts_first_only.up.sql
--
-- The receipt rows that name no accepted copy (copy_seq 0), by copy stream epoch and lower bound. The
-- covered-gap rule (ci_loss_range_covered, 20270101091002_ci_receipt_copy_proof) looks for such a row
-- at or below each loss range's last copy each time the record or the window evidence stamp reads the
-- lane gap's end (ci_lane_gap_to). A row leaves the index once its receipt names the accepted copy, so
-- it holds only the deliveries whose copy the listener has not yet confirmed.
--
-- It is built `concurrently`, outside the runner's transaction, because every CI receipt the
-- intake applies writes ci_receipt_debts: a concurrent build takes SHARE UPDATE EXCLUSIVE, which no
-- ordinary read or write waits on. A failed build leaves an INVALID index of this name, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists ci_receipt_debts_first_only
    on ci_receipt_debts (stream_epoch, raw_seq)
    where copy_seq = 0;
