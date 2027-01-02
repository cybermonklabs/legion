-- pgmigrate:non-transactional
create index concurrently if not exists issues_first_run_history
    on public.issues (project_key, closed_at desc, key)
    where status = 'done' and closed_at is not null;
