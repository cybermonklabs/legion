-- Nullable protection columns on comment_block_texts preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."comment_block_texts" add column if not exists "project_key" text;
