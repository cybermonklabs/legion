-- Nullable protection columns on project_access preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."project_access" add column if not exists "project_key" text;
