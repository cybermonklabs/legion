-- Nullable protection columns on asks preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."asks" add column if not exists "project_key" text;
