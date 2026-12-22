create table ci_receipt_debts (
    repo text not null,
    repository_id bigint not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt int not null,
    delivery_guid text not null,
    stream_epoch bigint not null,
    raw_seq bigint not null,
    received_at timestamptz not null,
    -- A claim precedes the HTTP request. A process dying before the answer is applied is not a success.
    claimed_through bigint not null default 0,
    answered_through bigint not null default 0,
    primary key (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid)
);

create index ci_receipt_debts_due on ci_receipt_debts (received_at)
    where raw_seq > claimed_through;
create index ci_receipt_debts_delivery on ci_receipt_debts (delivery_guid);

create view ci_receipt_uncovered as
select d.* from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));
