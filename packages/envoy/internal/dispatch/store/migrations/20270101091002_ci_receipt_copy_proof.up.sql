set local lock_timeout = '1s';

-- first_receipt_at, first_receipt_epoch and first_receipt_seq are the publish time and the place in
-- the receipt stream (its epoch, then its sequence) of the newest first receipt a row took: a receipt
-- that the listener stored before it published the copy, with no copy accepted (copy_seq 0). A
-- withdrawal ends the hold of the first receipts published before it, and a first receipt of a later
-- attempt holds again, from its own publish (ci_receipt_uncovered). first_receipt_stored_at is when the
-- receipt intake stored that first receipt (its transaction's time): the readers that choose between
-- the record and GitHub hold at such a row for its first minute in the record only
-- (cievents.ReadPastStuckFirstReceipts, cievents.WorkflowRunsAt).
alter table ci_receipt_debts
    add column copy_seq bigint,
    add column answered_status_created_at timestamptz,
    add column answered_status_id bigint,
    add column copy_wait_through bigint not null default 0,
    add column first_receipt_at timestamptz,
    add column first_receipt_epoch bigint,
    add column first_receipt_seq bigint,
    add column first_receipt_stored_at timestamptz;

-- applied_receipt_published_at is the newest publish time of a receipt that the receipt intake
-- (dispatch-ci-receipts) has applied: each batch it commits raises it to the newest of the receipts
-- that the batch applied, and a receipt it refused or parked moves nothing. Its position watch, which
-- records the broker's acknowledgement floor with the broker's clock (last_applied_published_at),
-- never writes it, so the column moves only with a receipt applied.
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

-- ci_receipt_withdrawals holds each withdrawal of a first receipt: where the listener stored a
-- receipt before its copy and then stored no receipt of an accepted copy (the copy publish failed,
-- the copy stream's epoch changed or could not be read after the acknowledgement, or that receipt was
-- not stored), it stores a receipt marked withdrawn that names the first receipt's lower bound
-- (raw_seq) and stream epoch. Main stores no receipt in each of those cases. A row keeps the
-- withdrawal's own place in the receipt stream (receipt_epoch, receipt_seq), which the listener
-- publishes after the first receipt of its attempt and before any later attempt of the delivery
-- begins (internal/webhook: the repeat guard holds one attempt of a delivery at a time). The table
-- takes rows alone: a withdrawal changes no ci_receipt_debts row, since the intake can apply it before
-- the receipt it withdraws (one handed back and delivered again), and one debt row stands for every
-- receipt of its delivery in its stream. Its rows go with the receipt rows, 72 hours after the
-- withdrawal's publish (PruneAppliedDeliveries).
create table ci_receipt_withdrawals (
    repo text not null,
    head_sha text not null,
    kind text not null,
    object_id bigint not null,
    context text not null,
    attempt integer not null,
    stream_epoch bigint not null,
    delivery_guid text not null,
    raw_seq bigint not null,
    received_at timestamptz not null,
    receipt_epoch bigint not null,
    receipt_seq bigint not null,
    primary key (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid, receipt_epoch, receipt_seq)
);

create index ci_receipt_withdrawals_received_at on ci_receipt_withdrawals (received_at);

-- ci_receipt_uncovered names its columns and adds copy_seq as its last, so the repair can place an
-- uncovered receipt in a loss range by its exact copy sequence (ci_receipt_exact_copy_seq). The rows
-- it holds are as 20261224000932_ci_receipt_copy_stream made them. A row with no copy_seq names its
-- copy's own sequence, as every row of main's release does. A row with no accepted copy (copy_seq 0)
-- is a receipt that the listener stored before it published the copy; it holds its context as main's
-- one receipt, which main stores after the broker accepts the copy, holds it, so at the same position
-- of the receipt stream the two hold the same contexts. Once the copy is accepted, the listener's
-- receipt of it names the copy, and the row holds its context as main's receipt does.
-- Where the broker never accepts the copy, main stores no receipt and holds nothing, and the listener
-- withdraws the first receipt: a row holds nothing once a withdrawal of its delivery in its stream
-- stands after the newest first receipt the row took in the receipt stream (first_receipt_epoch,
-- first_receipt_seq) and names a lower bound at or above the row's, the lowest of the first receipts
-- it took (a withdrawal names its own attempt's bound, and a stream's last sequence only grows). A
-- first receipt of a later attempt stands after that withdrawal, and holds its context as main's
-- receipt of that attempt would, until its own withdrawal or its receipt of an accepted copy. A row
-- that no withdrawal ends (the listener ended between its two receipts, or the withdrawal was not
-- stored) is a named limit of the release: it leaves the view at the first of these.
-- - The receipt intake (dispatch-ci-receipts) has applied a receipt published more than 1 minute after
--   the row's newest first receipt: its position's applied_receipt_published_at is past
--   first_receipt_at by more than that. The listener publishes the receipt of an accepted copy within
--   10 seconds of the first receipt (internal/webhook/github.go: the store deadline is
--   githubHandleDeadline, 15 seconds, less githubRecordReserve, 5 seconds), so a receipt published
--   later stands after it in the stream; the rest of the minute covers the network and the clocks of
--   two stream leaders. While the stream carries receipts (other deliveries, and the redelivery sweep's
--   retry of this one every 2 minutes, whose first receipt holds for its own minute), a hold lasts
--   about a minute and the intake's lag. The commit that ends it marks the check states of the row's
--   head owed (delivery.recordAppliedReceipts).
-- - The prune deletes the row, 72 hours (contracts.GitHubCIReceiptTTL) after received_at, at the
--   delivery reconcile's next pass (PruneAppliedDeliveries, every 5 minutes), for a stream that carries
--   no later receipt; the commit that deletes it marks the check states of its head owed. GitHub
--   redelivers a delivery only within 72 hours of the first (redeliver's retention). A receipt that a
--   redelivery stores after prune removed this row holds from its own publish, so no delivery holds its
--   context past 144 hours and a reconcile pass after the first.
-- - Its copy stream is older than the one the copy intake reads (the dispatch-ci-copies position names
--   a later epoch; an epoch is its stream's creation time): no stream can accept that copy now. A row
--   of a later stream than the intake still reads stays: the receipt intake can pass a replacement
--   before the copy intake does.
-- While such a row holds, it is in no loss range (its exact copy sequence is null), so the loss
-- recovery reads nothing for it, and need 12 leaves its context out as it leaves out main's receipt
-- (20261230123000). A held row of another kind than status leaves its head's checks not whole, so
-- every reader holds its context as it holds main's receipt at the same position of the receipt
-- stream: the check selection reads it as unread, and the readers that choose between the record and
-- GitHub read GitHub, the merge bot's stored runs (cievents.WorkflowRunsAt) and the GitHub proxy's
-- stored facts (githubfacts.Store.Head). Where first receipts alone hold a head, those readers keep the
-- answer of one GitHub read until a receipt or a copy changes the head (its evidence generation,
-- ci_head_evidence), so a first receipt that stays costs each of them one read. A receipt of the
-- accepted copy that the intake applies after a later receipt (one handed back and delivered again, or
-- left to be applied alone after its batch) lets the context serve until it is applied.
-- A star would also take the columns that ci_receipt_debts got since, and then none of those could
-- be dropped while the view stands.
create or replace view ci_receipt_uncovered with (security_invoker = on) as
select d.repo, d.repository_id, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid,
    d.stream_epoch, d.raw_seq, d.received_at, d.claimed_through, d.answered_through, d.receipt_seq,
    d.recovery_checked, d.raw_stream, d.copy_seq
from ci_receipt_debts d
where d.raw_seq > d.answered_through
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
            and (l.stream_epoch, l.stream_seq) >= (d.stream_epoch, d.raw_seq));

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts and
-- ci_receipt_uncovered (20261224052013, 20270101091000), and every column of ci_receipt_withdrawals,
-- which names what a receipt row names; none holds a credential, a key or a token. A grant takes no
-- lock that a read or a write of the table waits on.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (answered_status_created_at, answered_status_id, copy_seq, copy_wait_through,
        first_receipt_at, first_receipt_epoch, first_receipt_seq, first_receipt_stored_at) on public.ci_receipt_debts
        to dispatch_reader;
    grant select (copy_seq) on public.ci_receipt_uncovered to dispatch_reader;
    grant select (applied_receipt_published_at) on public.ci_event_positions to dispatch_reader;
    grant select (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid, raw_seq,
        received_at, receipt_epoch, receipt_seq) on public.ci_receipt_withdrawals to dispatch_reader;
end
$$;
