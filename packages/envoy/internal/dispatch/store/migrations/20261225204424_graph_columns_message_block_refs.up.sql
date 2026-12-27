-- Nullable graph protection columns on message_block_refs precede every dependent stamper.
set local lock_timeout = '500ms';
lock table only "public"."message_block_refs" in access exclusive mode nowait;
alter table "public"."message_block_refs" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_key" text, add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "reader_person" text, add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[], add column if not exists "copied_reader_people" text[];
