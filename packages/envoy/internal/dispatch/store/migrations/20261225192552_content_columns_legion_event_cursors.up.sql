-- Nullable protection columns on legion_event_cursors preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."legion_event_cursors" add column if not exists "project" text;
