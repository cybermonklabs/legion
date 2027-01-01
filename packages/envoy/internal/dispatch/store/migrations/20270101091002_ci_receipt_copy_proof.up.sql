set local lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint,
    add column copy_wait_through bigint not null default 0,
    add column answered_without_copy boolean not null default false;

-- copy_wait_through is kept for the release before; the pass reads a row as soon as its range is
-- ready. answered_without_copy says that a need-12 read answered the row's status version while the
-- stream had accepted no copy of it (copy_seq 0); it counts only while copy_seq is 0, so a copy
-- accepted later leaves the row owed as a copy-first listener's receipt of that copy is. Constant
-- defaults add the columns without a rewrite.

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
-- it holds are as 20261224000932_ci_receipt_copy_stream made them, less a row with no accepted copy
-- (copy_seq 0), whose raw_seq is a lower bound of its copy's sequence, where main holds no receipt. A
-- row with no copy_seq names its copy's own sequence, as every row of main's release does, and stays.
-- The row with no accepted copy drops out where:
-- - no covered loss range of its stream (ci_loss_range_covered) has a lost sequence at or past that
--   bound that no receipt names as its copy's (ci_receipt_exact_copy_seq). Main writes its one
--   receipt after the broker accepts the copy, so until a receipt names the accepted copy such a row
--   holds no context, as main's missing receipt holds none. A covered range is the one place main
--   withholds what this release serves: the record skips the gap it holds (ci_lane_gap_to). There a
--   lost copy that no receipt names can be this row's, whose receipt naming it the receipt intake
--   has not applied yet, and this row is then the only receipt of it that the range's receipt
--   coverage proves, so it holds its context. A lost sequence that another receipt names is not its
--   copy's, and a range that is not covered leaves its gap to main's status_before_lane_gap;
-- - a need-12 read answered it (answered_without_copy);
-- - its copy stream is older than the one the copy intake reads (the dispatch-ci-copies position
--   names a later epoch; an epoch is its stream's creation time): no stream can accept that copy
--   now. A row of a later stream than the intake still reads stays: the receipt intake can pass a
--   replacement before the copy intake does.
-- A star would also take the columns that ci_receipt_debts got since, and then none of those could
-- be dropped while the view stands.
create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq,
    d.recovery_checked, d.raw_stream, d.copy_seq
from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and (coalesce(d.copy_seq, 1) <> 0 or not (d.answered_without_copy
        or not exists (
            select 1 from ci_loss_recovery l
            where l.stream_epoch = d.stream_epoch and l.last_seq >= d.raw_seq and ci_loss_range_covered(l)
                and (select count(distinct ci_receipt_exact_copy_seq(e.copy_seq, e.raw_seq)) from ci_receipt_debts e
                    where e.stream_epoch = l.stream_epoch and e.raw_stream = d.raw_stream
                        and ci_receipt_exact_copy_seq(e.copy_seq, e.raw_seq) between greatest(l.first_seq, d.raw_seq) and l.last_seq)
                    <= l.last_seq - greatest(l.first_seq, d.raw_seq))
        or d.stream_epoch < coalesce(
            (select p.stream_epoch from ci_event_positions p where p.durable = 'dispatch-ci-copies' and p.worker = 0),
            d.stream_epoch)))
    and not exists (
        select 1 from applied_deliveries a
        where a.delivery_id = d.delivery_guid and a.effect = 'ci_' || d.kind
            and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
    and not exists (
        select 1 from ci_lane_covers c join ci_lane_controls l using (generation)
        where d.raw_stream = 'ENVOY_NOTIFICATIONS'
            and c.repo = d.repo and c.head_sha = d.head_sha and l.op = 'activate'
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts and
-- ci_receipt_uncovered (20261224052013, 20270101091000); none holds a credential, a key or a token.
-- A grant takes no lock that a read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_status_created_at, answered_status_id, answered_without_copy, copy_seq, copy_wait_through)
        on public.ci_receipt_debts to dispatch_reader;
    grant select (copy_seq) on public.ci_receipt_uncovered to dispatch_reader;
end
$$;
