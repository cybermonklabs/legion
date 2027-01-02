-- Drops the time at which the merge bot recorded the tree of each head of a staging. The indexes
-- merge_bot_stagings_tree_heads_pending and merge_bot_stagings_land_heads_pending go with the column: their conditions
-- name it, so no query can use them.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.merge_bot_stagings
  -- legion-envoy-v40.29.0 stopped using merge_bot_stagings.tree_heads_recorded_at.
  -- squawk-ignore ban-drop-column
  drop column tree_heads_recorded_at;
