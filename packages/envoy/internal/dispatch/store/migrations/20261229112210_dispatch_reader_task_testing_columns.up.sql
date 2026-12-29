do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (failed_checks, failed_input_attempts, tested_head, testing_notice_due_at)
    on public.workflow_run_reports to dispatch_reader;
  grant select (observed_ci) on public.workflow_task_failure_rounds to dispatch_reader;
end $$;
