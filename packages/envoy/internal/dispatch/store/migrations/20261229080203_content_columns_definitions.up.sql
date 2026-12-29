-- A definition keeps the answer of the session that was asked, so the project of that session counts for it as well.
set local lock_timeout = '500ms';
alter table "public"."definitions" add column if not exists "target_project_keys" text[], add column if not exists "target_owner_required" boolean, add column if not exists "target_parties" text[], add column if not exists "copied_project_keys" text[], add column if not exists "copied_owner_required" boolean, add column if not exists "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."definitions" to dispatch_reader;
  end if;
end
$$;
