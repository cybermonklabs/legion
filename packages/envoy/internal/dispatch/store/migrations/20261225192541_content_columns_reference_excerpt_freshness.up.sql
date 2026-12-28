-- Nullable protection columns on reference_excerpt_freshness preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."reference_excerpt_freshness" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
