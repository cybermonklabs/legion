-- A row of issue_external_links stores its project. The column has no default: an earlier build writes without it.
set local lock_timeout = '3s';
alter table "public"."issue_external_links" add column if not exists "project_key" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."issue_external_links" to dispatch_reader;
  end if;
end
$$;
