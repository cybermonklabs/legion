-- Nullable protection columns on ask_followers preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."ask_followers" add column if not exists "project_key" text;
