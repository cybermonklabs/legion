set local lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint,
    add column copy_wait_through bigint not null default 0;

-- copy_wait_through is kept for the release before; the pass reads a row as soon as its range is
-- ready. A constant default adds the column without a rewrite.

-- ci_receipt_exact_copy_seq is the sequence of a ci_receipt_debts row's copy in its stream, or null
-- where the row holds only a lower bound of it: raw_seq where copy_seq is null (a receipt that names
-- its copy's own sequence), copy_seq where it is above 0 (the copy the stream accepted), and null
-- where it is 0 (a receipt stored before its copy, with no copy accepted).
create function ci_receipt_exact_copy_seq(copy_seq bigint, raw_seq bigint) returns bigint
language sql immutable parallel safe as $$
    select case when copy_seq is null then raw_seq else nullif(copy_seq, 0) end
$$;

-- ci_receipt_uncovered names its columns and adds copy_seq as its last, so the repair can place an
-- uncovered receipt in a loss range by its exact copy sequence (ci_receipt_exact_copy_seq). The rows
-- it holds are as 20261224000932_ci_receipt_copy_stream made them. A row with no copy_seq names its
-- copy's own sequence, as every row of main's release does. A row with no accepted copy (copy_seq 0)
-- is a receipt that the listener stored before it published the copy, and it holds no context: main
-- publishes its one receipt after the broker accepts the copy (internal/webhook/ci_copy.go), so at
-- that position of the receipt stream main's record holds no receipt. Once the copy is accepted, the
-- listener's receipt of it names the copy (copy_seq above 0), and from that commit the row holds its
-- context as main's receipt does, until the copy applies. So every reader of the view (the check
-- selection, needs 11 and 12, the loss claim, the event window and the GitHub proxy's stored facts) reads main's record at every position of the receipt stream. A row with
-- no accepted copy is in no loss range (its exact copy sequence is null), and it serves the loss
-- evidence of its stream (ci_receipt_commits).
-- A star would also take the columns that ci_receipt_debts got since, and then none of those could
-- be dropped while the view stands.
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

-- A loss range clears the lane gaps it holds (ci_lane_gap_to) only where no status receipt with no
-- accepted copy (copy_seq 0) can stand for a copy in it. Such a receipt holds no context (above), and
-- the receipt ledger proves that the intake committed it, yet its copy may be a failing status that
-- the broker accepted and lost before the intake applied it, where the listener ended before it stored
-- the receipt of the accepted copy. Main keeps every gap and marks the status the gap holds
-- (status_before_lane_gap), so such a receipt keeps the range from covering
-- (ci_first_receipt_may_hold): a receipt of the range's copy stream epoch, unanswered, of a delivery
-- that no applied copy covers (ci_first_receipt_unresolved), whose lower bound is at or below the
-- range's last copy (its copy follows it in the stream), and whose latest first receipt was stored no
-- more than 11 minutes before the range's earliest copy (ci_first_receipt_lead_from,
-- cievents.receiptLead: a copy follows its first receipt within the listener's publish timeouts, so the
-- copy of an earlier receipt is older than the range). A row that names no accepted copy takes the
-- publish time of each later first receipt of its delivery (received_at, cievents.learnReceipt), so a
-- redelivery whose copy is lost counts from its own first receipt. Once the receipt names its accepted
-- copy (copy_seq above 0), the loss repair reads it by its copy, and once a redelivery's copy applies,
-- the delivery is covered; either way the range covers again.
--
-- The delivery reconcile's prune deletes such a receipt 72 hours after its latest first receipt. In
-- the same statement it records, from the rows its delete removed, each one's copy stream epoch, lower
-- bound and latest first receipt (ci_first_receipts_pruned), and a range that one of them could stand
-- for, by the same test as a stored receipt's, does not cover, whenever the range was captured: main
-- covers none. A row is a status delivery whose first receipt stood 72 hours with no accepted copy, no
-- answer and no applied copy.
create table ci_first_receipts_pruned (
    stream_epoch bigint not null,
    raw_seq bigint not null,
    received_at timestamptz not null,
    primary key (stream_epoch, raw_seq, received_at)
);

