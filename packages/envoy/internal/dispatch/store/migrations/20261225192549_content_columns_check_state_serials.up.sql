-- Nullable protection columns on check_state_serials preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."check_state_serials" add column if not exists "project_key" text;
