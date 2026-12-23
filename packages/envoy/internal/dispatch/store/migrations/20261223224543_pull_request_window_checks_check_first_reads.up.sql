-- 20261223043321_pull_request_window_checks_check_first_reads.up.sql
--
-- INFRA-7964's R12, "The limit": each pull request head's first required-check start
-- (required_check_started_at), and the earliest read, at the head, of each of the head's check
-- facts that can start it (check_first_reads; mergewindow.CheckReads): each check run of a name by
-- an App, each commit status of a context, and each queued or in-progress check run by an App,
-- which shows that a required check's CI runs. A checks settlement the intake records and a read of
-- the listener's CI record the reconcile makes write both (delivery's recordWindowObservation), at
-- the time of the process that read: each fact keeps its earliest read, also where a read commits
-- after a later one. Once the repository's rules are known, the start is the earliest read that
-- counts by the rules in force at the read that stores it, the head's earlier reads included where
-- none is stored yet; it moves only to an earlier read, never by a change of the rules. A new head
-- has a row of its own, so it starts a new limit. The merge window's running holder holds lower
-- pull requests until the first pass after the repository's running-holder limit from the start.
--
-- No default, backfill or constraint: the ALTER rewrites and refuses no rows. A head whose row
-- predates the columns has no start and no reads until the next read of its checks writes them, at
-- that read's time. The release before this one neither reads nor writes the columns, and a
-- rollback leaves them in place.
alter table pull_request_window_checks
	add column required_check_started_at timestamptz,
	add column check_first_reads jsonb;
