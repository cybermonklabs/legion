-- Drops what the removed object pass kept for each build: when it was owed, when it last ended, and whether it saw
-- another build.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.block_index_event_cursors
  -- legion-envoy-v9990.0.0 does not use block_index_event_cursors.object_nodes_owed_at.
  -- squawk-ignore ban-drop-column
  drop column object_nodes_owed_at,
  -- legion-envoy-v9990.0.0 does not use block_index_event_cursors.object_nodes_finished_at.
  -- squawk-ignore ban-drop-column
  drop column object_nodes_finished_at,
  -- legion-envoy-v9990.0.0 does not use block_index_event_cursors.another_build_seen.
  -- squawk-ignore ban-drop-column
  drop column another_build_seen;
