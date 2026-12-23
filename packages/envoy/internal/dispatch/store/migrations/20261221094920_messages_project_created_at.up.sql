-- pgmigrate:non-transactional
create index concurrently if not exists messages_project_created_at on public.messages (project_key, created_at);
