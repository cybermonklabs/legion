-- Nullable protection columns on question_document_revisions preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."question_document_revisions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
