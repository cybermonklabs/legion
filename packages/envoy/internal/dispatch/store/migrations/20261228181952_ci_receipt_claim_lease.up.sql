-- 20261228181952_ci_receipt_claim_lease.up.sql
--
-- A receipt's claim (claimed_through) commits before the CI repair's object request goes out, so a
-- process that stops before it publishes the read's answer leaves the receipt claimed and unread.
-- claimed_at is when the claim's write ran (clock_timestamp()), and lease_through is the boundary of
-- the claim that time belongs to: a row whose lease_through is not its claimed_through holds no
-- lease of its claim. answer_after is the earliest time the claim's read answer can have been
-- stored, NULL where that is not known: a claim the repair takes writes one reading of the clock to
-- claimed_at and answer_after. Once the broker has stored the read's answer, the repair sets
-- claimed_at to 'infinity', which no lapse reaches, so the claim stays. Each pass first gives each
-- unanswered claim with no lease of its own the pass's time and no answer_after, then, for each
-- claim older than cievents.CIRepairClaimLease, looks for its read's answer on the notification
-- stream: from the earliest answer_after of the claim's unanswered receipts, less the clock skew the
-- search allows, or from the subject's first message where any of them has no answer_after or holds
-- no lease of the claim. Where the answer is stored the claim stays, and where it is not the claim
-- is released. A receipt that inherits a claim inherits all four columns from one receipt of the
-- object, the one with the greatest claimed_through. The claims no answer covers when this runs take
-- this migration's time as the start of their lease and no answer_after, since their reads' answers
-- may have been stored before it.
--
-- The release before this one neither reads nor writes the three columns, so it serves beside this
-- one while the release rolls (internal/dispatch/store/README.md, "Rolling releases"); a claim it
-- takes or a receipt it adds carries claimed_through alone, so its claim holds no lease of its own,
-- and the next pass of this release gives it one, so it lapses like any other, whatever time the row
-- held before. Rolling back past it is an image rollback alone. The read role (dispatch_reader)
-- reads the three columns, none of which holds a credential; dropping them in the down file drops
-- the grant with them.
alter table ci_receipt_debts add column claimed_at timestamptz;
alter table ci_receipt_debts add column lease_through bigint;
alter table ci_receipt_debts add column answer_after timestamptz;
update ci_receipt_debts set claimed_at = now(), lease_through = claimed_through, answer_after = now() where claimed_through > answered_through;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (claimed_at, lease_through, answer_after) on public.ci_receipt_debts to dispatch_reader;
  end if;
end
$$;