create function ci_first_receipt_lead_from(l ci_loss_recovery) returns timestamptz language sql stable as $$
    select case when l.first_seq <= 1 then least(l.earliest_at, to_timestamp(l.stream_epoch / 1000000.0)) else l.earliest_at end
        - interval '11 minutes'
$$;

create function ci_first_receipt_unresolved(r ci_receipt_debts) returns boolean language sql stable as $$
    select r.kind = 'status' and r.copy_seq = 0 and r.raw_seq > r.answered_through
        and not exists (
            select 1 from applied_deliveries a
            where a.delivery_id = r.delivery_guid and a.effect = 'ci_' || r.kind
                and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
$$;

create function ci_first_receipt_may_hold(r ci_receipt_debts, l ci_loss_recovery) returns boolean language sql stable as $$
    select r.stream_epoch = l.stream_epoch and r.raw_seq <= l.last_seq
        and coalesce(r.received_at >= ci_first_receipt_lead_from(l), true)
        and ci_first_receipt_unresolved(r)
$$;

create function ci_loss_range_covered(l ci_loss_recovery) returns boolean language sql stable as $$
    select coalesce(l.phase in ('ready', 'finished') and l.receipt_covered_epoch <> 0 and l.receipt_ledger_covered_at >= l.observed_at
        and exists (
            select from ci_lane_controls c, public.schema_migrations m
            where c.generation = (select max(generation) from ci_lane_controls) and c.op = 'activate'
                and m.version = 20270102101100 and c.published_at > m.applied_at + interval '5 minutes'
                and case when l.first_seq <= 1 then least(l.earliest_at, to_timestamp(l.stream_epoch / 1000000.0)) else l.earliest_at end
                    > c.recorded_at + interval '5 minutes'
                and not exists (select from ci_event_positions s where s.durable = 'dispatch-ci-receipts' and s.worker = 0
                    and s.copy_first_at >= c.recorded_at - interval '5 minutes'))
        and not exists (
            select from ci_receipt_debts r
            where r.stream_epoch = l.stream_epoch and r.copy_seq = 0 and r.raw_seq <= l.last_seq and ci_first_receipt_may_hold(r, l))
        and not exists (
            select from ci_first_receipts_pruned p
            where p.stream_epoch = l.stream_epoch and p.raw_seq <= l.last_seq
                and p.received_at >= ci_first_receipt_lead_from(l)), false)
$$;

-- The live gap end: the newest end of a recorded gap that is unmeasured or that no covered loss range
-- holds. The record and the window evidence stamp read it in place of max(gap_to).
create function ci_lane_gap_to() returns timestamptz language sql stable as $$
    select max(g.gap_to) from ci_event_gaps g
    where g.unmeasured or not exists (
        select from ci_loss_recovery l
        where l.stream_epoch = g.stream_epoch and l.first_seq <= g.first_seq and l.last_seq >= g.last_seq
            and ci_loss_range_covered(l))
$$;

create or replace function ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language sql stable as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
        coalesce((select max(generation) from ci_lane_controls), 0), ci_lane_gap_to()
    from ci_evidence_repository_id(p_repo) as r(id)
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head
$$;

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts and
-- ci_receipt_uncovered (20261224052013, 20270102101100); none holds a credential, a key or a token. A
-- grant takes no lock that a read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_status_created_at, answered_status_id, copy_seq, copy_wait_through)
        on public.ci_receipt_debts to dispatch_reader;
    grant select (copy_seq) on public.ci_receipt_uncovered to dispatch_reader;
    grant select (raw_seq, received_at, stream_epoch) on public.ci_first_receipts_pruned to dispatch_reader;
end
$$;
