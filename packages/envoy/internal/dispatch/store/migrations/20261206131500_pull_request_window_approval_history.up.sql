-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:34e15b6955eacbc66ea79e0f214511ef099939d7edc9a7bd62407de5702cee7c
-- 20261206131500_pull_request_window_approval_history.up.sql — the merge window's approval history.
--
-- Preserve historical writer approvals separately from each reviewer's latest opinion.
-- approval_history is the JSON of the first-approved boundary and complete historical review evidence.
-- approval_history_at equals updated_at only while that read remains current. An older
-- Dispatch can serve on this additive schema, but its facts writes cannot certify history.
-- New Dispatch treats an absent or overtaken history as unread until its reconcile reads it.
-- Both nullable columns have no default or constraint, so this ALTER changes only the catalog.
-- The runner's lock_timeout bounds table-lock waits.
-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:1c18b4a50abdde3e5acb34bd3e7ef019e4cc62ef4f901a37b5fc803838efc5bf

alter table pull_request_window_facts
    add column approval_history jsonb,
    add column approval_history_at timestamptz;
