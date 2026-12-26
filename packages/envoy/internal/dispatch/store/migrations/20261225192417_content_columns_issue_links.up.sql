-- Nullable protection columns on issue_links preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."issue_links" add column if not exists "project_key" text, add column if not exists "target_project_key" text, add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
