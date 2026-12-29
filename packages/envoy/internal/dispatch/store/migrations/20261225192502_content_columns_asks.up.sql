-- A row of asks stores its project. The column has no default: an earlier build writes without it.
set local lock_timeout = '3s';
alter table "public"."asks" add column if not exists "project_key" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."asks" to dispatch_reader;
  end if;
end
$$;
