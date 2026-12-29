-- priority_nodes stores the projects and the owner of both its ends.
set local lock_timeout = '3s';
alter table "public"."priority_nodes" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
