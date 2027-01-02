set local lock_timeout = '3s';
alter table public.workflow_task_readiness_base_tips add column pushed_sha text, add column pushed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (pushed_sha, pushed_at) on public.workflow_task_readiness_base_tips to dispatch_reader;
  end if;
end
$$;
