-- RED CONTROL (not for delivery): the column alone, without the trigger, the seed or the view.
-- A CI receipt's answer settles its delivery, not one row of it. A delivery taken again after its
-- copy stream was replaced holds a receipt row in each copy stream incarnation (stream_epoch). An
-- answer that settles its row in one incarnation marks the delivery's rows of the same object in the
-- others (delivery_settled_at), so a row in a replaced incarnation no longer holds its context unread
-- and asks GitHub for the same object again (cievents.finishReceipt). The mark is a column of its
-- own because a new receipt row of the object copies answered_through from the rows of its
-- incarnation, whatever their delivery. An answer marks a row only where it proves the row's status
-- version, and a receipt that later names the row's status version clears the mark
-- (cievents.applyReceipt). The trigger ci_receipt_debts_settle marks the same rows when any build
-- deletes an answered row, the release before this one included while it still prunes during the
-- roll. It runs after the delete, because a statement that deletes several rows of one delivery
-- cannot also update them before it deletes them. The seed marks the rows whose delivery was
-- answered in another incarnation before this migration.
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

-- The read role dispatch_reader reads these columns, as it reads the rest of ci_receipt_debts,
-- ci_event_positions and ci_receipt_commits (20261224052013, 20261228151437); none holds a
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
