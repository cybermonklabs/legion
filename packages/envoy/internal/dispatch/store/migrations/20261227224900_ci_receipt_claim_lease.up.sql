-- 20261227224900_ci_receipt_claim_lease.up.sql
--
-- A receipt's claim (claimed_through) commits before the CI repair's object request goes out, so a
-- process that stops before it publishes the read's answer leaves the receipt claimed and unread.
-- claimed_at is when the claim's write ran (clock_timestamp()). Once the broker has stored the read's
-- answer, the repair sets it to 'infinity', which no lapse reaches, so the claim stays. Each pass
-- first gives each unanswered claim with no time the pass's time, then, for each claim older than
-- cievents.CIRepairClaimLease, looks for its read's answer on the notification stream: where it is
-- stored the claim stays, and where it is not the claim is released. A receipt that inherits a claim
-- inherits its time. The claims no answer covers when this runs take this migration's time.
--
-- The release before this one neither reads nor writes the column, so it serves beside this one while
-- the release rolls (internal/dispatch/store/README.md, "Rolling releases"); a claim it takes carries
-- no time, and the next pass of this release gives it one, so it lapses like any other. Rolling back
-- past it is an image rollback alone.
alter table ci_receipt_debts add column claimed_at timestamptz;
update ci_receipt_debts set claimed_at = now() where claimed_through > answered_through;
