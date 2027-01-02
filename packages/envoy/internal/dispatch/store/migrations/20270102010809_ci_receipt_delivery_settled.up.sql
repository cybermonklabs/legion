-- A CI receipt's answer settles its delivery, not one row of it. A delivery taken again after its
-- copy stream was replaced holds a receipt row in each copy stream incarnation (stream_epoch). An
-- answer that settles its row in one incarnation marks the delivery's rows of the same object in the
-- others (delivery_settled_at), so a row in a replaced incarnation no longer holds its context unread
-- and asks GitHub for the same object again (cievents.finishReceipt). The mark is a column of its
-- own because a new receipt row of the object takes answered_through from the rows of its
-- incarnation, whatever their delivery. An answer marks a row only where it proves the status
-- version that the row names, by the rule that settles the answer's own row (statusAnswerNotOlder),
-- and a second receipt that names a status version the marked row named none of takes the mark back
-- unless a row of the delivery in another incarnation proves that version (cievents.learnReceipt).
-- The trigger ci_receipt_debts_settle marks the same rows when any build deletes an answered row, the
-- release before this one included while it still prunes during the roll: a row whose receipt names
-- no status version, or the deleted row's version, or a version no newer than the one the deleted
-- row's answer proved (answered_status_*, 20270101091002). It runs after the delete, because a
-- statement that deletes several rows of one delivery cannot also update them before it deletes
-- them. A row whose delivery was answered so in another incarnation before this migration needs no
-- mark: ci_receipt_uncovered leaves it out by that answered row (20270102010810), and the trigger
-- marks it when the answered row is deleted.
-- The receipt ledger records where the intake last checked it (ledger_checked_*), and a commit
-- marker that the intake verified against the receipt it committed (verified). Old writers can still
-- advance the receipt position and insert commit markers. They leave the ledger's checked position
-- unset or behind, and their markers default to unverified.
-- Each relation this file changes is locked here and the runner tries again after a refusal, since
-- the CI intake writes all three and a wait for one while holding another holds up the intake.
set local lock_timeout = '1s';
lock table ci_receipt_debts, ci_event_positions, ci_receipt_commits in access exclusive mode nowait;

alter table ci_receipt_debts add column delivery_settled_at timestamptz;
alter table ci_event_positions
    add column ledger_checked_epoch bigint,
    add column ledger_checked_consumer_created bigint,
    add column ledger_checked_seq bigint;
alter table ci_receipt_commits add column verified boolean not null default false;

create function ci_receipt_debts_settle() returns trigger language plpgsql as $$
begin
    update ci_receipt_debts d set delivery_settled_at = clock_timestamp()
    where (d.delivery_guid, d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt) =
            (old.delivery_guid, old.repo, old.head_sha, old.kind, old.object_id, old.context, old.attempt)
        and d.stream_epoch <> old.stream_epoch and d.raw_seq > d.answered_through and d.delivery_settled_at is null
        and (d.status_created_at is null
            or (old.status_created_at, coalesce(old.status_id, 0)) is not distinct from (d.status_created_at, coalesce(d.status_id, 0))
            or (old.answered_status_created_at is not null and (d.status_created_at < old.answered_status_created_at
                or (d.status_created_at = old.answered_status_created_at
                    and (d.status_id is null or old.answered_status_id is null or d.status_id <= old.answered_status_id)))));
    return old;
end $$;
revoke execute on function ci_receipt_debts_settle() from public;

create trigger ci_receipt_debts_settle before delete on ci_receipt_debts
    for each row when (old.raw_seq <= old.answered_through)
    execute function ci_receipt_debts_settle();

-- A build before this one learns a status version from a second receipt (learnReceipt) without
-- taking back the mark. The trigger ci_receipt_debts_unsettle takes it back for every writer, as this
-- release's learnReceipt does: where a marked row that named no status version learns one that no row
-- of its delivery and object in another incarnation settles, by its answer or its own mark.
create function ci_receipt_debts_unsettle() returns trigger language plpgsql as $$
begin
    update ci_receipt_debts d set delivery_settled_at = null
    where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid) =
            (new.repo, new.head_sha, new.kind, new.object_id, new.context, new.attempt, new.stream_epoch, new.delivery_guid)
        and d.delivery_settled_at is not null and d.status_created_at is not null
        and not exists (
            select from ci_receipt_debts o
            where (o.repo, o.head_sha, o.kind, o.object_id, o.context, o.attempt, o.delivery_guid) =
                    (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid)
                and o.stream_epoch <> d.stream_epoch
                and ((o.raw_seq <= o.answered_through
                        and ((o.status_created_at, coalesce(o.status_id, 0)) is not distinct from (d.status_created_at, coalesce(d.status_id, 0))
                            or (o.answered_status_created_at is not null and (d.status_created_at < o.answered_status_created_at
                                or (d.status_created_at = o.answered_status_created_at
                                    and (d.status_id is null or o.answered_status_id is null or d.status_id <= o.answered_status_id))))))
                    or (o.delivery_settled_at is not null
                        and (o.status_created_at, coalesce(o.status_id, 0)) is not distinct from (d.status_created_at, coalesce(d.status_id, 0)))));
    return null;
end $$;
revoke execute on function ci_receipt_debts_unsettle() from public;

create trigger ci_receipt_debts_unsettle after update of status_created_at on ci_receipt_debts
    for each row when (false and old.status_created_at is null and new.status_created_at is not null and new.delivery_settled_at is not null)
    execute function ci_receipt_debts_unsettle();

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts,
-- ci_event_positions and ci_receipt_commits (20261224052013, 20270101091000); none holds a
-- credential, a key or a token.
do $$
begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        return;
    end if;
    grant select (delivery_settled_at) on public.ci_receipt_debts to dispatch_reader;
    grant select (ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
        on public.ci_event_positions to dispatch_reader;
    grant select (verified) on public.ci_receipt_commits to dispatch_reader;
end
$$;
