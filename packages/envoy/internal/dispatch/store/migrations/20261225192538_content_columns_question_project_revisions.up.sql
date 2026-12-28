-- Nullable protection columns on question_project_revisions preserve older writers before stampers are installed.
set local lock_timeout = '3s';
alter table "public"."question_project_revisions" add column if not exists "project_key" text;
