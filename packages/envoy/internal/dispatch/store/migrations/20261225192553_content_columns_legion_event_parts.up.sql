-- Nullable protection columns on legion_event_parts preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."legion_event_parts" add column if not exists "project" text;
