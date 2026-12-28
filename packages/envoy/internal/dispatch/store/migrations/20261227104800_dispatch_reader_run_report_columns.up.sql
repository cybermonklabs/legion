-- workflow_run_launches.binding_id stays unreadable: a report presents it for its launch.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if exists (select from pg_catalog.pg_attribute
              where attrelid = to_regclass('public.pull_request_heads')
                and attname = 'ci_read_whole_sha' and attnum > 0 and not attisdropped) then
    grant select (ci_read_whole_sha) on public.pull_request_heads to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_launches') is not null then
    grant select (issue_key, run_id, launch, task, kind, place, start_no, session, execution_model, ended_at, retired)
      on public.workflow_run_launches to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_launch_seals') is not null then
    grant select (issue_key, run_id, launch) on public.workflow_run_launch_seals to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_reports') is not null then
    grant select (id, seq, issue_key, run_id, launch, after_receipt, summary, verdict, commit_id, return_to,
        failed_tasks, rating, rating_reason, handoff_id, state, reason)
      on public.workflow_run_reports to dispatch_reader;
  end if;
  if to_regclass('public.duty_lease_generations') is not null then
    grant select (name, generation) on public.duty_lease_generations to dispatch_reader;
  end if;
  if to_regclass('public.search_builtin_ranking') is not null then
    grant select (singleton, since) on public.search_builtin_ranking to dispatch_reader;
  end if;
end
$$;
