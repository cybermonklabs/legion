-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:34e15b6955eacbc66ea79e0f214511ef099939d7edc9a7bd62407de5702cee7c
-- 20261206131500_pull_request_window_approval_history.up.sql — the merge window's approval history.
--
-- Adds approval_history, the JSON of a pull request's first approval and historical review
-- evidence, and approval_history_at, the time that history was written, to pull_request_window_facts.
-- A later release stopped reading and writing the columns and asking GitHub for approval history
-- (internal/dispatch/delivery). The columns stayed for a rolling release: the release before it
-- still wrote them while both served.
-- Both nullable columns have no default or constraint, so this ALTER changes only the catalog.
-- The runner's lock_timeout bounds table-lock waits.
-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:1c18b4a50abdde3e5acb34bd3e7ef019e4cc62ef4f901a37b5fc803838efc5bf
-- replaces: 20261206131500_pull_request_window_approval_history.up.sql sha256:b8aa8b8d3761f71470ec5865bbf9ec794f2beceb158f0002faf719d8a297871a

alter table pull_request_window_facts
    add column approval_history jsonb,
    add column approval_history_at timestamptz;
