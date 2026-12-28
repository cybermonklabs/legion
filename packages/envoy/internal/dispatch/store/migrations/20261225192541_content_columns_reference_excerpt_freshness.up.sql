-- A row of reference_excerpt_freshness stores its project, its owner and the people it is meant for. The columns have
-- no default: an earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."reference_excerpt_freshness" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."reference_excerpt_freshness" to dispatch_reader;
  end if;
end
$$;
