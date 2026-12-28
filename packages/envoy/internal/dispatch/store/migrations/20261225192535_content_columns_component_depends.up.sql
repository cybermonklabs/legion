-- Nullable protection columns on component_depends preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."component_depends" add column if not exists "project_key" text;
