-- Nullable protection columns on ask_blocks preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."ask_blocks" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "reader_person" text, add column if not exists "copied_reader_people" text[];
