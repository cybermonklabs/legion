-- Nullable protection columns on legion_observations preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."legion_observations" add column if not exists "project" text;
