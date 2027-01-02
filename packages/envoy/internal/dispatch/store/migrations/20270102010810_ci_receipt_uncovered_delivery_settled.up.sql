-- ci_receipt_uncovered leaves out a receipt row whose delivery an answer settled in another copy
-- stream incarnation: a row marked so (delivery_settled_at, 20270102010809), and a row of a delivery
-- whose row of the same object in another incarnation is answered by an answer that a receipt of the
-- row's status version takes (cievents.receiptTakesAnswer), which a build before this one answers
-- without the mark during the roll. It keeps the columns, the holds and its caller's privileges and
-- row policies of its form in 20270101091002 (security_invoker). The change waits for the open reads
-- of the view, and later reads wait behind it, so a try gives up after three seconds and the runner
-- tries again.
set local lock_timeout = '3s';

create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq,
    d.recovery_checked, d.raw_stream, d.copy_seq
from ci_receipt_debts d
where d.raw_seq > d.answered_through and d.delivery_settled_at is null
    and (coalesce(d.copy_seq, 1) <> 0 or (d.stream_epoch >= coalesce(
            (select p.stream_epoch from ci_event_positions p where p.durable = 'dispatch-ci-copies' and p.worker = 0),
            d.stream_epoch)
        and not exists (
            select 1 from ci_event_positions r
            where r.durable = 'dispatch-ci-receipts' and r.worker = 0
                and r.applied_receipt_published_at > d.first_receipt_at + interval '1 minute')
        and not exists (
            select 1 from ci_receipt_withdrawals w
            where (w.repo, w.head_sha, w.kind, w.object_id, w.context, w.attempt, w.stream_epoch, w.delivery_guid) =
                    (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)
                and (w.receipt_epoch, w.receipt_seq) > (d.first_receipt_epoch, d.first_receipt_seq)
                and w.raw_seq >= d.raw_seq)))
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_NOTIFICATIONS'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq))
    and not exists (
        select 1 from ci_receipt_debts o
        where (o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
                (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and o.stream_epoch <> d.stream_epoch and o.raw_seq <= o.answered_through
            and (d.status_created_at is null
                or (o.status_created_at, coalesce(o.status_id, 0)) is not distinct from (d.status_created_at, coalesce(d.status_id, 0))
                or (o.answered_status_created_at is not null and (d.status_created_at < o.answered_status_created_at
                    or (d.status_created_at = o.answered_status_created_at
                        and (d.status_id is null or o.answered_status_id is null or d.status_id <= o.answered_status_id))))));
