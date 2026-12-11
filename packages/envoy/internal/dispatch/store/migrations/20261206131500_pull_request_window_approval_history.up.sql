-- 20261206131500_pull_request_window_approval_history.up.sql — the merge window's approval history.
--
-- Preserve historical writer approvals separately from each reviewer's latest opinion.
-- approval_history is a complete read of the independent-read evidence and first approval.
-- approval_history_at equals updated_at only while that read remains current. An older
-- Dispatch can serve on this additive schema, but its facts writes cannot certify history.
-- New Dispatch treats an absent or overtaken history as unread until its reconcile reads it.
-- Both nullable columns have no default or constraint, so this ALTER changes only the catalog.
-- The runner's lock_timeout bounds acquisition of the table lock through commit.
alter table pull_request_window_facts
    add column approval_history jsonb,
    add column approval_history_at timestamptz;
