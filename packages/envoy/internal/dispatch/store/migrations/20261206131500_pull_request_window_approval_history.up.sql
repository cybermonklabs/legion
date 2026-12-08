-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:34e15b6955eacbc66ea79e0f214511ef099939d7edc9a7bd62407de5702cee7c
-- 20261206131500_pull_request_window_approval_history.up.sql — the merge window's approval history.
--
-- Preserve historical writer approvals separately from each reviewer's latest opinion.
-- approval_history is a complete read of the independent-read evidence and first approval.
-- approval_history_at equals updated_at only while that read remains current. An older
-- Dispatch can serve on this additive schema, but its facts writes cannot certify history.
-- New Dispatch treats an absent or overtaken history as unread until its reconcile reads it.
-- Both nullable columns have no default or constraint, so this ALTER changes only the catalog.
-- The runner's lock_timeout bounds acquisition of the table lock through commit.
--
-- Migration `20261206131500_pull_request_window_approval_history` adds nullable `approval_history`
-- and `approval_history_at` columns.
-- The JSON stores the first-approved boundary and complete historical review evidence separately
-- from each reviewer's latest opinion.
-- The history is current only while `approval_history_at` equals the facts row's `updated_at`.
-- Absent or overtaken history is unread until the reconcile completes another read.
-- Older builds can serve on this additive schema, but their facts writes cannot certify historical
-- evidence.
-- The columns have no defaults or constraints, so the migration changes only the catalog and
-- rewrites no rows.
-- The runner bounds acquisition of the table lock, which lasts through commit.
-- Its census answers `0`.

alter table pull_request_window_facts
    add column approval_history jsonb,
    add column approval_history_at timestamptz;
