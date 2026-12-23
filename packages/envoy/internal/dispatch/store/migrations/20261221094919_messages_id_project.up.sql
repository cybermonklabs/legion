-- pgmigrate:non-transactional
create unique index concurrently if not exists messages_id_project on public.messages (id, project_key);
