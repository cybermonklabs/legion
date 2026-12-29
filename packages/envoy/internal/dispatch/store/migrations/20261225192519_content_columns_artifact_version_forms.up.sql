-- Nullable protection columns on artifact_version_forms preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."artifact_version_forms" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
