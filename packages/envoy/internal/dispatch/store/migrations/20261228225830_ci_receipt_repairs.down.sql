-- Run by hand once no process of this release serves (store/README.md, "A rollback run by hand is
-- one transaction"). It restores ci_receipt_uncovered to the body of 20261224000932, then drops what
-- 20261228225830_ci_receipt_repairs.up.sql added. The proofs, ends, claims and covered_seq marks go with it: a receipt
-- they alone covered is uncovered again, and the release before reads it again.
create or replace view ci_receipt_uncovered as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid, d.stream_epoch,
    d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq, d.recovery_checked, d.raw_stream
from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_NOTIFICATIONS'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));

drop view ci_receipt_owed;
drop function ci_loss_range_finished(ci_loss_recovery, text, bigint, interval);
drop function ci_receipt_owes(ci_receipt_debts);
drop function ci_receipt_ended(ci_receipt_debts);
drop function ci_receipt_covered(ci_receipt_debts);
drop function ci_receipt_legacy_attempted(ci_receipt_debts);
drop function ci_receipt_repair_drained();
drop table ci_receipt_ends;
drop table ci_receipt_proofs;
drop table ci_receipt_repairs;
drop sequence ci_receipt_claim_gen;
drop trigger ci_receipt_version_reopens on ci_receipt_debts;
drop function ci_receipt_version_reopens();
alter table ci_receipt_debts drop column covered_seq;
drop table server_process_ci_receipt_repair;
