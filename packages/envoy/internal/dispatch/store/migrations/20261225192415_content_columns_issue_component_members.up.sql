-- Nullable protection columns on issue_component_members preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."issue_component_members" add column if not exists "project_key" text;
