-- Count the mergeability attempts in a row that stamped no answer at one head: GitHub omitted or
-- failed the pull request's alias. The refresh asks again only 30 s after such an attempt, doubling
-- with each one in a row, up to 10 min.
--
-- The release before does not know the column. Its attempts leave the count as it was, and it reads
-- every stale head on each refresh, as before; a head that this release then tries waits at most
-- the 10 min cap.
--
-- Locks: ACCESS EXCLUSIVE on merge_window_mergeable_attempts, for a write of the catalog alone: a
-- column with a constant default rewrites and reads no row. Each mergeability refresh writes the
-- table, so the lock_timeout is short, and the runner tries again after a lock timeout.
-- Rollback: an image rollback alone.
set local lock_timeout = '3s';
-- squawk-ignore prefer-bigint-over-int
alter table merge_window_mergeable_attempts add column failures integer not null default 0;
grant select (failures) on merge_window_mergeable_attempts to dispatch_reader;
