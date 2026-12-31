-- Drops what the merge bot kept of the workflow runs that it started for a staging push.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.merge_bot_staging_pushes
  -- legion-envoy-v40.29.0 stopped using merge_bot_staging_pushes.dispatch_started_at.
  -- squawk-ignore ban-drop-column
  drop column dispatch_started_at,
  -- legion-envoy-v40.29.0 stopped using merge_bot_staging_pushes.dispatch_refusals.
  -- squawk-ignore ban-drop-column
  drop column dispatch_refusals,
  -- legion-envoy-v40.29.0 stopped using merge_bot_staging_pushes.dispatch_refusal.
  -- squawk-ignore ban-drop-column
  drop column dispatch_refusal,
  -- legion-envoy-v40.29.0 stopped using merge_bot_staging_pushes.dispatch_intent.
  -- squawk-ignore ban-drop-column
  drop column dispatch_intent;
