-- pgmigrate:non-transactional
create unique index concurrently if not exists issues_key_project_key_unique on public.issues (key, project_key);
