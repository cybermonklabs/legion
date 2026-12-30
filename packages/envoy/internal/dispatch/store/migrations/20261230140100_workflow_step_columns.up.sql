-- The order of the workflow steps stores the project of its issue. The column is nullable and has no default: an earlier
-- build writes the table without it.
set local lock_timeout = '500ms';
alter table "public"."workflow_step_order" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_step_order" to dispatch_reader;
  end if;
end
$$;
