-- Nullable protection columns on issue_external_links preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."issue_external_links" add column if not exists "project_key" text;
