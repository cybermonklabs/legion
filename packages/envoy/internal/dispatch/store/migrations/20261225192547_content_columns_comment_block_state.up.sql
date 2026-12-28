-- Nullable protection columns on comment_block_state preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."comment_block_state" add column if not exists "project_key" text;
