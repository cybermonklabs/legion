-- 20261227224900_ci_receipt_claim_lease.up.sql
--
-- A receipt's claim (claimed_through) commits before the CI repair's object request goes out, so a
-- process that stops before it publishes the read's answer leaves the receipt claimed and unread.
-- claimed_at is when the claim's write ran (clock_timestamp()), and lease_through is the boundary of
-- the claim that time belongs to: a row whose lease_through is not its claimed_through holds no
-- lease of its claim. Once the broker has stored the read's answer, the repair sets claimed_at to
-- 'infinity', which no lapse reaches, so the claim stays. Each pass first gives each unanswered
-- claim with no lease of its own the pass's time, then, for each claim older than
-- cievents.CIRepairClaimLease, looks for its read's answer on the notification stream: where it is
-- stored the claim stays, and where it is not the claim is released. A receipt that inherits a claim
-- inherits all three from one receipt of the object, the one with the greatest claimed_through. The
-- claims no answer covers when this runs take this migration's time.
--
-- The release before this one neither reads nor writes the two columns, so it serves beside this one
-- while the release rolls (internal/dispatch/store/README.md, "Rolling releases"); a claim it takes
-- or a receipt it adds carries claimed_through alone, so its claim holds no lease of its own, and the
-- next pass of this release gives it one, so it lapses like any other, whatever time the row held
-- before. Rolling back past it is an image rollback alone.
alter table ci_receipt_debts add column claimed_at timestamptz;
alter table ci_receipt_debts add column lease_through bigint;
update ci_receipt_debts set claimed_at = now(), lease_through = claimed_through where claimed_through > answered_through;

-- dispatch_reader reads both columns: neither holds a credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (claimed_at, lease_through) on public.ci_receipt_debts to dispatch_reader;
  end if;
end
$$;
