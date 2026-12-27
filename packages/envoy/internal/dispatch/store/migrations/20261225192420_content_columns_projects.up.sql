-- Nullable protection columns on projects preserve older writers before stampers are installed.
set local lock_timeout = '500ms';
alter table "public"."projects" add column if not exists "key" text;
