-- message_block_refs stores the projects and the owner of both its ends.
set local lock_timeout = '3s';
alter table "public"."message_block_refs" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
