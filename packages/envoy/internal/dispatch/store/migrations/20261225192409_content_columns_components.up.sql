-- Nullable protection columns on components preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."components" add column if not exists "project_key" text;
