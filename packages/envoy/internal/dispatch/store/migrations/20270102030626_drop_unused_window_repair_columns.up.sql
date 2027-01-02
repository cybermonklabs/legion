-- Drops the time from which the merge window owed a read of whether a pull request merges.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.merge_window_repairs
  -- legion-envoy-v92.0.0 stopped using merge_window_repairs.mergeability_owed_at.
  -- squawk-ignore ban-drop-column
  drop column mergeability_owed_at;
