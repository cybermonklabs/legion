-- 20261203094524_issues_last_event_id.up.sql — the id of each issue's newest event, on the
-- issue's row.
--
-- INFRA-7548: the /api/v2 issue list's changed_after cursor reads issues ordered by their newest
-- event id without scanning the event log. last_event_id holds max(events.id) for every issue that
-- has an event, and null for an issue that has none.
--
-- The column is nullable with no default and no check, so the ALTER writes only the catalog: it
-- reads no row and rewrites none, and holds issues' ACCESS EXCLUSIVE lock for the catalog write
-- alone; the runner's lock_timeout (pgmigrate.LockTimeout, 5 s) bounds the wait.
-- 20261203094525_events_issue_last_event_id installs the statement triggers on events that keep
-- the column for every writer, events.Broker.QueueAppendWithLogins writes it in the same update
-- that advances last_seq, and store.FillIssueLastEventIDs fills existing rows in committed batches
-- at boot before the server listens.
--
-- An earlier release serving beside this build names its own columns of issues in its writes, so
-- it serves on this schema without knowing last_event_id, and 20261203094525's trigger keeps
-- last_event_id in step with the events it appends.
alter table issues
  add column last_event_id bigint;
