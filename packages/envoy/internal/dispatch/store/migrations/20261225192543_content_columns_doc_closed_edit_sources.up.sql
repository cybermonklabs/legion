-- Nullable protection columns on doc_closed_edit_sources preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."doc_closed_edit_sources" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
