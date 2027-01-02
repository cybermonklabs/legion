-- pgmigrate:non-transactional
drop index concurrently if exists public.issues_first_run_history;
