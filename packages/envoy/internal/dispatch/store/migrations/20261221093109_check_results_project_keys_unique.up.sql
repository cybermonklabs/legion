-- pgmigrate:non-transactional
-- The retractions foreign key references the identity and both stored projects.
create unique index concurrently if not exists check_results_id_project_keys on public.check_results (id, project_key, target_project_key);
