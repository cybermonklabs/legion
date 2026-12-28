drop trigger ci_receipt_debts_settle on ci_receipt_debts;
drop function ci_receipt_debts_settle();

drop view ci_receipt_uncovered;

create view ci_receipt_uncovered as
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

-- Dropping the view dropped the read role's grants on it; give back the ones it held before the up
-- (20261224052013).
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_through, attempt, claimed_through, context, delivery_guid, head_sha, kind, object_id,
        raw_seq, raw_stream, received_at, receipt_seq, recovery_checked, repo, repository_id, stream_epoch)
        on public.ci_receipt_uncovered to dispatch_reader;
end
$$;

drop table ci_receipt_settlements;
