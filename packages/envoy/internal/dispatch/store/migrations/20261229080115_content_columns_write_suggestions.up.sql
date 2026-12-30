-- A row of write_suggestions stores its project, its owner, the people it is meant for, who may read the items that it
-- names or whose words it copies and the project of the issue that it suggests. The columns have no default: an earlier
-- build writes without them.
set local lock_timeout = '3s';
alter table "public"."write_suggestions" add column "project_key" text, add column "owner" text, add column "parties" text[], add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
alter table public.write_suggestions add column suggested_project_key text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "suggested_project_key") on "public"."write_suggestions" to dispatch_reader;
  end if;
end
$$;
