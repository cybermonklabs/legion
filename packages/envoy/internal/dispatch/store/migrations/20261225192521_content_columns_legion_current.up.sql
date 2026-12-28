-- Nullable protection columns on legion_current preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."legion_current" add column if not exists "project" text;
