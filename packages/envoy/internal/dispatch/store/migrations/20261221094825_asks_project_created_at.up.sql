-- pgmigrate:non-transactional
create index concurrently if not exists asks_project_created_at on public.asks (project_key, created_at);
