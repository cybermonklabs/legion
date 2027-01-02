-- Drops the count of the reads in which GitHub had not yet said whether a pull request merges.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.merge_window_repositories
  -- legion-envoy-v92.0.0 stopped using merge_window_repositories.mergeable_unknown_reads.
  -- squawk-ignore ban-drop-column
  drop column mergeable_unknown_reads,
  -- legion-envoy-v92.0.0 stopped using merge_window_repositories.mergeable_unknown_base.
  -- squawk-ignore ban-drop-column
  drop column mergeable_unknown_base;
