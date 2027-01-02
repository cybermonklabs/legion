set local lock_timeout = '1s';

alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint,
    add column copy_wait_through bigint not null default 0;

-- applied_receipt_published_at is the newest publish time of a receipt that the receipt intake
-- (dispatch-ci-receipts) has committed: each batch it commits raises it to the batch's newest. Its
-- position watch, which records the broker's acknowledgement floor with the broker's clock
-- (last_applied_published_at), never writes it, so the column moves only with a receipt applied.
alter table ci_event_positions add column applied_receipt_published_at timestamptz;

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
-- is a receipt that the listener stored before it published the copy; it holds its context as main's
-- one receipt, which main stores after the broker accepts the copy, holds it, so at the same position
-- of the receipt stream the two hold the same contexts. Once the copy is accepted, the listener's
-- receipt of it names the copy, and the row holds its context as main's receipt does.
-- Where the broker never accepts the copy, main stores no receipt and holds nothing. This is a named
-- limit of the release: the row leaves the view at the first of these.
-- - The receipt intake (dispatch-ci-receipts) has applied a receipt published more than 1 minute after
--   this one: its position's applied_receipt_published_at is past received_at (this receipt's publish
--   time) by more than that. The listener publishes the receipt of an accepted copy within 10 seconds
--   of the first receipt (internal/webhook/github.go: the store deadline is githubHandleDeadline, 15
--   seconds, less githubRecordReserve, 5 seconds), so a receipt published later stands after it in the
--   stream; the rest of the minute covers the network and the clocks of two stream leaders. While the
--   stream carries receipts (other deliveries, and the redelivery sweep's retry of this one every 2
--   minutes), a hold lasts about a minute and the intake's lag. The commit that ends it marks the
--   check states of the row's head owed (delivery.recordAppliedReceipts).
-- - 72 hours (contracts.GitHubCIReceiptTTL) after received_at, for a stream that carries no later
--   receipt. GitHub redelivers a delivery only within 72 hours of the first (redeliver's retention). A
--   receipt that a redelivery stores after prune removed this row (PruneAppliedDeliveries, 72 hours)
--   holds from its own publish, so no delivery holds its context past 144 hours after the first.
-- - Its copy stream is older than the one the copy intake reads (the dispatch-ci-copies position names
--   a later epoch; an epoch is its stream's creation time): no stream can accept that copy now. A row
--   of a later stream than the intake still reads stays: the receipt intake can pass a replacement
--   before the copy intake does.
-- While such a row holds, it is in no loss range (its exact copy sequence is null), so the loss
-- recovery reads nothing for it, and need 12 leaves its context out as it leaves out main's receipt
-- (20261230123000). A held row of another kind than status leaves its head's checks not whole, so the
-- merge bot lists the head's workflow runs and the GitHub proxy reads its check runs and workflow runs
-- from GitHub with the App's installation token, as main does for every head whose record is not
-- whole; ci-repair.md gives those counts. A receipt of the accepted copy that the intake applies after
-- a later receipt (one handed back and delivered again, or left to be applied alone after its batch)
-- lets the context serve until it is applied.
-- A star would also take the columns that ci_receipt_debts got since, and then none of those could
-- be dropped while the view stands.
create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq,
    d.recovery_checked, d.raw_stream, d.copy_seq
from ci_receipt_debts d
where d.raw_seq > d.answered_through
    and (coalesce(d.copy_seq, 1) <> 0 or (d.received_at > now() - interval '72 hours'
        and d.stream_epoch >= coalesce(
            (select p.stream_epoch from ci_event_positions p where p.durable = 'dispatch-ci-copies' and p.worker = 0),
            d.stream_epoch)
        and not exists (
            select 1 from ci_event_positions r
            where r.durable = 'dispatch-ci-receipts' and r.worker = 0
                and r.applied_receipt_published_at > d.received_at + interval '1 minute')))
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
    grant select (answered_status_created_at, answered_status_id, copy_seq, copy_wait_through)
        on public.ci_receipt_debts to dispatch_reader;
    grant select (copy_seq) on public.ci_receipt_uncovered to dispatch_reader;
    grant select (applied_receipt_published_at) on public.ci_event_positions to dispatch_reader;
end
$$;
