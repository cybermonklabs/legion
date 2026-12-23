-- pgmigrate:non-transactional
create unique index concurrently if not exists asks_id_project on public.asks (id, project_key);
