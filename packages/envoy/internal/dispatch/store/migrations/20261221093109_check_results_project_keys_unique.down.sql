-- pgmigrate:non-transactional
drop index concurrently if exists public.check_results_id_project_keys;
