-- 20261130120828_issues_due_date.up.sql — an optional calendar day due date on each issue.
--
-- INFRA-5517: an issue holds an optional due date, a calendar day (`YYYY-MM-DD`, stored as
-- Postgres `date`, nullable). Every existing row reads null, and the release before this one names
-- its own columns of issues in its inserts and updates, so it serves on this schema unchanged; a
-- rollback finds the column unread.
--
-- The column is nullable with no default and no check, so the ALTER writes only the catalog: it
-- reads no row and rewrites none, and holds issues' ACCESS EXCLUSIVE lock for the catalog write
-- alone; the runner's lock_timeout (pgmigrate.LockTimeout, 5 s) bounds the wait for the lock. The
-- identifier is the UTC moment this was written, as `migrationid` requires of every migration past
-- the numbered series.
alter table issues
  add column due_date date;
