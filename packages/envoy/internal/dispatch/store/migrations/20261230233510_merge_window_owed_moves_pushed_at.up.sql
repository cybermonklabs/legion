-- 20261230233510_merge_window_owed_moves_pushed_at.up.sql
--
-- The push times of the push events that owe a branch move, parked because the window could not
-- record them, and the owed_at of the park that wrote them. uncertain_pushed_at is the newest push
-- time of a parked push that names no force flag, and rewrite_pushed_at that of a parked forced
-- push; each is null where no such push is parked, and -infinity where one names no usable time.
-- The repair pass marks the move of a push with no force flag first, then the forced push, each at
-- its own push time, as the pushes applied at once would have: a file list read after a later push
-- of the branch is not dropped again, a list read between a forced push and a later push with no
-- force flag waits for the catch-up allowance, and a parked push with no time is still marked. The
-- times count only while pushed_owed_at equals owed_at: a park of an older release moves owed_at
-- past it, and the repair then marks the move as new, as it did before these columns.
--
-- Additive: a nullable column with no default is a catalog change that rewrites no row. The release
-- before names its columns of merge_window_base_moves_owed and never reads these, so rollback is
-- the image alone. The catalog change holds merge_window_base_moves_owed ACCESS EXCLUSIVE for its
-- catalog write, and its wait for that lock stops at 3 s, so the table's reads and writes queue
-- behind it no longer than that.

set local lock_timeout = '3s';
alter table merge_window_base_moves_owed add column uncertain_pushed_at timestamptz, add column rewrite_pushed_at timestamptz,
  add column pushed_owed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (uncertain_pushed_at, rewrite_pushed_at, pushed_owed_at) on merge_window_base_moves_owed to dispatch_reader;
  end if;
end
$$;
