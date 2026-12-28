-- Nullable protection columns on write_suggestions preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."write_suggestions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
alter table public.write_suggestions add column suggested_project_key text;
