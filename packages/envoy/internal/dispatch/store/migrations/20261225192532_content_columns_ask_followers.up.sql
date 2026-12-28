-- A row of ask_followers stores its project. The column has no default: an earlier build writes without it.
set local lock_timeout = '3s';
alter table "public"."ask_followers" add column if not exists "project_key" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."ask_followers" to dispatch_reader;
  end if;
end
$$;
