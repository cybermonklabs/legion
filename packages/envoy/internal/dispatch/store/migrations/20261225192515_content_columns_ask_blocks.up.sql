-- Nullable protection columns on ask_blocks preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."ask_blocks" add column if not exists "project_key" text;
