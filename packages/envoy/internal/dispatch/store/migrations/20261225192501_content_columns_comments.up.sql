-- Nullable protection columns on comments preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."comments" add column if not exists "project_key" text;
