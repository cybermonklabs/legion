-- Count the mergeability attempts in a row that stamped no answer at one head: GitHub omitted or
-- failed the pull request's alias. The refresh asks again only 30 s after such an attempt, doubling
-- with each one in a row, up to 10 min. counted_at holds the attempted_at the count was written
-- with.
--
-- The release before does not know the columns. Its attempts move attempted_at and head_sha and
-- leave both columns as they were, so this release reads a count whose counted_at no longer
-- matches as no attempt in a row, and asks again 30 s after such an attempt. The release before
-- reads every stale head on each refresh, as before.
--
-- Locks: ACCESS EXCLUSIVE on merge_window_mergeable_attempts, for a write of the catalog alone: a
-- column with a constant default, or with none, rewrites and reads no row. Each mergeability
-- refresh writes the table, so the lock_timeout is short, and the runner tries again after a lock
-- timeout.
-- Rollback: an image rollback alone.
set local lock_timeout = '3s';
-- squawk-ignore prefer-bigint-over-int
alter table merge_window_mergeable_attempts add column failures integer not null default 0,
	add column counted_at timestamptz;
grant select (failures, counted_at) on merge_window_mergeable_attempts to dispatch_reader;
