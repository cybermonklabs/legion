-- Each workflow run report stores when Dispatch received it, so the tester wait notices
-- (api.RunTesterWaitNotices) read a report's age from its own row. The default is the time of the
-- writing transaction, so an earlier build that writes a report during a roll, and an import,
-- store that time too. A stable default changes only the catalog: each report stored before this
-- migration takes the time the migration ran, and 20261231063455 gives each of those whose
-- decision still waits the time Dispatch received it.
set local lock_timeout = '500ms';
lock table "public"."workflow_run_reports" in access exclusive mode nowait;
alter table "public"."workflow_run_reports" add column "received_at" timestamptz not null default now();
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("received_at") on "public"."workflow_run_reports" to dispatch_reader;
  end if;
end
$$;
