-- pgmigrate:non-transactional
create unique index concurrently if not exists comments_id_project on public.comments (id, project_key);
