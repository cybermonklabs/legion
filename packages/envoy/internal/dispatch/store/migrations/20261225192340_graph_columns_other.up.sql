-- issue_resolved stores the project of its issue.
set local lock_timeout = '3s';
alter table "public"."issue_resolved" add column if not exists "project_key" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."issue_resolved" to dispatch_reader;
  end if;
end
$$;
