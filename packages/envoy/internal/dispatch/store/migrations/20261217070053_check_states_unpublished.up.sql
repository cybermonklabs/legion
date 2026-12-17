-- 20261217070053_check_states_unpublished.up.sql
--
-- The rows of check_states and check_state_sets that no check.state_changed event carried
-- (event_seq 0), each by its issue, so the check states settler finds the issues that hold one on
-- each pass (api's owedIssues) and reads whether one issue holds one (holdsUnpublishedStates) from
-- an index of those rows alone. A release that withholds the event writes every row so; this
-- release appends the event for each such row and stores the seq of the event that carried it. So
-- the indexes hold the rows such a release left before this one first ran, until its settler has
-- published them, and the rows it writes beside this one during a rolling deploy or after a
-- rollback; and none otherwise.
--
-- Each build takes its table's SHARE lock for one read of the table, which holds that table's
-- writes, the settler's alone, for that read: each table holds a row for each check, or each
-- head, of an open pull request's issue. It reads, rewrites and refuses no row, and the release
-- before this one neither reads nor depends on the indexes, so it rolls beside this one, and a
-- rollback past it is an image rollback alone (cmd/dispatch/README.md, "Database migrations").
-- squawk-ignore require-concurrent-index-creation
create index check_states_unpublished on check_states (issue_key) where event_seq = 0;
-- squawk-ignore require-concurrent-index-creation
create index check_state_sets_unpublished on check_state_sets (issue_key) where event_seq = 0;
