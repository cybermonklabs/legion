-- Nullable graph protection columns on merge_bot_staging_left precede every dependent stamper.
set local lock_timeout = '3s';
alter table "public"."merge_bot_staging_left" add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
