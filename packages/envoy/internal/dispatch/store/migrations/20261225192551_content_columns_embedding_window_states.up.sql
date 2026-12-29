-- A row of embedding_window_states stores its project, its owner, the people it is meant for and who may read the items
-- that it names or whose words it copies. The columns have no default: an earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."embedding_window_states" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."embedding_window_states" to dispatch_reader;
  end if;
end
$$;
