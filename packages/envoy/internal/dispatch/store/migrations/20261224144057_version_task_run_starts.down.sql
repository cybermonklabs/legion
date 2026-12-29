do $$
begin
    lock table public.artifact_version_forms in access exclusive mode nowait;
    alter table public.artifact_version_forms drop column task_run_starts;
end
$$;
