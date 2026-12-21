-- pgmigrate:non-transactional
create index concurrently if not exists comments_project_created_at on public.comments (project_key, created_at);
