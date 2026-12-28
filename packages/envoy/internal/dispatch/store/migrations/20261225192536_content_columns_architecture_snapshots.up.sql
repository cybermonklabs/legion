-- Nullable protection columns on architecture_snapshots preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."architecture_snapshots" add column if not exists "project_key" text;
