-- The task-run column is added after the read-role cutover in fresh migration order.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')
      and exists (select from pg_catalog.pg_attribute
                   where attrelid = to_regclass('public.artifact_version_forms')
                     and attname = 'task_run_starts' and attnum > 0 and not attisdropped) then
    grant select (task_run_starts) on public.artifact_version_forms to dispatch_reader;
  end if;
end
$$;
