-- The workflow step projection retains nullable protection for earlier writers.
set local lock_timeout = '3s';
alter table "public"."workflow_step_order" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_step_order" to dispatch_reader;
  end if;
end
$$;
