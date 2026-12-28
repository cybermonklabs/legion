-- Nullable graph protection columns on merge_window_stack_lending precede every dependent stamper.
set local lock_timeout = '3s';
alter table "public"."merge_window_stack_lending" add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
