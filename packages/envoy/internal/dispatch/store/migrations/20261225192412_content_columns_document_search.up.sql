-- Nullable protection columns on document_search preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."document_search" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
