-- Let the read role read the two columns that 20261230122208 adds. The read role's grants name each
-- column, so a column that a migration adds stays unreadable until a migration names it.

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (github_readiness_prior_empty_at) on merge_window_repositories to dispatch_reader;
    grant select (pushed_at) on workflow_task_readiness_base_tips to dispatch_reader;
  end if;
end
$$;
