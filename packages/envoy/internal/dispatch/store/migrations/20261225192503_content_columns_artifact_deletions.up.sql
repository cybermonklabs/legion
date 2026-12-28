-- Nullable protection columns on artifact_deletions preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."artifact_deletions" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[];
