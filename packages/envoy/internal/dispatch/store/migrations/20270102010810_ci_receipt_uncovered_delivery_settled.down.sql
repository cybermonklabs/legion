set local lock_timeout = '3s';

create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq,
    d.recovery_checked, d.raw_stream, d.copy_seq
from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and coalesce(d.copy_seq, 1) <> 0
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_NOTIFICATIONS'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));
