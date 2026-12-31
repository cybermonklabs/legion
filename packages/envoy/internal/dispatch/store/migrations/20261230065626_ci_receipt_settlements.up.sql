-- replaces: 20261230065626_ci_receipt_settlements.up.sql sha256:458d8af9500df1adafc6326e2cd8afc03835b8f7f7b161e8bd1dbe6428f5e376
-- The earlier text left ci_receipt_uncovered without the option security_invoker, and
-- 20261231034500_ci_status_gap_rules sets it for a database that ran that text.
--
-- A CI receipt's answer settles its delivery, not one row of it. ci_receipt_settlements holds one
-- row for each delivery (its GUID) and object (repository, head, kind, object id, context, attempt)
-- an answer has settled, and ci_receipt_uncovered leaves out every receipt row of a settled
-- delivery, so a row in a replaced copy stream incarnation no longer holds its context unread
-- forever. The view also reads a row of the delivery that is answered in another incarnation as
-- settling it, so an answer a build before this one applies during the roll settles the delivery
-- too; the seed records the deliveries whose rows were answered before the migration, and the
-- trigger ci_receipt_debts_settle records a delivery whose answered row is deleted. A trigger
-- rather than a statement in the prune, so the record is kept whichever build deletes the row,
-- the release before this one included while it still prunes during the roll.
-- Old writers can still advance the receipt position and insert commit markers. They leave the
-- ledger's checked position unset or behind, and their markers default to unverified.
create table ci_receipt_settlements (
    delivery_guid text not null,
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt bigint not null,
    status_created_at timestamptz,
    status_id bigint,
    settled_at timestamptz not null default clock_timestamp(),
    primary key (delivery_guid, repo, head_sha, kind, object_id, context, attempt)
);

create function ci_receipt_debts_settle() returns trigger language plpgsql as $$
begin
    insert into ci_receipt_settlements
        (delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id)
    values (old.delivery_guid, old.repo, old.head_sha, old.kind, old.object_id, old.context, old.attempt,
        old.status_created_at, old.status_id)
    on conflict (delivery_guid, repo, head_sha, kind, object_id, context, attempt) do update
        set status_created_at = excluded.status_created_at, status_id = excluded.status_id
        where excluded.status_created_at is not null
            and (ci_receipt_settlements.status_created_at is null
                or (excluded.status_created_at, coalesce(excluded.status_id, 0)) >
                    (ci_receipt_settlements.status_created_at, coalesce(ci_receipt_settlements.status_id, 0)));
    return old;
end $$;

create trigger ci_receipt_debts_settle before delete on ci_receipt_debts
    for each row when (old.raw_seq <= old.answered_through)
    execute function ci_receipt_debts_settle();

insert into ci_receipt_settlements
    (delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id)
select distinct on (delivery_guid, repo, head_sha, kind, object_id, context, attempt)
    delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id
from ci_receipt_debts where raw_seq <= answered_through
order by delivery_guid, repo, head_sha, kind, object_id, context, attempt,
    status_created_at desc nulls last, status_id desc nulls last
on conflict do nothing;

create or replace view ci_receipt_uncovered with (security_invoker = on) as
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
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq))
    and not exists (
        select 1 from ci_receipt_settlements s
        where (s.delivery_guid, s.repo, s.head_sha, s.kind, s.object_id, s.context, s.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and (d.status_created_at is null or (s.status_created_at is not null
                and (s.status_created_at, nullif(s.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))))
    and not exists (
        select 1 from ci_receipt_debts o
        where (o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and o.stream_epoch <> d.stream_epoch and o.raw_seq <= o.answered_through
            and (d.status_created_at is null or (o.status_created_at is not null
                and (o.status_created_at, nullif(o.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))));

alter table ci_event_positions
    add column ledger_checked_epoch bigint,
    add column ledger_checked_consumer_created bigint,
    add column ledger_checked_seq bigint;
alter table ci_receipt_commits add column verified boolean not null default false;

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (delivery_guid, repo, head_sha, kind, object_id, context, attempt, status_created_at, status_id, settled_at)
            on public.ci_receipt_settlements to dispatch_reader;
        grant select (ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
            on public.ci_event_positions to dispatch_reader;
        grant select (verified) on public.ci_receipt_commits to dispatch_reader;
    end if;
end $$;
