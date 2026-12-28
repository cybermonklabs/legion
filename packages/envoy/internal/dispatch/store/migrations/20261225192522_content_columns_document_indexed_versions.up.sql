-- Nullable protection columns on document_indexed_versions preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."document_indexed_versions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
