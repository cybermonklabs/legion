-- Nullable protection columns on comment_blocks preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."comment_blocks" add column if not exists "project_key" text;
