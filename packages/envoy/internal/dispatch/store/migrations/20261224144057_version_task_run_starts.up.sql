lock table public.artifact_version_forms in access exclusive mode nowait;
alter table public.artifact_version_forms add column task_run_starts jsonb;
