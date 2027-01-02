-- A newly accepted tester report which lacks the head of its assigned pull waits for signed intake
-- to record that head. An older receipt without a tested commit keeps its launch revision.
set local lock_timeout = '500ms';
lock table only public.workflow_run_reports in access exclusive mode nowait;
alter table public.workflow_run_reports add column awaiting_tested_pull_head boolean not null default false;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (awaiting_tested_pull_head) on public.workflow_run_reports to dispatch_reader;
  end if;
end
$$;
