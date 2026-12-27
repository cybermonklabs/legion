-- The issues that never had an event and the three tables of the workflow runs store the project of their issue. The columns
-- are nullable and have no default: an earlier build writes these tables without them.
set local lock_timeout = '500ms';
lock table only "public"."issues_never_appended" in access exclusive mode nowait;
alter table "public"."issues_never_appended" add column "project_key" text;
lock table only "public"."workflow_run_launch_seals" in access exclusive mode nowait;
alter table "public"."workflow_run_launch_seals" add column "project_key" text;
lock table only "public"."workflow_run_launches" in access exclusive mode nowait;
alter table "public"."workflow_run_launches" add column "project_key" text;
lock table only "public"."workflow_run_reports" in access exclusive mode nowait;
alter table "public"."workflow_run_reports" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."issues_never_appended" to dispatch_reader;
    grant select ("project_key") on "public"."workflow_run_launch_seals" to dispatch_reader;
    grant select ("project_key") on "public"."workflow_run_launches" to dispatch_reader;
    grant select ("project_key") on "public"."workflow_run_reports" to dispatch_reader;
  end if;
end
$$;
