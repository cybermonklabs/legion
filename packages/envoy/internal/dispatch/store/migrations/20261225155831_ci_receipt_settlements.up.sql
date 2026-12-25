create table ci_receipt_settlements (
    delivery_guid text not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    settled_at timestamptz not null default clock_timestamp(),
    primary key (delivery_guid, repo, head_sha, kind, object_id, context, attempt)
);

create or replace view ci_receipt_uncovered as
select d.* from ci_receipt_debts d
where d.raw_seq > d.answered_through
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
        select 1 from ci_receipt_settlements s
        where (s.delivery_guid, s.repo, s.head_sha, s.kind, s.object_id, s.context, s.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt));

alter table ci_event_gaps add column unapplied_from bigint;
