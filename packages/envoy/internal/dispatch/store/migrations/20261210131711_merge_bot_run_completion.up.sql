-- census: 20261210131711_merge_bot_run_completion.census.sql
-- This is the database time of the first positive completion observation.
alter table merge_bot_staging_pushes add column completed_at timestamptz;
