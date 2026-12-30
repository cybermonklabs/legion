-- A row of priority_nodes stores its project, its owner and the people it is meant for. The columns have no default: an
-- earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."priority_nodes" add column "project_key" text, add column "owner" text, add column "parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."priority_nodes" to dispatch_reader;
  end if;
end
$$;
