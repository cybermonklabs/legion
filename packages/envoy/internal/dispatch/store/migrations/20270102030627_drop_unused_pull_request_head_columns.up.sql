-- Drops two times of an attribution that GitHub refused or had no answer for.
--
-- The drop changes the catalog alone and rewrites no row. Each column may go, because no release from the rollback floor
-- on reads or writes it.
--
-- No .down.sql: no release at or above the rollback floor names these columns.
set local lock_timeout = '500ms';

alter table public.pull_request_heads
  -- legion-envoy-v92.0.0 does not use pull_request_heads.attribution_refused_at.
  -- squawk-ignore ban-drop-column
  drop column attribution_refused_at,
  -- legion-envoy-v92.0.0 does not use pull_request_heads.attribution_absent_at.
  -- squawk-ignore ban-drop-column
  drop column attribution_absent_at;
