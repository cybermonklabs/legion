-- graph_nodes stores the projects and the owner of both its ends.
set local lock_timeout = '3s';
alter table "public"."graph_nodes" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "subject_parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
