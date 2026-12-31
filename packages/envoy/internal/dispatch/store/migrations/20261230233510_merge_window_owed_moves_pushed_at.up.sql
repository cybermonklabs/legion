-- 20261230233510_merge_window_owed_moves_pushed_at.up.sql
--
-- The push time of the push event that owes a branch move, parked because the window could not
-- record it, the push time of the newest forced push among the parked ones, and the owed_at of the
-- park that wrote them. The repair pass marks the forced push at its own push time, and a later
-- push that names no force flag at that push's time, as the pushes applied at once would have, so a
-- file list read after a later push of the branch is not dropped again, and a list read between a
-- forced push and a later push with no force flag waits for the catch-up allowance. A push time
-- counts only while pushed_owed_at equals owed_at: a park that names no push time, or an older
-- release's park that moves owed_at past it, leaves the move with no push time, which the repair
-- marks as new, as it did before these columns.
--
-- Additive: a nullable column with no default is a catalog change that rewrites no row. The release
-- before names its columns of merge_window_base_moves_owed and never reads these, so rollback is
-- the image alone. The catalog change holds merge_window_base_moves_owed ACCESS EXCLUSIVE for its
-- catalog write, and its wait for that lock stops at 3 s, so the table's reads and writes queue
-- behind it no longer than that.

set local lock_timeout = '3s';
alter table merge_window_base_moves_owed add column pushed_at timestamptz, add column rewrite_pushed_at timestamptz,
  add column pushed_owed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (pushed_at, rewrite_pushed_at, pushed_owed_at) on merge_window_base_moves_owed to dispatch_reader;
  end if;
end
$$;
