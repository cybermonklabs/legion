-- 20261224103916_route_roster_marks.up.sql
--
-- What the stored listener answer holds of the standing session marks (api/issue_route_status.go).
-- A Dispatch process with ENVOY_SUSPENDED_ROSTER=1 asks the listener for suspended sessions and
-- one without it does not, and during a rollout both can run against this one row: a process that
-- reads the other's answer shows suspended sessions its claim writes do not protect, or reads a
-- suspended holder as gone. Each process reads only an answer asked as it asks.
--
--   marks          '' for a list of registrations alone; 'complete' for a list that also holds
--                  every standing mark the listener read; 'partial' for one that may leave a
--                  standing mark out, so a session it does not name may be suspended.
--   marks_sent_at  the sent_at the column above belongs to; null for a row written without it.
--
-- A read takes marks only while marks_sent_at is the row's own sent_at, because the release before
-- this one updates the row without naming these columns: its upsert moves sent_at and leaves the
-- marks of the answer before it, and such a row is a list of registrations alone.
--
-- Two columns added to a table of at most one row, one with a constant default and one nullable:
-- a catalog change that rewrites no row, under route_roster's ACCESS EXCLUSIVE lock for
-- milliseconds. The release before this one keeps reading and writing the row, naming its own
-- columns alone, so this rolls beside it. Rolling back past it is an image rollback alone.
alter table route_roster
    add column marks text not null default '',
    add column marks_sent_at timestamptz;
