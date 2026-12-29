-- These rows of the graph store the project of their issue.
set local lock_timeout = '500ms';
lock table "public"."issue_resolved",
  "public"."priority_members"
  in access exclusive mode nowait;
alter table "public"."issue_resolved" add column if not exists "project_key" text;
alter table "public"."priority_members" add column if not exists "project_key" text;
