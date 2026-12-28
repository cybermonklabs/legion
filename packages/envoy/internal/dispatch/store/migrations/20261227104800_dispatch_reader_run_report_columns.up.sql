-- workflow_run_launches.binding_id stays unreadable: a report presents it for its launch.
do $$
declare
  present record;
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  for present in
    select a.attrelid::regclass as relation,
           string_agg(quote_ident(a.attname), ', ' order by a.attnum) as columns
      from (values
      ('duty_lease_generations', '{generation, name}'::text[]),
      ('pull_request_heads', '{ci_read_whole_sha}'::text[]),
      ('search_builtin_ranking', '{since, singleton}'::text[]),
      ('workflow_run_launch_seals', '{issue_key, launch, run_id}'::text[]),
      ('workflow_run_launches', '{ended_at, execution_model, issue_key, kind, launch, place,
        retired, run_id, session, start_no, task}'::text[]),
      ('workflow_run_reports', '{after_receipt, commit_id, failed_tasks, handoff_id, id,
        issue_key, launch, rating, rating_reason, reason, return_to, run_id, seq, state,
        summary, verdict}'::text[])
      ) as readable (relation, columns)
      join pg_catalog.pg_attribute a on a.attrelid = to_regclass('public.' || readable.relation)
       and a.attname = any (readable.columns) and a.attnum > 0 and not a.attisdropped
     group by a.attrelid
  loop
    execute format('grant select (%s) on %s to dispatch_reader', present.columns, present.relation);
  end loop;
end
$$;
