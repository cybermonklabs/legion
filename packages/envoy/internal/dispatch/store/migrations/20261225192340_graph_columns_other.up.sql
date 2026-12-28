-- issue_resolved stores the project of its issue.
set local lock_timeout = '3s';
alter table "public"."issue_resolved" add column if not exists "project_key" text;
