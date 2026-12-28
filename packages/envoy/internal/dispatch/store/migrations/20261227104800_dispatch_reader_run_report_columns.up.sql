-- workflow_run_launches.binding_id stays unreadable: a report presents it for its launch.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if to_regclass('public.duty_lease_generations') is not null then
    grant select (generation, name) on public.duty_lease_generations to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.pull_request_heads') and attnum > 0 and not attisdropped);
  if 'ci_read_whole_sha' = any (present) then
    grant select (ci_read_whole_sha) on public.pull_request_heads to dispatch_reader;
  end if;
  if to_regclass('public.search_builtin_ranking') is not null then
    grant select (since, singleton) on public.search_builtin_ranking to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_launch_seals') is not null then
    grant select (issue_key, launch, run_id) on public.workflow_run_launch_seals to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_launches') is not null then
    grant select (ended_at, execution_model, issue_key, kind, launch, place, retired, run_id,
      session, start_no, task) on public.workflow_run_launches to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_reports') is not null then
    grant select (after_receipt, commit_id, failed_tasks, handoff_id, id, issue_key, launch,
      rating, rating_reason, reason, return_to, run_id, seq, state, summary, verdict)
      on public.workflow_run_reports to dispatch_reader;
  end if;
end
$$;
