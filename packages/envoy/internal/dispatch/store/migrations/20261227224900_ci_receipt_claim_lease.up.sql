-- 20261227224900_ci_receipt_claim_lease.up.sql
--
-- A receipt's claim (claimed_through) commits before the CI repair's object request goes out, so a
-- process that stops before it publishes the read's answer leaves the receipt claimed and unread.
-- claimed_at is when the claim was taken: the repair clears it once the read ends, and each pass
-- releases a claim that still carries it after cievents.CIRepairClaimLease. A receipt that inherits
-- a claim inherits its time. The claims no answer covers when this runs take this migration's time,
-- so each is read once more after the lease unless its read's answer arrives first.
--
-- The release before this one neither reads nor writes the column, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"); a claim it takes carries
-- no time and holds its object as before. Rolling back past it is an image rollback alone.
alter table ci_receipt_debts add column claimed_at timestamptz;
update ci_receipt_debts set claimed_at = now() where claimed_through > answered_through;
