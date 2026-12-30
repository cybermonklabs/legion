-- reference_excerpt_freshness stores the projects of the sessions whose words its rows hold. No row is rewritten, and an earlier build writes none of them.
set local lock_timeout = '3s';
alter table "public"."reference_excerpt_freshness" add column "target_project_keys" text[] not null default '{}', add column "target_owner_required" boolean not null default false, add column "target_parties" text[] not null default '{}', add column "copied_project_keys" text[] not null default '{}', add column "copied_owner_required" boolean not null default false, add column "copied_parties" text[] not null default '{}';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."reference_excerpt_freshness" to dispatch_reader;
  end if;
end
$$;
