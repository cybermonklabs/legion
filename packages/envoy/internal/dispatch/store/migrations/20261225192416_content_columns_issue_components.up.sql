-- Nullable protection columns on issue_components preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."issue_components" add column if not exists "project_key" text;
