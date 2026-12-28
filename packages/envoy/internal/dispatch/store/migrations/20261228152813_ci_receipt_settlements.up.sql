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
--
-- Rollback: 20261228152813_ci_receipt_settlements.down.sql, which restores the view of
-- 20261224000932 and drops what this adds.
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
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and (d.status_created_at is null or (s.status_created_at is not null
                and (s.status_created_at, coalesce(s.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))))
    and not exists (
        select 1 from ci_receipt_debts o
        where (o.delivery_guid, o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt) =
            (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt)
            and o.stream_epoch <> d.stream_epoch and o.raw_seq <= o.answered_through
            and (d.status_created_at is null or (o.status_created_at is not null
                and (o.status_created_at, coalesce(o.status_id, 0)) >= (d.status_created_at, coalesce(d.status_id, 0)))));

-- The read role dispatch_reader reads the settlement record and the columns ci_receipt_uncovered
-- now shows from ci_receipt_debts, as it reads the rest of the CI lane (20261224052013); no column
-- holds a credential, a key or a token. A grant takes no lock that a read or a write of the table
-- waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (attempt, context, delivery_guid, head_sha, kind, object_id, repo, settled_at, status_created_at,
        status_id) on public.ci_receipt_settlements to dispatch_reader;
    grant select (claim_versioned, read_attempts, status_created_at, status_id) on public.ci_receipt_uncovered
        to dispatch_reader;
end
$$;
